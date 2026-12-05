# NSX non-disruptive certificate rotation on OpenShift

NDC is opt-in for operator-managed OpenShift 4 deployments using verified
HTTPS and an explicit NSX server trust bundle. The operator monitors the
configured managers and VIP independently of the issuer and renewal service.
A CA-issued renewal that still chains to existing trust needs no bundle
update. Thumbprint-only installations and CA root replacement require
administrative trust management.

## NSX endpoints and TLS

With TLS verification enabled, the operator and NCP use a supplied `tls.ca`
to verify NSX for both password and client-certificate authentication. NSX
certificates must include a subject alternative name (SAN) matching each
hostname or IP address used by the operator. A common name alone is
insufficient for the operator's Go TLS client.

Node tagging validates the entire `nsx_api_managers` list. Remove trailing
commas, path suffixes, `http://` schemes and duplicate entries, including
equivalent names such as `manager.example` and `manager.example:443`.

## Enable rotation and live reload

1. Use an NDC-capable operator image and the matching OpenShift manifests.
2. Ensure the operator namespace's `nsx-secret` has a `tls.ca` PEM bundle that
   verifies every configured manager and VIP. Start while TLS is working so the
   operator can associate each explicitly supplied leaf with its endpoint.
3. Set `ndc_enabled = true` in the `[operator]` section of the operator's
   `nsx-ncp-operator-config` ConfigMap. The `ndc_poll_interval` default is 300
   seconds plus up to 30 seconds of jitter.
4. Supply a tested, digest-qualified `NCP_IMAGE` and list supported full
   references in the operator Deployment environment variable
   `NDC_RELOAD_NCP_IMAGES` (comma-separated). Set
   `ndc_ncp_reload_mode = auto` to use live reload only for listed images.
   `rollout` requests a restart after a trust change even with a supported
   image. `reload` requires a listed image. The operator reports a rejected
   forced setting and uses the rollout path to preserve trust propagation.

The NCP image must contain the nsxlib `NSXClusteredAPI.reload_ca_bundle` API
and the NCP trust watcher. Partial-chain verification requires urllib3 2.0 or
later and a Python runtime with OpenSSL partial-chain support. Confirm both
in the built NCP image before adding its digest to the live-reload allowlist.
The release build should consume the matching nsxlib revision from its
dependency mirror and validate the pair. The default allowlist is empty.
Test the rollout fallback with the older image's CA selection before relying
on staggered manager/VIP changes.

A trust-only edit updates the mounted bundle. Capable replicas poll the
projection every five seconds by default. Kubernetes projection latency and
NSX connection recovery add to this interval. Existing in-flight operations
finish on the pool generation they acquired. After the swap, new requests
and health checks use the new bundle. The operator's node tagging clients
construct verified connections from the current source Secret.

Endpoints share the normal TLS trust bundle. The operator's additional
`ndc-state.json` key binds the signer of each manager's or VIP's NDC JWT.
After one manager moves from A to B, A stays trusted while another configured
endpoint is bound to it. The already-rotated manager's next JWT must be signed
by B. Endpoint signer bindings remain in the operator namespace.

With live reload enabled, NCP uses OpenSSL partial-chain verification. An
explicitly trusted leaf can terminate the chain even when another leaf has the
same subject. Any intermediate CA in the shared bundle can also act as a trust
anchor. Verification stops at that anchor, so it skips checks on issuers above
it. Only include intermediate CAs you intend to trust as anchors. NCP keeps
certificate and hostname checks enabled and explicitly clears OpenSSL's
`VERIFY_X509_STRICT` flag in this mode.

With a certified live-reload image, a verified CA-issued replacement can
become the new trust anchor when the bundle contains only the old leaf. The
rollout path still requires that the replacement chain to existing CA trust.

Use consecutive PEM CERTIFICATE blocks in `tls.ca`, with only whitespace
between blocks. If no usable bundle arrives within five minutes of client
initialization, NCP fails startup and logs the trust loader's reason.

## Observe progress

Inspect the `NSXCertificateRotationReady` condition on
`clusteroperator/nsx-ncp` and the `ncp-install` CR. When NDC is disabled,
both omit the condition. The condition includes the source trust generation and, when
available, the last persisted transition. `PropagationPending` indicates that
the downstream Secret has yet to catch up. `Ready` indicates observed
downstream trust and a successful credential-free TLS check. To observe NCP
reload, query `http://127.0.0.1:8086/trustz` from each replica's host network
namespace for its loaded generation and reload status.
An unexpected reload error returns HTTP 503 with reason `InternalError`.
The monitor retries on the next poll.

When the authoritative Secret is missing while NDC is enabled,
the operator reports `Degraded=True` with reason `NDCSourceMissing`.
It preserves the last applied configuration and resumes reconciliation
when the Secret is restored.

Check verified NSX connectivity and ongoing network reconciliation separately.

Common recovery reasons include `SourceMissing`, `InvalidSource`,
`BindingRequired`, `MissingNotification`, `ExpiredNotification`,
`InvalidNotification`, and `UnsupportedTrustMode`. `PersistFailed` can
indicate a conflicting edit or Kubernetes API failure. The operator reads
current trust and verifies again before retrying. An endpoint with healthy
TLS may return an empty notification before its first rotation.

## Restore trust manually

NSX retains limited notification history and its notifications expire. A
client that missed A→B cannot recover using B→C while it still knows only A.
An accepted transition remains trusted after its JWT expires.

1. Get the current bundle through an authenticated administrative channel.
   Independently verify the fingerprints and include trust for all configured
   endpoints. A self-signed deployment needs its current server leaf
   certificates.
2. Update only `data["tls.ca"]` in the operator namespace's authoritative
   `nsx-secret`. Guard the patch with the current resourceVersion and UID.
   Preserve `tls.crt`, `tls.key`, and other keys. Re-read and retry the
   administrative patch on conflict. A missing source Secret must be restored
   explicitly with its required credentials and independently verified trust.
3. Confirm the downstream generation and NCP reload or rollout, then verify
   that new workload provisioning works. Signer bindings are rebuilt from the
   new baseline over verified TLS.

This guarded patch uses `jq`.

```sh
operator_namespace=nsx-system-operator
oc -n "$operator_namespace" get secret nsx-secret -o json |
  jq --rawfile pem independently-verified-bundle.pem '
    [.metadata |
      {op:"test", path:"/metadata/resourceVersion", value:.resourceVersion},
      {op:"test", path:"/metadata/uid", value:.uid}] +
    [{op:"add", path:"/data/tls.ca", value:($pem|@base64)}]' |
  oc -n "$operator_namespace" patch secret nsx-secret --type=json --patch-file=/dev/stdin
```

The downstream Secret in `nsx-system` is a copy. Configure GitOps to preserve
the operator-managed `tls.ca` and `ndc-state.json` keys. Reapplying old trust
from a deployment template or GitOps source is an independent administrative
change. Disabling NDC stops probing while retaining the source bundle.

## Release validation

Certify the operator, NCP image, and NSX versions together on an
operator-managed OpenShift cluster. Exercise manager/VIP staggering, A→B→C,
operator and NCP replacement, overlapping operator pods during a rollout,
Kubernetes API outages, expired or
missing notification recovery, trust-only changes, older image rollout,
standby promotion, and newly created pod connectivity. Record the image
digests, NSX version, and measured recovery time in the release test results.
