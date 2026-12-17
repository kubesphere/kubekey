/*
Copyright 2026 The KubeSphere Authors.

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

package infrastructure

import (
	"context"
	"fmt"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
)

func TestLegacyInPlaceUpgradeSafety(t *testing.T) {
	ctx := context.Background()
	t.Setenv("EXECUTOR_IMAGE", "registry.example/kk/executor:v4.1.0")
	t.Setenv("EXECUTOR_IMAGE_PULLPOLICY", "IfNotPresent")
	t.Setenv("EXECUTOR_VERBOSE", "4")
	scheme := clusterTestScheme(t)

	cluster, kk, machine, kkm := clusterFixture("legacy")
	cluster.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "192.0.2.10", Port: 6443}
	kk.Finalizers = []string{capkkinfrav1beta1.KKClusterFinalizer}
	kk.Spec.InventoryHosts = []capkkinfrav1beta1.InventoryHost{{
		Name: "node-1",
		Connector: capkkinfrav1beta1.InventoryHostConnector{
			Type:     "ssh",
			Host:     "192.0.2.21",
			User:     "root",
			Password: "legacy-inline-password",
		},
	}}
	kk.Status.Ready = true
	kk.Status.ControlPlaneInitialized = true

	// Legacy Inventory: no source annotation, no Spec.CAPKK, no Status.CAPKK, already Ready.
	inv := &kkcorev1.Inventory{
		ObjectMeta: metav1.ObjectMeta{
			Name:       kk.Name,
			Namespace:  kk.Namespace,
			UID:        types.UID("legacy-inv-uid"),
			Finalizers: []string{capkkinfrav1beta1.InventoryCAPKKFinalizer},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(),
				Kind:       "KKCluster",
				Name:       kk.Name,
				UID:        kk.UID,
				Controller: ptr.To(true),
			}},
		},
		Spec: kkcorev1.InventorySpec{
			Hosts: kkcorev1.InventoryHost{
				"node-1": runtime.RawExtension{Raw: []byte(`{"connector":{"type":"ssh","host":"192.0.2.21","user":"root","password":"legacy-inline-password"}}`)},
			},
		},
		Status: kkcorev1.InventoryStatus{
			Ready: true,
			Phase: kkcorev1.InventoryPhaseSucceeded,
		},
	}

	// Legacy running Machine + KKMachine: ProviderID & Ready=true, NodeRef present,
	// but no Spec.Operation, no Spec.CleanupInfo, and no Status.Initialization.
	providerID := "kk://demo/node-1"
	machine.Spec.Version = ptr.To("v1.31.2")
	machine.Status.InfrastructureReady = true
	machine.Status.NodeRef = &corev1.ObjectReference{Kind: "Node", Name: "node-1", UID: types.UID("workload-node-1")}
	conditions.MarkTrue(machine, clusterv1.ReadyCondition)

	kkm.Finalizers = []string{capkkinfrav1beta1.KKMachineFinalizer}
	kkm.Spec.ProviderID = ptr.To(providerID)
	kkm.Spec.Config = runtime.RawExtension{Raw: []byte(`{"cri":{"container_manager":"containerd"},"cni":{"type":"calico"}}`)}
	kkm.Status.Ready = true

	var nextUID int
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(cluster, kk, machine, kkm, inv, &kkcorev1.Playbook{}).
		WithObjects(cluster, kk, machine, kkm, inv, componentAdmissionFixture()).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					nextUID++
					obj.SetUID(types.UID(fmt.Sprintf("uid-%d", nextUID)))
				}
				return cl.Create(ctx, obj, opts...)
			},
		}).
		Build()

	invRec := &InventoryReconciler{Client: c, APIReader: c}
	kmRec := &KKMachineReconciler{
		Client:    c,
		APIReader: c,
		Dispatcher: &ManagedDispatcher{
			Client:    c,
			APIReader: c,
			Scheme:    scheme,
			Config:    executorpod.ExecutorPodConfig{Image: "registry.example/kk/executor:v4.1.0", ImagePullPolicy: corev1.PullIfNotPresent, Verbose: "0"},
		},
	}
	kkRec := &KKClusterReconciler{
		Client:    c,
		APIReader: c,
		Scheme:    scheme,
	}

	// 1. InventoryReconciler backfills legacy Ready binding without deleting or quarantining.
	_, err := invRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(inv)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(inv), inv))
	require.NotNil(t, testInventorySpec(inv))
	binding, ok := testInventorySpec(inv).Bindings["node-1"]
	require.True(t, ok)
	require.Equal(t, capkkinfrav1beta1.InventoryHostBindingReady, binding.State)
	require.Equal(t, providerID, binding.ProviderID)

	// 2. KKMachineReconciler smoothly adopts the verified legacy node in-place:
	// Ready stays true, Initialization.Provisioned becomes true, CleanupInfo is populated,
	// host stays Ready (not Quarantined), and zero add_node Playbooks are created.
	_, err = kmRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kkm)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(kkm), kkm))
	require.True(t, kkm.Status.Ready)
	require.Empty(t, kkm.Status.FailureReason)
	require.NotNil(t, kkm.Status.Initialization)
	require.True(t, kkm.Status.Initialization.Provisioned)
	require.Equal(t, providerID, ptr.Deref(kkm.Spec.ProviderID, ""))
	require.NotNil(t, kkm.Spec.CleanupInfo)
	require.Equal(t, "containerd", kkm.Spec.CleanupInfo.ContainerManager)
	require.Equal(t, "calico", kkm.Spec.CleanupInfo.CNIType)
	require.Nil(t, kkm.Spec.Operation)

	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(inv), inv))
	require.Equal(t, capkkinfrav1beta1.InventoryHostBindingReady, testInventorySpec(inv).Bindings["node-1"].State)

	// 3. Complete the read-only host_check Playbook and reconcile Inventory + KKCluster:
	// KKCluster keeps ControlPlaneInitialized=true, recovers Ready=true, and does NOT
	// dispatch unsolicited CNI/StorageClass upgrades.
	pbs := &kkcorev1.PlaybookList{}
	require.NoError(t, c.List(ctx, pbs, client.InNamespace(kk.Namespace)))
	require.Len(t, pbs.Items, 1)
	require.Equal(t, _const.CAPKKPlaybookHostCheck, pbs.Items[0].Spec.Playbook)
	checkPB := pbs.Items[0].DeepCopy()
	checkPB.Status.Phase = kkcorev1.PlaybookPhaseSucceeded
	checkPB.Status.Statistics = kkcorev1.PlaybookStatistics{Total: 1, Success: 1}
	checkPB.Status.Result = runtime.RawExtension{Raw: []byte(`{"hosts":{"node-1":{"status":"success"}}}`)}
	require.NoError(t, c.Status().Update(ctx, checkPB))

	_, err = invRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(inv)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(inv), inv))
	require.True(t, inv.Status.Ready)

	_, err = kkRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kk)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(kk), kk))
	require.True(t, kk.Status.Ready)
	require.True(t, kk.Status.ControlPlaneInitialized)
	require.True(t, conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterComponentsReadyCondition))
	require.Empty(t, kk.Status.Components)

	require.NoError(t, c.List(ctx, pbs, client.InNamespace(kk.Namespace)))
	for _, pb := range pbs.Items {
		require.NotEqual(t, _const.CAPKKPlaybookAddNode, pb.Spec.Playbook, "legacy node must not be re-bootstrapped")
		require.NotEqual(t, _const.CAPKKPlaybookDeleteNode, pb.Spec.Playbook, "legacy node must not be deleted")
		require.NotEqual(t, _const.CAPKKPlaybookClusterComponents, pb.Spec.Playbook, "legacy cluster must not receive unsolicited component upgrades")
	}

	// 4. Scaling down an adopted legacy node smoothly starts managed delete_node cleanup
	// instead of deadlocking in Quarantined.
	require.NoError(t, c.Delete(ctx, kkm))
	_, err = kmRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kkm)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(kkm), kkm))
	require.NotNil(t, kkm.Spec.Operation)
	require.Equal(t, capkkinfrav1beta1.KKMachineOperationActionCleanup, kkm.Spec.Operation.Action)
	require.Equal(t, phaseIntent, kkm.Spec.Operation.Phase)

	_, err = kmRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kkm)})
	require.NoError(t, err)
	require.NoError(t, c.List(ctx, pbs, client.InNamespace(kk.Namespace)))
	var foundCleanup bool
	for _, pb := range pbs.Items {
		if pb.Spec.Playbook == _const.CAPKKPlaybookDeleteNode {
			foundCleanup = true
		}
	}
	require.True(t, foundCleanup, "adopted legacy node deletion should create a managed delete_node Playbook")

	// 5. Opting into KKCluster.Spec.Components explicitly enables managed component reconciliation.
	kk.Spec.Components = &capkkinfrav1beta1.KKClusterComponentsSpec{
		CNI: &runtime.RawExtension{Raw: []byte(`{"type":"flannel","flannel_version":"v0.28.9"}`)},
	}
	require.NoError(t, c.Update(ctx, kk))
	_, err = kkRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kk)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(kk), kk))
	require.Contains(t, kk.Status.Components, componentCNI)
	require.NotEmpty(t, kk.Status.Components[componentCNI].PlaybookName)
}

func TestLegacyReadyWithoutNodeRefStillQuarantines(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)

	cluster, kk, machine, kkm := clusterFixture("legacy-unverified")
	cluster.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "192.0.2.10", Port: 6443}
	kk.Spec.InventoryHosts = []capkkinfrav1beta1.InventoryHost{{
		Name:      "node-1",
		Connector: capkkinfrav1beta1.InventoryHostConnector{Type: "ssh", Host: "192.0.2.21", User: "root"},
	}}
	inv := clusterInventory(cluster, kk)
	inv.Spec.Hosts = kkcorev1.InventoryHost{
		"node-1": runtime.RawExtension{Raw: []byte(`{"connector":{"type":"ssh","host":"192.0.2.21","user":"root"}}`)},
	}
	providerID := "kk://demo/node-1"
	// Machine has NO NodeRef: legacy Ready cannot be trusted as verified delivery.
	machine.Status.NodeRef = nil
	kkm.Finalizers = []string{capkkinfrav1beta1.KKMachineFinalizer}
	kkm.Spec.ProviderID = ptr.To(providerID)
	kkm.Status.Ready = true
	setTestInventorySpec(inv, &capkkinfrav1beta1.InventoryCAPKKSpec{
		ClusterUID: cluster.UID,
		Bindings: map[string]capkkinfrav1beta1.InventoryHostBinding{
			"node-1": {
				BindingID:     "legacy-binding-1",
				HostName:      "node-1",
				TargetAddress: "192.0.2.21",
				EffectivePort: 22,
				MachineName:   machine.Name,
				MachineUID:    machine.UID,
				KKMachineName: kkm.Name,
				KKMachineUID:  kkm.UID,
				ProviderID:    providerID,
				State:         capkkinfrav1beta1.InventoryHostBindingReady,
			},
		},
	})

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(cluster, kk, machine, kkm, inv).
		WithObjects(cluster, kk, machine, kkm, inv).
		Build()

	kmRec := &KKMachineReconciler{Client: c, APIReader: c}
	_, err := kmRec.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kkm)})
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(kkm), kkm))
	require.False(t, kkm.Status.Ready)
	require.EqualValues(t, capkkinfrav1beta1.KKMachineOperationUnconfirmedReason, kkm.Status.FailureReason)

	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(inv), inv))
	require.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(inv).Bindings["node-1"].State)
}
