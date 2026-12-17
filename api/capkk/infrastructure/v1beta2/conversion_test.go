package v1beta2

import (
	"encoding/json"
	"testing"
	"time"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
)

func TestClusterConversion(t *testing.T) {
	now := metav1.NewTime(time.Unix(1700000000, 0).UTC())
	for _, tc := range []struct {
		name        string
		provisioned bool
		ready       bool
		typ         clusterv1.ConditionType
		reason      string
	}{
		{"waiting for endpoint", false, false, "Ready", "WaitingForEndpoint"},
		{"machine count reached, delivery incomplete", true, false, "KKClusterMachineReady", "waiting for kkmachine sync"},
		{"post-init failure", true, false, "Ready", "HostCheckFailed"},
		{"post-init recovery", true, true, "Ready", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := corev1.ConditionFalse
			if tc.ready {
				status = corev1.ConditionTrue
			}
			src := &capkkinfrav1beta1.KKCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns", Annotations: map[string]string{"keep": "value"}},
				Spec: capkkinfrav1beta1.KKClusterSpec{
					ControlPlaneEndpoint:     clusterv1.APIEndpoint{Host: "api.example.test", Port: 6444},
					ControlPlaneEndpointType: ControlPlaneEndpointTypeDNS, HostCheckGroup: "remote", Tolerate: true,
					InventoryHosts: []InventoryHost{{Name: "host", Connector: InventoryHostConnector{
						Type: "ssh", Host: "192.0.2.1", Port: 2222, User: "user",
						SecretRef: &InventoryHostSecretRef{Name: "ssh", PrivateKeyKey: "key", PasswordKey: "password"},
					}, Vars: runtime.RawExtension{Raw: []byte(`{"site":"dc"}`)}}},
					Components: &KKClusterComponentsSpec{
						CNI:             &runtime.RawExtension{Raw: []byte(`{"network":"calico"}`)},
						StorageClass:    &runtime.RawExtension{Raw: []byte(`{"default":true}`)},
						NodeLabelPolicy: &KKClusterNodeLabelPolicy{RemoveControlPlaneTaintForWorkers: true},
					},
				},
				Status: capkkinfrav1beta1.KKClusterStatus{
					ControlPlaneInitialized: tc.provisioned, Ready: tc.ready, ObservedGeneration: 9,
					Conditions: clusterv1.Conditions{{Type: tc.typ, Status: status, Severity: clusterv1.ConditionSeverityWarning,
						Reason: tc.reason, Message: "details", LastTransitionTime: now}},
					Components: map[string]ComponentOperationStatus{"cni": {
						AppliedDigest: "applied", DesiredDigest: "desired", NextRetryAt: &now,
						PendingRevocations: []capkkinfrav1beta1.PendingRevocationRef{{Name: "old-role", UID: "old-role-uid"}},
					}},
				},
			}
			if !tc.provisioned {
				src.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{}
			}
			var spoke KKCluster
			require.NoError(t, spoke.ConvertFrom(src))
			require.Equal(t, tc.provisioned, *spoke.Status.Initialization.Provisioned)
			require.Equal(t, int64(9), spoke.Status.Conditions[0].ObservedGeneration)
			require.Equal(t, src.Status.Conditions, spoke.Status.Deprecated.V1Beta1.Conditions)
			var hub capkkinfrav1beta1.KKCluster
			require.NoError(t, spoke.ConvertTo(&hub))
			require.Equal(t, src, &hub)
			spoke.Spec.InventoryHosts[0].Connector.SecretRef.Name = "modified"
			require.Equal(t, "ssh", src.Spec.InventoryHosts[0].Connector.SecretRef.Name)
		})
	}
}

func TestMachineAndTemplateConversion(t *testing.T) {
	now := metav1.NewTime(time.Unix(1700000000, 0).UTC())
	spec := KKMachineSpec{
		ProviderID: ptr.To("kubekey://demo/host"), Version: ptr.To("v1.36.0"), FailureDomain: ptr.To("zone"),
		Roles: []string{"worker"}, Config: runtime.RawExtension{Raw: []byte(`{"runtime":"containerd"}`)},
		Operation: &KKMachineOperationRecord{BindingID: "binding", OperationID: "op", Action: KKMachineOperationActionProvision,
			InputDigest: "input", Attempt: 2, PlaybookName: "add", PlaybookUID: "playbook-uid", Phase: "Verified", LastVerifiedAt: &now,
			RetryCount: 1, NextRetryAt: &now, FailureReason: "Test", FailureMessage: "details", RetryRequestID: "request"},
		CleanupInfo: &KKMachineCleanupInfo{ClusterName: "demo", ClusterUID: "cluster-uid", HostName: "host", ProviderID: "kubekey://demo/host",
			ControlPlaneEndpointType: ControlPlaneEndpointTypeVIP, VIPAddress: "192.0.2.10", CNIType: "calico", ContainerManager: "containerd",
			KubeVersion: "v1.36.0", Roles: []string{"worker"}, SecretRefName: "ssh"},
	}
	for _, init := range []*capkkinfrav1beta1.KKMachineInitializationStatus{nil, {Provisioned: true}, {Provisioned: false}} {
		src := &capkkinfrav1beta1.KKMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "delivered-without-noderef"}, Spec: spec,
			Status: capkkinfrav1beta1.KKMachineStatus{
				Ready: true, Initialization: init, ObservedGeneration: 4, CertificatesExpiryDate: &now,
				Conditions: clusterv1.Conditions{{Type: "Ready", Status: corev1.ConditionTrue, LastTransitionTime: now}},
			},
		}
		var spoke KKMachine
		require.NoError(t, spoke.ConvertFrom(src))
		require.Equal(t, init == nil || init.Provisioned, *spoke.Status.Initialization.Provisioned)
		var hub capkkinfrav1beta1.KKMachine
		require.NoError(t, spoke.ConvertTo(&hub))
		require.Equal(t, src, &hub)
	}
	template := &capkkinfrav1beta1.KKMachineTemplate{Spec: KKMachineTemplateSpec{Template: KKMachineTemplateResource{
		ObjectMeta: clusterv1.ObjectMeta{Labels: map[string]string{"team": "ops"}, Annotations: map[string]string{"managed": "true"}},
		Spec:       spec,
	}}}
	var spoke KKMachineTemplate
	require.NoError(t, spoke.ConvertFrom(template))
	var hub capkkinfrav1beta1.KKMachineTemplate
	require.NoError(t, spoke.ConvertTo(&hub))
	require.Equal(t, template, &hub)
	var roundTrip KKMachineTemplate
	require.NoError(t, roundTrip.ConvertFrom(&hub))
	require.Equal(t, &spoke, &roundTrip)
	roundTrip.Spec.Template.Spec.CleanupInfo.Roles[0] = "other"
	require.Equal(t, "worker", template.Spec.Template.Spec.CleanupInfo.Roles[0])
}

