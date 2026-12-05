/* Copyright © 2020 VMware, Inc. All Rights Reserved.
   SPDX-License-Identifier: Apache-2.0 */

package configmap

import (
	"context"
	"os"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	operatorv1 "github.com/vmware/nsx-container-plugin-operator/pkg/apis/operator/v1"
	"github.com/vmware/nsx-container-plugin-operator/pkg/controller/sharedinfo"
	"github.com/vmware/nsx-container-plugin-operator/pkg/controller/statusmanager"
	operatortypes "github.com/vmware/nsx-container-plugin-operator/pkg/types"
	v1helpers "github.com/vmware/nsx-container-plugin-operator/pkg/util/k8s"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestConfigMapController_deleteExistingPods(t *testing.T) {
	c := fake.NewFakeClient()
	// Create a pod without label
	ncpPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-ncp",
			Namespace: "nsx-system",
		},
	}
	c.Create(context.TODO(), ncpPod)
	deleteExistingPods(c, "nsx-system")
	obj := &corev1.Pod{}
	namespacedName := types.NamespacedName{
		Name:      "nsx-ncp",
		Namespace: "nsx-system",
	}
	err := c.Get(context.TODO(), namespacedName, obj)
	if err != nil {
		t.Fatalf("failed to get ncp pod")
	}

	// Update pod with label
	ncpPod = &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-ncp",
			Namespace: "nsx-system",
			Labels: map[string]string{
				"component": "nsx-ncp",
			},
		},
	}
	c.Update(context.TODO(), ncpPod)
	deleteExistingPods(c, "nsx-ncp")
	obj = &corev1.Pod{}
	err = c.Get(context.TODO(), namespacedName, obj)
	if !errors.IsNotFound(err) {
		t.Fatalf("failed to delete ncp pod")
	}
}

func TestConfigMapController_patchObjSpecAnnotations(t *testing.T) {
	nsxNameSpaceName := "nsx-system"
	testname := "test-name"
	var err error

	// Patch obj without template case
	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]interface{}{
				"name":      "test-name",
				"namespace": nsxNameSpaceName,
			},
			"spec": map[string]interface{}{
				"replicas": 2,
				"selector": map[string]interface{}{
					"matchLabels": map[string]interface{}{
						"app": "demo",
					},
				},
			},
		},
	}

	err = patchObjSpecAnnotations(obj, testname)
	assert.True(t, err != nil)

	// Patch obj with template emtpy case
	obj = &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]interface{}{
				"name":      "test-name",
				"namespace": nsxNameSpaceName,
			},
			"spec": map[string]interface{}{
				"replicas": 2,
				"selector": map[string]interface{}{
					"matchLabels": map[string]interface{}{
						"app": "demo",
					},
				},
				"template": map[string]interface{}{},
			},
		},
	}

	err = patchObjSpecAnnotations(obj, testname)
	assert.True(t, err == nil)

	// Verify timestamp field was patched
	annotations, found, err := unstructured.NestedMap(obj.Object, "spec", "template", "metadata", "annotations")
	if err != nil || !found || annotations == nil {
		t.Fatalf("Get annotations failed")
	}
	timeStamp, timeStampFound := annotations["updateTimeStamp"].(string)
	assert.True(t, timeStampFound)
	assert.True(t, len(timeStamp) != 0)

	// Patch obj without metada case
	obj = &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]interface{}{
				"name":      "test-name",
				"namespace": nsxNameSpaceName,
			},
			"spec": map[string]interface{}{
				"replicas": 2,
				"selector": map[string]interface{}{
					"matchLabels": map[string]interface{}{
						"app": "demo",
					},
				},
				"template": map[string]interface{}{
					"hostNetwork": "true",
				},
			},
		},
	}

	err = patchObjSpecAnnotations(obj, testname)
	assert.True(t, err == nil)

	// Verify timestamp field was patched
	annotations, found, err = unstructured.NestedMap(obj.Object, "spec", "template", "metadata", "annotations")
	if err != nil || !found || annotations == nil {
		t.Fatalf("Get annotations failed")
	}
	timeStamp, timeStampFound = annotations["updateTimeStamp"].(string)
	assert.True(t, timeStampFound)
	assert.True(t, len(timeStamp) != 0)

	// Patch obj without annotations spec case
	testname = "nsx-ncp"
	obj = &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]interface{}{
				"name":      testname,
				"namespace": nsxNameSpaceName,
			},
			"spec": map[string]interface{}{
				"replicas": 2,
				"selector": map[string]interface{}{
					"matchLabels": map[string]interface{}{
						"app": "demo",
					},
				},
				"template": map[string]interface{}{
					"metadata": map[string]interface{}{
						"creationTimestamp": "null",
						"labels": map[string]interface{}{
							"component": "nsx-ncp",
							"tier":      "nsx-networking",
							"version":   "v1",
						},
					},
					"hostNetwork": "true",
				},
			},
		},
	}

	err = patchObjSpecAnnotations(obj, testname)
	assert.True(t, err == nil)

	// Verify timestamp field was patched
	annotations, found, err = unstructured.NestedMap(obj.Object, "spec", "template", "metadata", "annotations")
	if err != nil || !found || annotations == nil {
		t.Fatalf("Get annotations failed")
	}
	timeStamp, timeStampFound = annotations["updateTimeStamp"].(string)
	assert.True(t, timeStampFound)
	assert.True(t, len(timeStamp) != 0)

	// Patch obj with annotations spec case
	testname = "nsx-node-agent"
	obj = &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]interface{}{
				"name":      testname,
				"namespace": nsxNameSpaceName,
			},
			"spec": map[string]interface{}{
				"replicas": 2,
				"selector": map[string]interface{}{
					"matchLabels": map[string]interface{}{
						"app": "demo",
					},
				},
				"template": map[string]interface{}{
					"metadata": map[string]interface{}{
						"creationTimestamp": "null",
						"labels": map[string]interface{}{
							"component": "nsx-ncp",
							"tier":      "nsx-networking",
							"version":   "v1",
						},
						"annotations": map[string]interface{}{
							"test_annotation": "test_value",
						},
						"hostNetwork": "true",
					},
				},
			},
		},
	}

	err = patchObjSpecAnnotations(obj, testname)
	assert.True(t, err == nil)

	// Verify timestamp field was patched
	annotations, found, err = unstructured.NestedMap(obj.Object, "spec", "template", "metadata", "annotations")
	if err != nil || !found || annotations == nil {
		t.Fatalf("Get annotations failed")
	}
	timeStamp, timeStampFound = annotations["updateTimeStamp"].(string)
	assert.True(t, timeStampFound)
	assert.True(t, len(timeStamp) != 0)
}

