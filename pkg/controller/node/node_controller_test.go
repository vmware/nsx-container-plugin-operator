/* Copyright © 2026 VMware, Inc. All Rights Reserved.
   SPDX-License-Identifier: Apache-2.0 */

package node

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	nsxt "github.com/vmware/go-vmware-nsxt"
	"github.com/vmware/nsx-container-plugin-operator/pkg/controller/sharedinfo"
	"github.com/vmware/nsx-container-plugin-operator/pkg/controller/statusmanager"
	operatortypes "github.com/vmware/nsx-container-plugin-operator/pkg/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestGetNodeExternalIdByProviderId(t *testing.T) {
	testUUID := "4212a456-1234-1234-1234-123456789abc"
	validProviderID := "vsphere://" + testUUID

	// Mock NSX API server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/v1/fabric/virtual-machines") {
			type VMResult struct {
				ExternalID string   `json:"external_id"`
				ComputeIDs []string `json:"compute_ids"`
			}
			type VMResponse struct {
				Results []VMResult `json:"results"`
				Cursor  string     `json:"cursor,omitempty"`
			}
			resp := VMResponse{
				Results: []VMResult{
					{
						ExternalID: "vm-short-compute-id",
						ComputeIDs: []string{"", "short", "bios", "12345678"},
					},
					{
						ExternalID: "vm-wrong-prefix",
						ComputeIDs: []string{"otherPrefix:" + testUUID, "biosUuidOther"},
					},
					{
						ExternalID: "vm-matched",
						ComputeIDs: []string{"other:id", "biosUuid:" + testUUID},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	host := strings.TrimPrefix(server.URL, "http://")
	nsxtClient, err := nsxt.NewAPIClient(&nsxt.Configuration{
		Host:     host,
		BasePath: server.URL + "/api/v1",
		Insecure: true,
	})
	assert.NoError(t, err)

	nsxClients := &NsxClients{
		ManagerClient: nsxtClient,
	}

	// Case 1: Valid provider ID matching the VM with short compute IDs safely ignored
	externalID, err := getNodeExternalIdByProviderId(nsxClients, "test-node", validProviderID)
	assert.NoError(t, err)
	assert.Equal(t, "vm-matched", externalID)

	// Case 2: Invalid provider ID - wrong length
	_, err = getNodeExternalIdByProviderId(nsxClients, "test-node", "vsphere://short")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid provider ID")

	// Case 3: Invalid provider ID - missing vsphere:// prefix with exactly 46 characters
	_, err = getNodeExternalIdByProviderId(nsxClients, "test-node", "invalid://"+testUUID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid provider ID")

	// Case 4: Non-matching provider ID
	nonExistentProviderID := "vsphere://00000000-0000-0000-0000-000000000000"
	_, err = getNodeExternalIdByProviderId(nsxClients, "test-node", nonExistentProviderID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no virtual machine matches provider ID")
}

// Node tagging validates the full manager list before constructing a client.
func TestCreateNsxClientsRejectsInvalidConfiguration(t *testing.T) {
	for _, config := range []string{
		"[nsx_v3]\nnsx_api_managers=manager.example,http://second.example\n",
		"[nsx_v3]\nnsx_api_managers=manager.example,\n",
	} {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: operatortypes.ConfigMapName, Namespace: "operator"},
			Data:       map[string]string{operatortypes.ConfigMapDataKey: config},
		}
		r := &ReconcileNode{reader: fake.NewClientBuilder().WithObjects(cm).Build(),
			status: &statusmanager.StatusManager{OperatorNamespace: "operator"}}
		clients, err := r.createNsxClients(context.Background())
		assert.Error(t, err)
		assert.Nil(t, clients)
	}
}

func TestCreateNsxClientsWithInvalidNDCOptions(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})

	for _, enabled := range []string{"true", "false", "invalid"} {
		t.Run(enabled, func(t *testing.T) {
			config := "[operator]\nndc_enabled=" + enabled +
				"\nndc_poll_interval=5m\nndc_ncp_reload_mode=bad\n[nsx_v3]\nnsx_api_user=user\nnsx_api_managers=" + server.URL
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: operatortypes.ConfigMapName, Namespace: "operator"},
				Data:       map[string]string{operatortypes.ConfigMapDataKey: config},
			}
			source := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: operatortypes.NsxSecret, Namespace: "operator"},
				Data:       map[string][]byte{"tls.ca": ca},
			}
			r := &ReconcileNode{
				reader:     fake.NewClientBuilder().WithObjects(cm, source).Build(),
				status:     &statusmanager.StatusManager{OperatorNamespace: "operator"},
				sharedInfo: &sharedinfo.SharedInfo{RequestNDCProbe: func() {}},
			}
			clients, err := r.createNsxClients(context.Background())
			if assert.NoError(t, err) {
				defer clients.PolicyHTTPClient.CloseIdleConnections()
				_, wakesNDC := clients.PolicyHTTPClient.Transport.(*nsxTransport)
				assert.Equal(t, enabled == "true", wakesNDC)
			}
		})
	}
}

func TestManagerHost(t *testing.T) {
	for _, test := range []struct{ endpoint, host string }{
		{"https://manager.example:443", "manager.example"},
		{"https://192.0.2.1:443", "192.0.2.1"},
		{"https://[2001:db8::1]:443", "[2001:db8::1]"},
		{"https://manager.example:8443", "manager.example:8443"},
	} {
		assert.Equal(t, test.host, managerHost(test.endpoint))
	}
}