func TestV1Beta2ConversionThroughStorage(t *testing.T) {
	now := metav1.NewTime(time.Unix(1700000000, 0).UTC())
	ready := metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "Degraded", ObservedGeneration: 11, LastTransitionTime: now}
	paused := metav1.Condition{Type: "Paused", Status: metav1.ConditionTrue, Reason: "Paused", ObservedGeneration: 2, LastTransitionTime: now}
	cluster := &KKCluster{
		Status: KKClusterStatus{
			Initialization: KKClusterInitializationStatus{Provisioned: ptr.To(true)}, ObservedGeneration: 12,
			Conditions: []metav1.Condition{ready, paused}, FailureDomains: []FailureDomain{{
				Name: "zone", ControlPlane: ptr.To(true), Attributes: map[string]string{"region": "test"},
			}}, Deprecated: &KKClusterDeprecatedStatus{V1Beta1: &KKClusterV1Beta1DeprecatedStatus{
				Ready: false, Conditions: clusterv1.Conditions{{Type: "Ready", Status: corev1.ConditionFalse, Severity: clusterv1.ConditionSeverityError}},
			}},
		},
	}
	var hubCluster capkkinfrav1beta1.KKCluster
	require.NoError(t, cluster.ConvertTo(&hubCluster))
	require.False(t, hubCluster.Status.Ready)
	require.True(t, hubCluster.Status.ControlPlaneInitialized)
	require.Contains(t, hubCluster.Annotations, conversionData)
	hubCluster = storageRoundTrip(t, hubCluster)
	var converted KKCluster
	require.NoError(t, converted.ConvertFrom(&hubCluster))
	require.True(t, apiequality.Semantic.DeepEqual(cluster, &converted))

	// A v1beta1 health update must win over stale annotation data while the
	// untouched condition retains its original per-condition generation.
	hubCluster.Status.Ready = true
	hubCluster.Status.Conditions[0].Status = corev1.ConditionTrue
	hubCluster.Status.Conditions[0].Reason = "Recovered"
	hubCluster.Status.ObservedGeneration = 13
	require.NoError(t, converted.ConvertFrom(&hubCluster))
	require.Equal(t, metav1.ConditionTrue, converted.Status.Conditions[0].Status)
	require.Equal(t, int64(13), converted.Status.Conditions[0].ObservedGeneration)
	require.True(t, apiequality.Semantic.DeepEqual(paused, converted.Status.Conditions[1]))
	require.True(t, *converted.Status.Initialization.Provisioned)
	require.True(t, converted.Status.Deprecated.V1Beta1.Ready)

	machine := &KKMachine{Status: KKMachineStatus{
		Initialization: KKMachineInitializationStatus{Provisioned: ptr.To(true)}, ObservedGeneration: 10, Conditions: []metav1.Condition{ready},
		Addresses:     []MachineAddress{{Type: clusterv1.MachineInternalIP, Address: "192.0.2.1"}},
		FailureReason: "Degraded", FailureMessage: "Readiness changed", CertificatesExpiryDate: &now,
	}}
	for _, provisioned := range []*bool{ptr.To(true), ptr.To(false), nil} {
		machine.Status.Initialization.Provisioned = provisioned
		var hub capkkinfrav1beta1.KKMachine
		require.NoError(t, machine.ConvertTo(&hub))
		require.False(t, hub.Status.Ready)
		if provisioned == nil {
			require.Nil(t, hub.Status.Initialization)
		} else {
			require.Equal(t, *provisioned, hub.Status.Initialization.Provisioned)
		}
		hub = storageRoundTrip(t, hub)
		var converted KKMachine
		require.NoError(t, converted.ConvertFrom(&hub))
		require.True(t, apiequality.Semantic.DeepEqual(machine, &converted))
	}
}

func storageRoundTrip[T any](t *testing.T, src T) T {
	t.Helper()
	raw, err := json.Marshal(src)
	require.NoError(t, err)
	var dst T
	require.NoError(t, json.Unmarshal(raw, &dst))
	return dst
}