func NewFakeReconcileConfigMap() *ReconcileConfigMap {
	client := fake.NewFakeClient()
	return &ReconcileConfigMap{
		client: client,
	}
}

func TestConfigMapController_isNcpDeploymentChanged(t *testing.T) {
	r := NewFakeReconcileConfigMap()
	// NCP deployment not found case
	ncpChanged, _, _ := r.isNcpDeploymentChanged(1, nil, nil, "")
	assert.Equal(t, true, ncpChanged)

	container := corev1.Container{Image: "fakeImage"}
	var replicas int32 = 1
	var ncpNodeSelector = map[string]string{"nodekey": "master"}
	var ncpTolerations = []corev1.Toleration{
		{
			Key:      "Key",
			Operator: "Equal",
			Value:    "Value",
			Effect:   "NoEffect",
		},
	}

	ncpDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-ncp",
			Namespace: "nsx-system",
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers:   []corev1.Container{container},
					NodeSelector: ncpNodeSelector,
					Tolerations:  ncpTolerations,
				},
			},
			Replicas: &replicas,
		},
	}
	r.client.Create(context.TODO(), ncpDeployment)

	// Image no change case
	os.Setenv("NCP_IMAGE", "fakeImage")
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &ncpTolerations, "")
	assert.Equal(t, false, ncpChanged)

	// Replicas change case
	ncpChanged, _, _ = r.isNcpDeploymentChanged(3, &ncpNodeSelector, &ncpTolerations, "")
	assert.Equal(t, true, ncpChanged)

	//Image change case
	os.Setenv("NCP_IMAGE", "fakeNewImage")
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &ncpTolerations, "")
	assert.Equal(t, true, ncpChanged)

	// NodeSelector no change case
	os.Setenv("NCP_IMAGE", "fakeImage")
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &ncpTolerations, "")
	assert.Equal(t, false, ncpChanged)

	// NodeSelector change case
	newNodeSelector := map[string]string{
		"nodekey":  "master",
		"nodekey1": "vm",
	}
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &newNodeSelector, &ncpTolerations, "")
	assert.Equal(t, true, ncpChanged)

	// NodeSelector change case when ncpNodeSelector passing empty []
	emptyNodeSelector := map[string]string{}
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &emptyNodeSelector, &ncpTolerations, "")
	assert.Equal(t, true, ncpChanged)

	// Node Tolerations no change case
	os.Setenv("NCP_IMAGE", "fakeImage")
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &ncpTolerations, "")
	assert.Equal(t, false, ncpChanged)

	// Node Tolerations change case
	var newTolerations = []corev1.Toleration{
		{
			Key:      "Key2",
			Operator: "Equal",
			Value:    "Value2",
			Effect:   "NoEffect",
		},
	}
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &newTolerations, "")
	assert.Equal(t, true, ncpChanged)

	// Node Tolerations change case when passing empty []
	var emptyTolerations []corev1.Toleration
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &emptyTolerations, "")
	assert.Equal(t, true, ncpChanged)

	// Node Tolerations no change case when tolerations passed by empty []
	ncpDeployment = &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-ncp",
			Namespace: "nsx-system",
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers:   []corev1.Container{container},
					NodeSelector: ncpNodeSelector,
				},
			},
			Replicas: &replicas,
		},
	}

	r.client.Update(context.TODO(), ncpDeployment)
	ncpChanged, _, _ = r.isNcpDeploymentChanged(1, &ncpNodeSelector, &emptyTolerations, "")
	assert.Equal(t, false, ncpChanged)

}

