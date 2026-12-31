/*
Copyright 2023 The KubeSphere Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1beta1

import (
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer/json"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
)

func TestLegacyKKClusterRoundTrip(t *testing.T) {
	const fixture = `{
		"apiVersion":"infrastructure.cluster.x-k8s.io/v1beta1","kind":"KKCluster",
		"metadata":{"name":"cluster","namespace":"default","creationTimestamp":"2026-01-01T00:00:00Z"},
		"spec":{"inventory":[{"name":"worker","connector":{"type":"ssh","host":"worker.example","user":"root",
			"password":"legacy-placeholder","privateKey":"/keys/legacy"},"vars":{"site":"lab"}}],
			"hostCheckGroup":"all","tolerate":true,"controlPlaneEndpointType":"dns"},
		"status":{"ready":true,"conditions":[{"type":"NodeReached","status":"True","lastTransitionTime":"2026-01-02T03:04:05Z"}]}
	}`
	obj, _ := roundTripCAPKKAPI(t, fixture)
	cluster := obj.(*KKCluster)
	require.True(t, cluster.Spec.ControlPlaneEndpoint.IsZero())
	require.Nil(t, cluster.Spec.InventoryHosts[0].Connector.SecretRef)
	require.Zero(t, cluster.Spec.InventoryHosts[0].Connector.Port)
	require.Nil(t, cluster.Spec.Components)
	require.Nil(t, cluster.Status.Components)

	// The typed-to-unstructured path is also used for Kubernetes API operations.
	unstructuredCluster, err := runtime.DefaultUnstructuredConverter.ToUnstructured(cluster)
	require.NoError(t, err)
	_, found, err := unstructured.NestedFieldNoCopy(unstructuredCluster, "spec", "controlPlaneEndpoint")
	require.NoError(t, err)
	require.False(t, found)
}

func TestKKClusterRoundTripAndDeepCopy(t *testing.T) {
	const fixture = `{
		"apiVersion":"infrastructure.cluster.x-k8s.io/v1beta1","kind":"KKCluster",
		"metadata":{"name":"cluster","namespace":"default","creationTimestamp":"2026-01-01T00:00:00Z"},
		"spec":{"inventory":[{"name":"worker","connector":{"type":"ssh","host":"worker.example","user":"root",
			"port":2222,"secretRef":{"name":"ssh-credentials","passwordKey":"password","privateKeyKey":"identity"}},"vars":null}],
			"controlPlaneEndpointType":"dns","controlPlaneEndpoint":{"host":"cluster.example","port":6443},
			"components":{"cni":{"type":"calico","values":{"replicas":2}},"storageClass":{"local":{"enabled":true}},
				"nodeLabelPolicy":{"removeControlPlaneTaintForWorkers":true}}},
		"status":{"ready":true,"observedGeneration":3,"controlPlaneInitialized":true,
			"conditions":[{"type":"ClusterComponentsReady","status":"False","severity":"Warning",
				"lastTransitionTime":"2026-01-02T03:04:05Z","reason":"ClusterComponentsFailed"}],
			"components":{"cni":{"desiredVersion":"v2","desiredDigest":"sha256:desired","appliedVersion":"v1",
				"appliedDigest":"sha256:applied","operationID":"cni-update","inputDigest":"sha256:input","attempt":2,
				"playbookName":"cni-update-2","playbookUID":"playbook-uid","phase":"Pending",
				"lastVerifiedAt":"2026-01-02T03:04:05Z","retryCount":1,"nextRetryAt":"2026-01-02T03:05:05Z",
				"failureReason":"AuthorizationFailed","failureMessage":"Could not prepare authorization",
				"pendingRevocations":[{"operationID":"cni-update","attempt":1,"playbookUID":"old-playbook-uid",
					"cluster":"workload","apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding",
					"name":"cni-update-1","uid":"role-binding-uid"}]}}}
	}`
	obj, codec := roundTripCAPKKAPI(t, fixture)
	cluster := obj.(*KKCluster)
	require.Equal(t, KKClusterComponentsReadyCondition, cluster.GetConditions()[0].Type)
	require.Equal(t, KKClusterComponentsFailedReason, cluster.GetConditions()[0].Reason)
	require.Equal(t, int32(6443), cluster.Spec.ControlPlaneEndpoint.Port)

	copy := cluster.DeepCopyObject().(*KKCluster)
	require.Equal(t, cluster, copy)
	copy.Spec.ControlPlaneEndpoint.Host = "other.example"
	copy.Spec.InventoryHosts[0].Connector.SecretRef.Name = "other-secret"
	copy.Spec.Components.CNI.Raw[0] = '['
	copy.Spec.Components.StorageClass.Raw[0] = '['
	copy.Spec.Components.NodeLabelPolicy.RemoveControlPlaneTaintForWorkers = false
	copy.GetConditions()[0].Reason = "OtherFailure"
	component := copy.Status.Components["cni"]
	*component.LastVerifiedAt = metav1.Time{}
	*component.NextRetryAt = metav1.Time{}
	component.PendingRevocations[0].UID = "other-role-binding"
	delete(copy.Status.Components, "cni")
	assertCAPKKJSON(t, codec, cluster, fixture)
}

func TestLegacyKKMachineRoundTrip(t *testing.T) {
	const fixture = `{
		"apiVersion":"infrastructure.cluster.x-k8s.io/v1beta1","kind":"KKMachine",
		"metadata":{"name":"machine","namespace":"default","creationTimestamp":"2026-01-01T00:00:00Z"},
		"spec":{"roles":["control-plane"],"providerID":"kk://cluster/control-plane","version":"v1.34.3",
			"failureDomain":"site","config":{"container_manager":"containerd"}},
		"status":{"ready":true,"certificatesExpiryDate":"2026-01-02T03:04:05Z",
			"conditions":[{"type":"Ready","status":"True","lastTransitionTime":"2026-01-01T03:04:05Z"}]}
	}`
	obj, _ := roundTripCAPKKAPI(t, fixture)
	machine := obj.(*KKMachine)
	require.Nil(t, machine.Spec.Operation)
	require.Nil(t, machine.Spec.CleanupInfo)
	require.Nil(t, machine.Status.Initialization)
}

func TestKKMachineRoundTripAndDeepCopy(t *testing.T) {
	const fixture = `{
		"apiVersion":"infrastructure.cluster.x-k8s.io/v1beta1","kind":"KKMachine",
		"metadata":{"name":"machine","namespace":"default","creationTimestamp":"2026-01-01T00:00:00Z"},
		"spec":{"providerID":"kk://cluster/control-plane","config":null,
			"operation":{"bindingID":"binding-1","operationID":"cleanup-1","action":"cleanup","inputDigest":"sha256:input",
				"attempt":2,"playbookName":"cleanup-2","playbookUID":"playbook-uid","phase":"Failed",
				"lastVerifiedAt":"2026-01-02T03:04:05Z","retryCount":1,"nextRetryAt":"2026-01-02T03:05:05Z",
				"failureReason":"CleanupFailed","failureMessage":"Host is unreachable","retryRequestID":"retry-1"},
			"cleanupInfo":{"clusterName":"cluster","clusterUID":"cluster-uid","hostName":"control-plane",
				"providerID":"kk://cluster/control-plane","controlPlaneEndpointType":"kube_vip","vipAddress":"192.0.2.10",
				"cniType":"calico","containerManager":"containerd","kubeVersion":"v1.34.3",
				"roles":["control-plane","worker"],"secretRefName":"ssh-credentials"}},
		"status":{"observedGeneration":5,"initialization":{"provisioned":true},
			"conditions":[{"type":"Ready","status":"False","severity":"Warning",
				"lastTransitionTime":"2026-01-02T03:04:05Z","reason":"CleanupFailed"}]}
	}`
	obj, codec := roundTripCAPKKAPI(t, fixture)
	machine := obj.(*KKMachine)
	require.Equal(t, KKMachineOperationActionCleanup, machine.Spec.Operation.Action)
	require.Equal(t, KKMachineReadyCondition, machine.GetConditions()[0].Type)
	require.Equal(t, KKMachineCleanupFailedReason, machine.GetConditions()[0].Reason)
	require.False(t, machine.Status.Ready)
	require.True(t, machine.Status.Initialization.Provisioned)

	copy := machine.DeepCopyObject().(*KKMachine)
	require.Equal(t, machine, copy)
	copy.Spec.Operation.OperationID = "other-operation"
	*copy.Spec.Operation.LastVerifiedAt = metav1.Time{}
	*copy.Spec.Operation.NextRetryAt = metav1.Time{}
	copy.Spec.CleanupInfo.SecretRefName = "other-secret"
	copy.Spec.CleanupInfo.Roles[0] = "other-role"
	copy.Status.Initialization.Provisioned = false
	copy.GetConditions()[0].Reason = KKMachineOperationUnconfirmedReason
	conditions := clusterv1beta1.Conditions{{Type: KKMachinePausedCondition, Reason: KKMachinePausedReason}}
	copy.SetConditions(conditions)
	require.Equal(t, conditions, copy.GetConditions())
	assertCAPKKJSON(t, codec, machine, fixture)
}

func roundTripCAPKKAPI(t *testing.T, fixture string) (runtime.Object, *json.Serializer) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, AddToScheme(scheme))
	jsonCodec := json.NewSerializerWithOptions(json.DefaultMetaFactory, scheme, scheme, json.SerializerOptions{Strict: true})
	yamlCodec := json.NewSerializerWithOptions(json.DefaultMetaFactory, scheme, scheme, json.SerializerOptions{Yaml: true, Strict: true})
	obj, _, err := jsonCodec.Decode([]byte(fixture), nil, nil)
	require.NoError(t, err)
	assertCAPKKJSON(t, jsonCodec, obj, fixture)
	yaml, err := runtime.Encode(yamlCodec, obj)
	require.NoError(t, err)
	decoded, _, err := yamlCodec.Decode(yaml, nil, nil)
	require.NoError(t, err)
	assertCAPKKJSON(t, jsonCodec, decoded, fixture)
	return obj, jsonCodec
}

func assertCAPKKJSON(t *testing.T, codec runtime.Encoder, obj runtime.Object, fixture string) {
	t.Helper()
	encoded, err := runtime.Encode(codec, obj)
	require.NoError(t, err)
	require.JSONEq(t, fixture, string(encoded))
}