func TestConfigMapController_isNsxNodeAgentDsChanged(t *testing.T) {
	r := NewFakeReconcileConfigMap()
	// Nsx Node Agent DaemonSet not found case
	nsxNodeAgentChanged, _ := r.isNsxNodeAgentDsChanged(nil)
	assert.Equal(t, true, nsxNodeAgentChanged)

	container := corev1.Container{Image: "fakeImage"}
	var nsxNodeAgentTolerations = []corev1.Toleration{
		{
			Key:      "Key",
			Operator: "Equal",
			Value:    "Value",
			Effect:   "NoEffect",
		},
	}

	nsxNodeAgentDs := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-node-agent",
			Namespace: "nsx-system",
		},
		Spec: appsv1.DaemonSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers:  []corev1.Container{container},
					Tolerations: nsxNodeAgentTolerations,
				},
			},
		},
	}
	r.client.Create(context.TODO(), nsxNodeAgentDs)

	// Nsx Node Agent Tolerations no change case
	nsxNodeAgentChanged, _ = r.isNsxNodeAgentDsChanged(&nsxNodeAgentTolerations)
	assert.Equal(t, false, nsxNodeAgentChanged)

	// Nsx Node Agent Tolerations change case
	var newTolerations = []corev1.Toleration{
		{
			Key:      "Key2",
			Operator: "Equal",
			Value:    "Value2",
			Effect:   "NoEffect",
		},
	}
	nsxNodeAgentChanged, _ = r.isNsxNodeAgentDsChanged(&newTolerations)
	assert.Equal(t, true, nsxNodeAgentChanged)

	// Nsx Node Agent Tolerations change case when passing empty []
	var emptyTolerations []corev1.Toleration
	nsxNodeAgentChanged, _ = r.isNsxNodeAgentDsChanged(&emptyTolerations)
	assert.Equal(t, true, nsxNodeAgentChanged)

	// Nsx Node Agent Tolerations no change case when tolerations passed by empty []
	nsxNodeAgentDs = &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-node-agent",
			Namespace: "nsx-system",
		},
		Spec: appsv1.DaemonSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{container},
				},
			},
		},
	}
	r.client.Update(context.TODO(), nsxNodeAgentDs)
	nsxNodeAgentChanged, _ = r.isNsxNodeAgentDsChanged(&emptyTolerations)
	assert.Equal(t, false, nsxNodeAgentChanged)
}

func TestConfigMapController_isSecretChanged(t *testing.T) {
	r := NewFakeReconcileConfigMap()
	isSecretChanged := func(nsx, lb *corev1.Secret) (bool, error) {
		trustOnly, rollout, err := r.secretChanges(nsx, lb)
		return trustOnly || rollout, err
	}

	mockValue := []byte("mockCrt")
	nsxSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nsx-secret",
			Namespace: "nsx-system",
		},
		Data: map[string][]byte{
			"tls.crt": mockValue, "tls.key": mockValue, "tls.ca": mockValue,
		},
	}
	lbSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "lb-secret",
			Namespace: "nsx-system",
		},
		Data: map[string][]byte{
			"tls.crt": mockValue, "tls.key": mockValue,
		},
	}
	r.client.Create(context.TODO(), nsxSecret)
	r.client.Create(context.TODO(), lbSecret)

	// Secret nil case
	secretChanged, _ := isSecretChanged(nil, nil)
	assert.True(t, secretChanged)
	secretChanged, _ = isSecretChanged(nil, lbSecret)
	assert.True(t, secretChanged)
	secretChanged, _ = isSecretChanged(nsxSecret, nil)
	assert.True(t, secretChanged)

	// Secret equal case, with missing key
	secretChanged, _ = isSecretChanged(nsxSecret, lbSecret)
	assert.False(t, secretChanged)
	// Secret equal, with empty key
	mockSecret := &corev1.Secret{
		Data: map[string][]byte{"tls.crt": mockValue, "tls.key": mockValue, "tls.ca": []byte{}},
	}
	secretChanged, _ = isSecretChanged(nsxSecret, mockSecret)
	assert.False(t, secretChanged)
	// Secret not equal case, with missing key
	mockSecret = &corev1.Secret{
		Data: map[string][]byte{"tls.crt": mockValue, "tls.key": []byte("key")},
	}
	secretChanged, _ = isSecretChanged(nsxSecret, mockSecret)
	assert.True(t, secretChanged)
	// Secret not equal, with all keys
	mockSecret = &corev1.Secret{
		Data: map[string][]byte{"tls.crt": mockValue, "tls.key": []byte("key"), "tls.ca": mockValue},
	}
	secretChanged, _ = isSecretChanged(nsxSecret, mockSecret)
	assert.True(t, secretChanged)
	secretChanged, _ = isSecretChanged(mockSecret, lbSecret)
	assert.True(t, secretChanged)
}

func TestTrustSecretObjectsRequiresRenderedDownstreamSecret(t *testing.T) {
	source := &unstructured.Unstructured{}
	source.SetKind("Secret")
	source.SetName(operatortypes.NsxSecret)
	source.SetNamespace(operatortypes.OperatorNamespace)

	wrongKind := source.DeepCopy()
	wrongKind.SetKind("ConfigMap")
	wrongKind.SetNamespace(operatortypes.NsxNamespace)

	lbSecret := source.DeepCopy()
	lbSecret.SetName(operatortypes.LbSecret)
	lbSecret.SetNamespace(operatortypes.NsxNamespace)

	objs := []*unstructured.Unstructured{source, wrongKind, lbSecret}
	selected, err := trustSecretObjects(objs)
	require.ErrorContains(t, err, operatortypes.NsxNamespace+"/"+operatortypes.NsxSecret)
	assert.Empty(t, selected)

	downstream := source.DeepCopy()
	downstream.SetNamespace(operatortypes.NsxNamespace)
	selected, err = trustSecretObjects(append(objs, downstream))
	require.NoError(t, err)
	require.Len(t, selected, 1)
	assert.Same(t, downstream, selected[0])
}

func TestEnabledNDCMissingSourceDegradesBeforeApply(t *testing.T) {
	ctx := context.Background()
	const namespace = "operator-namespace"
	co := &configv1.ClusterOperator{ObjectMeta: metav1.ObjectMeta{Name: "nsx-ncp"}}
	install := &operatorv1.NcpInstall{ObjectMeta: metav1.ObjectMeta{
		Name: operatortypes.NcpInstallCRDName, Namespace: namespace,
	}}
	config := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: operatortypes.ConfigMapName, Namespace: namespace,
	}, Data: map[string]string{operatortypes.ConfigMapDataKey: `[coe]
cluster = test
adaptor = openshift4
enable_snat = False
[nsx_v3]
nsx_api_managers = manager.example
tier0_gateway = t0
[operator]
ndc_enabled = true
[nsx_node_agent]
mtu = 1500
[k8s]
[ha]
`}}
	network := &configv1.Network{ObjectMeta: metav1.ObjectMeta{Name: operatortypes.NetworkCRDName},
		Spec: configv1.NetworkSpec{
			NetworkType:    operatortypes.NetworkType,
			ClusterNetwork: []configv1.ClusterNetworkEntry{{CIDR: "10.0.0.0/16", HostPrefix: 24}},
			ServiceNetwork: []string{"172.30.0.0/16"},
		},
	}
	schema := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(schema))
	require.NoError(t, configv1.AddToScheme(schema))
	require.NoError(t, operatorv1.SchemeBuilder.AddToScheme(schema))
	kube := fake.NewClientBuilder().WithScheme(schema).WithObjects(co, install, config, network).
		WithStatusSubresource(co, install).WithInterceptorFuncs(interceptor.Funcs{
		Apply: func(context.Context, client.WithWatch, runtime.ApplyConfiguration, ...client.ApplyOption) error {
			t.Fatal("must not apply objects when the authoritative Secret is missing")
			return nil
		},
	}).Build()
	info := &sharedinfo.SharedInfo{AdaptorName: "openshift4"}
	r := &ReconcileConfigMap{client: kube, reader: kube, scheme: schema, sharedInfo: info, Adaptor: &ConfigMapOc{}}
	r.status = statusmanager.New(kube, &statusmanager.FakeRESTMapper{}, co.Name, "1.2.3", namespace, info)
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(config)})
	require.NoError(t, err)
	require.NoError(t, kube.Get(ctx, client.ObjectKeyFromObject(co), co))
	degraded := v1helpers.FindStatusCondition(co.Status.Conditions, configv1.OperatorDegraded)
	require.NotNil(t, degraded)
	assert.Equal(t, configv1.ConditionTrue, degraded.Status)
	assert.Equal(t, "NDCSourceMissing", degraded.Reason)
	assert.Contains(t, degraded.Message, namespace+"/"+operatortypes.NsxSecret)
}
