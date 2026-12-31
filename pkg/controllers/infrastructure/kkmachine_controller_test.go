package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sync/atomic"
	"testing"
	"time"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

type kkMachineFixture struct {
	t         *testing.T
	ctx       context.Context
	r         *KKMachineReconciler
	c         client.WithWatch
	now       time.Time
	cluster   *clusterv1.Cluster
	kkcluster *capkkinfrav1beta1.KKCluster
	km        *capkkinfrav1beta1.KKMachine
	machine   *clusterv1.Machine
	inv       *kkcorev1.Inventory
	bootstrap *corev1.Secret
}

func newKKMachineFixture(t *testing.T) *kkMachineFixture {
	inventoryExecutorConfig(t)
	ns := "workload"
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(name + "-uid")}
	}
	f := &kkMachineFixture{t: t, ctx: t.Context(), now: time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)}
	f.cluster = &clusterv1.Cluster{ObjectMeta: meta("capi"), Spec: clusterv1.ClusterSpec{
		ControlPlaneEndpoint: clusterv1.APIEndpoint{Host: "workload.example", Port: 6443},
		InfrastructureRef:    &corev1.ObjectReference{APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(), Kind: "KKCluster", Name: "infrastructure"},
	}}
	f.kkcluster = &capkkinfrav1beta1.KKCluster{ObjectMeta: meta("infrastructure"), Spec: capkkinfrav1beta1.KKClusterSpec{
		ControlPlaneEndpointType: capkkinfrav1beta1.ControlPlaneEndpointTypeDNS,
		InventoryHosts: []capkkinfrav1beta1.InventoryHost{
			{Name: "node-a", Connector: capkkinfrav1beta1.InventoryHostConnector{
				Type: "ssh", Host: "192.0.2.10", Port: 22,
				SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{Name: "node-ssh", PrivateKeyKey: "identity"},
			}},
		},
	}}
	f.machine = &clusterv1.Machine{ObjectMeta: meta("machine"), Spec: clusterv1.MachineSpec{
		ClusterName: f.cluster.Name, Version: ptr.To("v1.32.8"),
		Bootstrap:         clusterv1.Bootstrap{DataSecretName: ptr.To("cabpk-data")},
		InfrastructureRef: corev1.ObjectReference{APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(), Kind: "KKMachine", Name: "hardware"},
	}}
	f.km = &capkkinfrav1beta1.KKMachine{ObjectMeta: meta("hardware")}
	f.km.Finalizers = []string{capkkinfrav1beta1.KKMachineFinalizer}
	f.km.Labels = map[string]string{clusterv1.ClusterNameLabel: f.cluster.Name}
	ssh := &corev1.Secret{ObjectMeta: meta("node-ssh"), Data: map[string][]byte{"identity": []byte("ssh-test-key"), "unrelated": []byte("ignored")}}
	f.bootstrap = &corev1.Secret{ObjectMeta: meta("cabpk-data"), Data: map[string][]byte{"value": []byte(`#cloud-config
write_files:
- path: /run/kubeadm/kubeadm-join-config.yaml
  content: |
    apiVersion: kubeadm.k8s.io/v1beta4
    kind: JoinConfiguration
    nodeRegistration:
      criSocket: unix:///var/run/containerd/containerd.sock
runcmd:
- kubeadm join --config /run/kubeadm/kubeadm-join-config.yaml
`), "format": []byte("cloud-config")}}
	binding := capkkinfrav1beta1.InventoryHostBinding{BindingID: "binding-a", HostName: "node-a",
		TargetAddress: "192.0.2.10", EffectivePort: 22, MachineName: f.machine.Name, MachineUID: f.machine.UID,
		KKMachineName: f.km.Name, KKMachineUID: f.km.UID, State: capkkinfrav1beta1.InventoryHostBindingReserved, Roles: []string{"worker"}}
	hosts, err := converter.ConvertKKClusterToInventoryHost(f.kkcluster)
	require.NoError(t, err)
	f.inv = &kkcorev1.Inventory{ObjectMeta: meta("owned-hosts"), Spec: kkcorev1.InventorySpec{
		Hosts: hosts,
	}}
	setTestInventorySpec(f.inv, &capkkinfrav1beta1.InventoryCAPKKSpec{ClusterUID: f.cluster.UID, Bindings: map[string]capkkinfrav1beta1.InventoryHostBinding{binding.HostName: binding}})
	for _, edge := range [][2]client.Object{{f.cluster, f.kkcluster}, {f.machine, f.km}, {f.kkcluster, f.inv}} {
		require.NoError(t, controllerutil.SetControllerReference(edge[0], edge[1], _const.Scheme))
	}
	f.c = fake.NewClientBuilder().WithScheme(_const.Scheme).
		WithStatusSubresource(f.km, f.machine, &kkcorev1.Playbook{}, &corev1.Pod{}).
		WithObjects(f.cluster, f.kkcluster, f.machine, f.km, f.inv, ssh, f.bootstrap).
		Build()
	f.setInterceptors(interceptor.Funcs{})
	return f
}

func (f *kkMachineFixture) setInterceptors(hooks interceptor.Funcs) {
	var uid atomic.Int32
	originalCreate := hooks.Create
	hooks.Create = func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if obj.GetCreationTimestamp().Time.IsZero() {
			obj.SetCreationTimestamp(metav1.NewTime(f.now))
		}
		if obj.GetUID() == "" {
			obj.SetUID(types.UID(fmt.Sprintf("%s-%d", obj.GetName(), uid.Add(1))))
		}
		if originalCreate != nil {
			return originalCreate(ctx, c, obj, opts...)
		}
		return c.Create(ctx, obj, opts...)
	}
	c := interceptor.NewClient(f.c, hooks)
	now := func() time.Time { return f.now }
	f.r = &KKMachineReconciler{Client: c, APIReader: f.c, Now: now,
		Dispatcher: &ManagedDispatcher{Client: c, APIReader: f.c, Scheme: _const.Scheme,
			Config: executorpod.ExecutorPodConfig{Image: "registry.example/kk:v4", ImagePullPolicy: corev1.PullIfNotPresent, Verbose: "4"}}}
}

func (f *kkMachineFixture) step() (reconcile.Result, error) {
	return f.r.Reconcile(f.ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(f.km)})
}

func (f *kkMachineFixture) run(steps int) {
	f.t.Helper()
	for range steps {
		_, err := f.step()
		require.NoError(f.t, err)
		var pbs kkcorev1.PlaybookList
		require.NoError(f.t, f.c.List(f.ctx, &pbs))
		for i := range pbs.Items {
			reconcileExecutor(f.t, f.r.Client, &pbs.Items[i])
		}
	}
}

func (f *kkMachineFixture) get(obj client.Object) {
	f.t.Helper()
	require.NoError(f.t, f.c.Get(f.ctx, client.ObjectKeyFromObject(obj), obj))
}

func (f *kkMachineFixture) playbook() *kkcorev1.Playbook {
	f.t.Helper()
	f.get(f.km)
	require.NotNil(f.t, f.km.Spec.Operation, f.km.Status.FailureMessage)
	pb, err := f.r.operationPlaybook(f.ctx, f.km)
	require.NoError(f.t, err)
	require.NotNil(f.t, pb, f.km.Status.FailureMessage)
	return pb
}

func (f *kkMachineFixture) pod(pb *kkcorev1.Playbook) *corev1.Pod {
	f.t.Helper()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: pb.Namespace, Name: managedPodName(pb)}}
	f.get(pod)
	return pod
}

func (f *kkMachineFixture) complete(pb *kkcorev1.Playbook, phase kkcorev1.PlaybookPhase, result string, started bool) {
	f.t.Helper()
	f.get(pb)
	pb.Status.Phase = phase
	if result != "" {
		pb.Status.Result.Raw = []byte(result)
	}
	if started {
		pb.Status.Statistics.Total = 1
	}
	require.NoError(f.t, f.c.Status().Update(f.ctx, pb))
	pod := f.pod(pb)
	pod.Status.Phase = corev1.PodPhase(phase)
	require.NoError(f.t, f.c.Status().Update(f.ctx, pod))
}

func matchingResult(pb *kkcorev1.Playbook) string {
	m := testPlaybookMetadata(pb)
	return fmt.Sprintf(`{"bindingID":%q,"operationID":%q,"targetHost":%q,"providerID":"kk://capi/node-a","verified":true}`,
		m.BindingID, m.OperationID, m.TargetHost)
}

func TestKKMachineWatchMappingsAndProviderIdentity(t *testing.T) {
	f := newKKMachineFixture(t)
	req := []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(f.km)}}
	require.Equal(t, req, f.r.inventoryToMachines(f.ctx, f.inv))
	require.Equal(t, req, f.r.machineToKKMachine(f.ctx, f.machine))
	require.Equal(t, req, f.r.clusterToMachines(f.ctx, f.cluster))
	require.Equal(t, req, f.r.kkclusterToMachines(f.ctx, f.kkcluster))
	stale := f.inv.DeepCopy()
	b := testInventorySpec(stale).Bindings["node-a"]
	b.KKMachineUID = "old"
	{
		state := testInventorySpec(stale)
		state.Bindings["node-a"] = b
		setTestInventorySpec(stale, state)
	}
	require.Empty(t, f.r.inventoryToMachines(f.ctx, stale))
	f.run(1)
	f.get(f.km)
	require.Equal(t, "kk://capi/node-a", ptr.Deref(f.km.Spec.ProviderID, ""))
	require.Equal(t, "node-ssh", f.km.Spec.CleanupInfo.SecretRefName)
	f.km.Spec.ProviderID = ptr.To("kk://capi/other")
	require.NoError(t, f.c.Update(f.ctx, f.km))
	f.run(1)
	f.get(f.km)
	require.Equal(t, "kk://capi/other", *f.km.Spec.ProviderID)
	require.EqualValues(t, "IdentityConflict", f.km.Status.FailureReason)
}

func TestKKMachineRecoversPlaybookCreateBeforeWriteBack(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(2)
	var interrupted bool
	f.setInterceptors(interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if kkm, ok := obj.(*capkkinfrav1beta1.KKMachine); ok && kkm.Spec.Operation.PlaybookUID != "" && !interrupted {
			interrupted = true
			return apierrors.NewConflict(capkkinfrav1beta1.SchemeGroupVersion.WithResource("kkmachines").GroupResource(), obj.GetName(), fmt.Errorf("interrupted write-back"))
		}
		return c.Patch(ctx, obj, patch, opts...)
	}})
	_, err := f.step()
	require.True(t, apierrors.IsConflict(err), "%v", err)
	f.get(f.km)
	require.Empty(t, f.km.Spec.Operation.PlaybookUID)
	var pbs kkcorev1.PlaybookList
	require.NoError(t, f.c.List(f.ctx, &pbs))
	require.Len(t, pbs.Items, 1)
	f.run(2)
	require.Equal(t, pbs.Items[0].UID, f.playbook().UID)
	require.NoError(t, f.c.List(f.ctx, &pbs))
	require.Len(t, pbs.Items, 1)
}

func TestKKMachinePublishesAfterPreparingAccess(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(2)
	f.setInterceptors(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if pb, ok := obj.(*kkcorev1.Playbook); ok {
			for _, grant := range attemptResources(pb) {
				require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(grant), grant))
				require.True(t, ownedAttemptResource(grant, pb))
			}
		}
		return c.Create(ctx, obj, opts...)
	}})
	_, err := f.step()
	require.NoError(t, err)
	pb := f.playbook()
	var pods corev1.PodList
	require.NoError(t, f.c.List(f.ctx, &pods))
	require.Empty(t, pods.Items)
	reconcileExecutor(t, f.r.Client, pb)
	reconcileExecutor(t, f.r.Client, pb)
	require.NoError(t, f.c.List(f.ctx, &pods))
	require.Len(t, pods.Items, 1)
}

func TestKKMachineUncachedPauseBeforePublication(t *testing.T) {
	for _, parent := range []string{"Cluster", "KKCluster", "KKMachine"} {
		t.Run(parent, func(t *testing.T) {
			f := newKKMachineFixture(t)
			f.run(2)
			f.setInterceptors(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if err := c.Create(ctx, obj, opts...); err != nil {
						return err
					}
					if _, ok := obj.(*rbacv1.RoleBinding); !ok {
						return nil
					}
					var target client.Object
					switch parent {
					case "Cluster":
						f.get(f.cluster)
						f.cluster.Spec.Paused = true
						target = f.cluster
					case "KKCluster":
						f.get(f.kkcluster)
						target = f.kkcluster
					case "KKMachine":
						f.get(f.km)
						target = f.km
					}
					setAnnotation(target, clusterv1.PausedAnnotation, "")
					return c.Update(ctx, target)
				},
			})
			// Pausing the KKMachine can also conflict with deferred status persistence.
			_, err := f.step()
			if !apierrors.IsConflict(err) {
				require.NoError(t, err)
			}
			var pbs kkcorev1.PlaybookList
			require.NoError(t, f.c.List(f.ctx, &pbs))
			require.Empty(t, pbs.Items)
			var pods corev1.PodList
			require.NoError(t, f.c.List(f.ctx, &pods))
			require.Empty(t, pods.Items)
		})
	}
}

func TestKKMachineUnconfirmedSuccessAndLostPod(t *testing.T) {
	for _, scenario := range []string{"empty", "localhost", "wrong-binding", "pod-lost"} {
		t.Run(scenario, func(t *testing.T) {
			f := newKKMachineFixture(t)
			f.run(4)
			pb := f.playbook()
			switch scenario {
			case "empty":
				f.complete(pb, kkcorev1.PlaybookPhaseSucceeded, "", false)
			case "localhost":
				f.complete(pb, kkcorev1.PlaybookPhaseSucceeded, `{"targetHost":"localhost","verified":true}`, false)
			case "wrong-binding":
				f.complete(pb, kkcorev1.PlaybookPhaseSucceeded, fmt.Sprintf(`{"bindingID":"wrong","operationID":%q,"targetHost":"node-a","providerID":"kk://capi/node-a","verified":true}`, testPlaybookMetadata(pb).OperationID), true)
			case "pod-lost":
				pb.Status.Statistics.Total = 1
				require.NoError(t, f.c.Status().Update(f.ctx, pb))
				require.NoError(t, f.c.Delete(f.ctx, f.pod(pb)))
			}
			f.run(4)
			f.get(f.km)
			f.get(f.inv)
			require.EqualValues(t, "OperationUnconfirmed", f.km.Status.FailureReason)
			require.False(t, f.km.Status.Ready)
			require.False(t, delivered(f.km))
			require.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(f.inv).Bindings["node-a"].State)
			var pods corev1.PodList
			require.NoError(t, f.c.List(f.ctx, &pods))
			require.Empty(t, pods.Items)
		})
	}
}

func TestKKMachineVerifiedDeliveryAndIndependentRevocation(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(4)
	pb := f.playbook()
	f.get(f.inv)
	for _, obj := range attemptResources(pb) {
		f.get(obj)
		require.True(t, ownedAttemptResource(obj, pb))
	}
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: pb.Namespace, Name: pb.Name}}
	f.get(role)
	require.Equal(t, []string{pb.Name}, role.Rules[0].ResourceNames)
	require.Equal(t, []string{pb.Name}, role.Rules[1].ResourceNames)
	require.Equal(t, []string{f.inv.Name}, role.Rules[2].ResourceNames)
	for _, v := range pb.Spec.Volumes {
		if v.Secret != nil && v.Name == "ssh" {
			require.Equal(t, []corev1.KeyToPath{{Key: "identity", Path: "identity"}}, v.Secret.Items)
		}
	}
	f.complete(pb, kkcorev1.PlaybookPhaseSucceeded, matchingResult(pb), true)
	f.run(5)
	f.get(f.km)
	require.Nil(t, f.machine.Status.NodeRef)
	require.True(t, delivered(f.km))
	require.True(t, f.km.Status.Ready)
	require.True(t, conditions.IsTrue(f.km, clusterv1.ReadyCondition))
	f.get(pb)
	require.NotEmpty(t, pb.Annotations[dispatchCancelledAnnotation])
	require.False(t, controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer))
	for _, obj := range attemptResources(pb) {
		require.True(t, apierrors.IsNotFound(f.c.Get(f.ctx, client.ObjectKeyFromObject(obj), obj)))
	}
	f.get(f.inv)
	require.Empty(t, testInventorySpec(f.inv).Bindings["node-a"].PendingRevocations)
	f.get(f.machine)
	conditions.MarkFalse(f.machine, clusterv1.MachineHealthCheckSucceededCondition, "Unhealthy", clusterv1.ConditionSeverityWarning, "")
	require.NoError(t, f.c.Status().Update(f.ctx, f.machine))
	f.run(1)
	f.get(f.km)
	require.True(t, delivered(f.km))
	require.False(t, f.km.Status.Ready)
	require.True(t, conditions.IsFalse(f.km, clusterv1.ReadyCondition))
}

func TestKKMachineConfigFailureWaitsAndTransientRetryBudget(t *testing.T) {
	t.Run("invalid bootstrap", func(t *testing.T) {
		f := newKKMachineFixture(t)
		f.run(4)
		pb := f.playbook()
		f.complete(pb, kkcorev1.PlaybookPhaseFailed, "", false)
		pb.Status.FailureMessage = "InvalidBootstrapData: preflight failed"
		require.NoError(t, f.c.Status().Update(f.ctx, pb))
		f.run(5)
		f.now = f.now.Add(time.Hour)
		result, err := f.step()
		require.NoError(t, err)
		require.Zero(t, result.RequeueAfter)
		f.get(f.km)
		require.EqualValues(t, "InvalidBootstrapData", f.km.Status.FailureReason)
		require.EqualValues(t, 1, f.km.Spec.Operation.Attempt)
	})
	t.Run("retry count", func(t *testing.T) {
		f := newKKMachineFixture(t)
		f.km.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{Phase: phaseTransient, Attempt: 1}
		for i := range maxMachineRetries {
			result, err := f.r.retryTransient(f.km)
			require.NoError(t, err)
			require.Equal(t, machinePoll<<i, result.RequeueAfter)
			again, err := f.r.retryTransient(f.km)
			require.NoError(t, err)
			require.Equal(t, result, again)
			require.EqualValues(t, i+1, f.km.Spec.Operation.RetryCount)
			f.now = f.now.Add(result.RequeueAfter)
			result, err = f.r.retryTransient(f.km)
			require.NoError(t, err)
			require.Equal(t, time.Millisecond, result.RequeueAfter)
			f.km.Spec.Operation.Phase = phaseTransient
		}
		result, err := f.r.retryTransient(f.km)
		require.NoError(t, err)
		require.Empty(t, result)
		require.EqualValues(t, "RetryBudgetExhausted", f.km.Status.FailureReason)
	})
	t.Run("elapsed time", func(t *testing.T) {
		f := newKKMachineFixture(t)
		f.km.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{Phase: phaseTransient, Attempt: 1}
		_, err := f.r.retryTransient(f.km)
		require.NoError(t, err)
		f.now = f.now.Add(maxRetryElapsed)
		result, err := f.r.retryTransient(f.km)
		require.NoError(t, err)
		require.Empty(t, result)
		require.EqualValues(t, 1, f.km.Spec.Operation.RetryCount)
		require.EqualValues(t, "RetryBudgetExhausted", f.km.Status.FailureReason)
	})
}

func TestKKMachineDeletion(t *testing.T) {
	t.Run("never started", func(t *testing.T) {
		f := newKKMachineFixture(t)
		f.run(2)
		_, err := f.step()
		require.NoError(t, err)
		require.NoError(t, f.c.Delete(f.ctx, f.km))
		f.run(9)
		require.True(t, apierrors.IsNotFound(f.c.Get(f.ctx, client.ObjectKeyFromObject(f.km), f.km)))
		f.get(f.inv)
		require.Empty(t, testInventorySpec(f.inv).Bindings)
		var pbs kkcorev1.PlaybookList
		require.NoError(t, f.c.List(f.ctx, &pbs))
		require.Len(t, pbs.Items, 1)
		require.Equal(t, _const.CAPKKPlaybookAddNode, pbs.Items[0].Spec.Playbook)
		require.False(t, controllerutil.ContainsFinalizer(&pbs.Items[0], kkcorev1.PlaybookCompletedFinalizer))
	})
	t.Run("install started", func(t *testing.T) {
		f := newKKMachineFixture(t)
		f.run(4)
		pb := f.playbook()
		pb.Status.Statistics.Total = 1
		require.NoError(t, f.c.Status().Update(f.ctx, pb))
		require.NoError(t, f.c.Delete(f.ctx, f.km))
		f.run(6)
		f.get(f.km)
		require.True(t, controllerutil.ContainsFinalizer(f.km, capkkinfrav1beta1.KKMachineFinalizer))
		require.EqualValues(t, "OperationUnconfirmed", f.km.Status.FailureReason)
		require.Equal(t, capkkinfrav1beta1.KKMachineOperationActionProvision, f.km.Spec.Operation.Action)
		f.get(f.inv)
		require.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(f.inv).Bindings["node-a"].State)
	})
	t.Run("cleanup without parents and no NodeRef", func(t *testing.T) {
		f := newKKMachineFixture(t)
		f.run(4)
		add := f.playbook()
		f.complete(add, kkcorev1.PlaybookPhaseSucceeded, matchingResult(add), true)
		f.run(5)
		require.NoError(t, f.c.Delete(f.ctx, f.km))
		require.NoError(t, f.c.Delete(f.ctx, f.cluster))
		require.NoError(t, f.c.Delete(f.ctx, f.kkcluster))
		require.NoError(t, f.c.Delete(f.ctx, f.bootstrap))
		f.run(3)
		cleanup := f.playbook()
		require.Equal(t, _const.CAPKKPlaybookDeleteNode, cleanup.Spec.Playbook)
		require.NotNil(t, testPlaybookMetadata(cleanup))
		f.complete(cleanup, kkcorev1.PlaybookPhaseSucceeded, matchingResult(cleanup), true)
		f.run(5)
		f.get(f.km)
		require.True(t, controllerutil.ContainsFinalizer(f.km, capkkinfrav1beta1.KKMachineFinalizer))
		require.Equal(t, phaseVerified, f.km.Spec.Operation.Phase)
		f.get(f.inv)
		b := testInventorySpec(f.inv).Bindings["node-a"]
		b.State = capkkinfrav1beta1.InventoryHostBindingReclaiming
		op := f.km.Spec.Operation
		b.CleanupEvidence = &capkkinfrav1beta1.HostCleanupEvidence{BindingID: b.BindingID, OperationID: op.OperationID,
			Attempt: op.Attempt, PlaybookName: cleanup.Name, PlaybookUID: cleanup.UID, VerifiedAt: metav1.NewTime(f.now)}
		{
			state := testInventorySpec(f.inv)
			state.Bindings[b.HostName] = b
			setTestInventorySpec(f.inv, state)
		}
		require.NoError(t, f.c.Update(f.ctx, f.inv))
		f.run(1)
		require.True(t, apierrors.IsNotFound(f.c.Get(f.ctx, client.ObjectKeyFromObject(f.km), f.km)))
	})
	t.Run("failed or missing cleanup", func(t *testing.T) {
		for _, lost := range []bool{false, true} {
			f := newKKMachineFixture(t)
			f.run(4)
			add := f.playbook()
			f.complete(add, kkcorev1.PlaybookPhaseSucceeded, matchingResult(add), true)
			f.run(5)
			require.NoError(t, f.c.Delete(f.ctx, f.km))
			f.run(3)
			cleanup := f.playbook()
			want := "CleanupFailed"
			if lost {
				require.NoError(t, f.c.Delete(f.ctx, add))
				cleanup.Finalizers = nil
				require.NoError(t, f.c.Update(f.ctx, cleanup))
				require.NoError(t, f.c.Delete(f.ctx, cleanup))
				want = "OperationUnconfirmed"
			} else {
				f.complete(cleanup, kkcorev1.PlaybookPhaseFailed, "", true)
			}
			f.run(4)
			f.get(f.km)
			f.get(f.inv)
			require.True(t, controllerutil.ContainsFinalizer(f.km, capkkinfrav1beta1.KKMachineFinalizer))
			require.EqualValues(t, want, f.km.Status.FailureReason)
			require.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(f.inv).Bindings["node-a"].State)
		}
	})
}

func TestManagedCleanupRevokesBeforeDelayedPodAdmission(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(2)
	_, err := f.step()
	require.NoError(t, err)
	pb := f.playbook()
	enter, unblock := make(chan struct{}), make(chan struct{})
	f.setInterceptors(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if pod, ok := obj.(*corev1.Pod); ok {
			close(enter)
			<-unblock
			if err := c.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: pod.Spec.ServiceAccountName}, &corev1.ServiceAccount{}); err != nil {
				return err
			}
		}
		return c.Create(ctx, obj, opts...)
	}})
	started := make(chan error, 1)
	go func() {
		r := &core.PlaybookReconciler{Client: f.r.Client}
		_, err := r.Reconcile(f.ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(pb)})
		started <- err
	}()
	select {
	case <-enter:
	case <-time.After(3 * time.Second):
		t.Fatal("executor reconciler did not reach Pod creation")
	}

	done, err := f.r.dispatcher().ReconcileManagedPlaybookCleanup(f.ctx, f.km, pb, "cancelled", true, nil, nil)
	close(unblock)
	require.NoError(t, err)
	require.False(t, done)
	require.Error(t, <-started)
	f.get(pb)
	require.NotEmpty(t, pb.Annotations[dispatchCancelledAnnotation])
	require.True(t, controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer))
	reconcileExecutor(t, f.r.Client, pb)
	f.get(pb)
	done, err = f.r.dispatcher().ReconcileManagedPlaybookCleanup(f.ctx, f.km, pb, "cancelled", true, nil, nil)
	require.NoError(t, err)
	require.False(t, done)
	f.get(pb)
	require.False(t, controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer))
	require.True(t, apierrors.IsNotFound(f.c.Get(f.ctx, client.ObjectKey{Namespace: pb.Namespace, Name: managedPodName(pb)}, &corev1.Pod{})))
}

func TestKKMachineAuthorizedHandover(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(4)
	pb := f.playbook()
	pb.Status.Statistics.Total = 1
	require.NoError(t, f.c.Status().Update(f.ctx, pb))
	require.NoError(t, f.c.Delete(f.ctx, f.km))
	f.run(6)
	f.get(f.km)
	op := f.km.Spec.Operation
	request := machineRecoveryGrant{Namespace: f.km.Namespace, MachineUID: f.km.UID, BindingID: op.BindingID, OperationID: op.OperationID,
		Attempt: op.Attempt, RequestID: "request-1", Action: "handover", Actor: "operator", Reason: "Host requires offline reimage", AuditRef: "incident-27"}
	data, err := json.Marshal(request)
	require.NoError(t, err)
	setAnnotation(f.km, recoveryRequestAnnotation, string(data))
	require.NoError(t, f.c.Update(f.ctx, f.km))
	f.run(2)
	f.get(f.km)
	require.EqualValues(t, "RecoveryNotAuthorized", f.km.Status.FailureReason)
	f.r.recoveryGrants = []machineRecoveryGrant{request}
	f.run(3)
	require.True(t, apierrors.IsNotFound(f.c.Get(f.ctx, client.ObjectKeyFromObject(f.km), f.km)))
	f.get(f.inv)
	b := testInventorySpec(f.inv).Bindings["node-a"]
	require.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, b.State)
	require.Equal(t, request.AuditRef, b.HandoverAudit.AuditRef)
	var secrets corev1.SecretList
	require.NoError(t, f.c.List(f.ctx, &secrets, client.InNamespace(f.km.Namespace)))
	found := false
	for _, sec := range secrets.Items {
		if sec.Type == "kubekey.kubesphere.io/handover-audit" {
			found = true
			require.Empty(t, sec.OwnerReferences)
			require.JSONEq(t, string(data), string(sec.Data["audit"]))
		}
	}
	require.True(t, found)
}

func TestManagedDispatcherRejectsInvalidConfigAndWebhook(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(2)
	f.r.Dispatcher.Config.Image = "capkk-executor-image"
	f.run(1)
	var pbs kkcorev1.PlaybookList
	require.NoError(t, f.c.List(f.ctx, &pbs))
	require.Empty(t, pbs.Items)
	f.get(f.km)
	require.EqualValues(t, "InvalidConfiguration", f.km.Status.FailureReason)

	scheme := runtime.NewScheme()
	require.NoError(t, admissionv1.AddToScheme(scheme))
	fail := admissionv1.Fail
	hook := &admissionv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "validate-capkk"},
		Webhooks: []admissionv1.ValidatingWebhook{{
			Name: "status.playbook.capkk.kubesphere.io", FailurePolicy: &fail,
			ClientConfig: admissionv1.WebhookClientConfig{Service: &admissionv1.ServiceReference{
				Name: "capkk-webhook-service", Namespace: "capkk-system", Path: ptr.To("/validate-kubekey-kubesphere-io-v1-playbook-status")}},
			Rules: []admissionv1.RuleWithOperations{{Operations: []admissionv1.OperationType{admissionv1.Update}, Rule: admissionv1.Rule{
				APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, APIVersions: []string{"v1"}, Resources: []string{"playbooks/status"}}}},
		}}}
	reader := fake.NewClientBuilder().WithScheme(scheme).Build()
	require.Error(t, VerifyManagedStatusWebhook(f.ctx, reader))
	require.NoError(t, reader.Create(f.ctx, hook))
	require.NoError(t, VerifyManagedStatusWebhook(f.ctx, reader))
	hook.Webhooks[0].Rules[0].Resources = []string{"playbooks"}
	require.NoError(t, reader.Update(f.ctx, hook))
	require.Error(t, VerifyManagedStatusWebhook(f.ctx, reader))
}

func TestClusterScopeKeepsAllDeploymentsAndSameNamespaceInventory(t *testing.T) {
	f := newKKMachineFixture(t)
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(f.cluster)}
	scope, err := newClusterScope(f.ctx, f.c, req)
	require.NoError(t, err)
	require.Empty(t, scope.MachineDeployments)
	require.NotNil(t, scope.MachineDeployment)
	for _, name := range []string{"workers-b", "workers-a"} {
		md := &clusterv1.MachineDeployment{ObjectMeta: metav1.ObjectMeta{Namespace: f.cluster.Namespace, Name: name, UID: types.UID(name)}}
		require.NoError(t, controllerutil.SetControllerReference(f.cluster, md, _const.Scheme))
		require.NoError(t, f.c.Create(f.ctx, md))
	}
	unrelated := f.inv.DeepCopy()
	unrelated.Namespace, unrelated.ResourceVersion, unrelated.UID = "other", "", "other-inventory"
	require.NoError(t, f.c.Create(f.ctx, unrelated))
	stale := f.inv.DeepCopy()
	stale.Name, stale.ResourceVersion, stale.UID = "stale-inventory", "", "stale-inventory"
	stale.OwnerReferences[0].UID = "old-owner"
	require.NoError(t, f.c.Create(f.ctx, stale))
	scope, err = newClusterScope(f.ctx, f.c, req)
	require.NoError(t, err)
	require.Len(t, scope.MachineDeployments, 2)
	require.Equal(t, "workers-a", scope.MachineDeployment.Name)
	require.Equal(t, client.ObjectKeyFromObject(f.inv), client.ObjectKeyFromObject(scope.Inventory))
}

func TestManagedMountsByOperation(t *testing.T) {
	f := newKKMachineFixture(t)
	scope := &clusterScope{Request: reconcile.Request{NamespacedName: client.ObjectKeyFromObject(f.cluster)}}
	ssh := &capkkinfrav1beta1.InventoryHostSecretRef{Name: "node-ssh", PrivateKeyKey: "identity"}
	for _, tc := range []struct {
		entry, kubeconfig string
		want              []string
	}{
		{entry: _const.CAPKKPlaybookHostCheck, kubeconfig: "capi-kubeconfig", want: []string{"node-ssh"}},
		{entry: _const.CAPKKPlaybookAddNode, kubeconfig: "capi-kubeconfig", want: []string{"node-ssh", "bootstrap"}},
		{entry: _const.CAPKKPlaybookDeleteNode, kubeconfig: "capi-kubeconfig", want: []string{"node-ssh"}},
		{entry: _const.CAPKKPlaybookClusterComponents, kubeconfig: "limited-kubeconfig", want: []string{"limited-kubeconfig"}},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			vols, mounts := scope.getVolumeMounts(f.ctx, executionMounts{
				playbook: tc.entry, ssh: ssh, bootstrap: "bootstrap", kubeconfig: tc.kubeconfig,
			})
			var mounted []string
			for _, v := range vols {
				if v.Secret != nil {
					mounted = append(mounted, v.Secret.SecretName)
					require.Contains(t, mounts, corev1.VolumeMount{
						Name: v.Name, ReadOnly: true, MountPath: map[string]string{
							"ssh": converter.CAPKKHostSecretMountDir(ssh.Name), "kubeconfig": path.Dir(_const.LoadCAPKKRuntimeConfig().KubeconfigPath),
							"cloud-config": _const.CAPKKCloudConfigPath,
						}[v.Name],
					})
				}
			}
			require.Equal(t, tc.want, mounted)
		})
	}
}

func TestKKMachineRevocationResumesAfterRestart(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(4)
	pb := f.playbook()
	f.complete(pb, kkcorev1.PlaybookPhaseSucceeded, matchingResult(pb), true)
	f.setInterceptors(interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if _, ok := obj.(*rbacv1.RoleBinding); ok {
			return apierrors.NewForbidden(rbacv1.SchemeGroupVersion.WithResource("rolebindings").GroupResource(), obj.GetName(), fmt.Errorf("temporarily unavailable"))
		}
		return c.Delete(ctx, obj, opts...)
	}})
	f.run(1)
	_, err := f.step()
	require.Error(t, err)
	f.get(f.inv)
	pending := testInventorySpec(f.inv).Bindings["node-a"].PendingRevocations
	require.Len(t, pending, 1)
	require.Equal(t, "RoleBinding", pending[0].Kind)
	f.setInterceptors(interceptor.Funcs{})
	f.run(4)
	f.get(f.inv)
	require.Empty(t, testInventorySpec(f.inv).Bindings["node-a"].PendingRevocations)
	require.True(t, apierrors.IsNotFound(f.c.Get(f.ctx, client.ObjectKey{Namespace: pb.Namespace, Name: pb.Name}, &rbacv1.RoleBinding{})))
	f.get(pb)
	require.False(t, controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer))
}

func TestKKMachineAuthorizedRetryIsOneShot(t *testing.T) {
	f := newKKMachineFixture(t)
	f.run(4)
	pb := f.playbook()
	pb.Status.Statistics.Total = 1
	require.NoError(t, f.c.Status().Update(f.ctx, pb))
	require.NoError(t, f.c.Delete(f.ctx, f.pod(pb)))
	f.run(4)
	f.get(f.km)
	op := f.km.Spec.Operation
	request := machineRecoveryGrant{Namespace: f.km.Namespace, MachineUID: f.km.UID, BindingID: op.BindingID,
		OperationID: op.OperationID, Attempt: op.Attempt, RequestID: "retry-1", Action: "retry", Actor: "operator"}
	data, err := json.Marshal(request)
	require.NoError(t, err)
	setAnnotation(f.km, recoveryRequestAnnotation, string(data))
	require.NoError(t, f.c.Update(f.ctx, f.km))
	f.run(1)
	f.get(f.km)
	require.EqualValues(t, 1, f.km.Spec.Operation.Attempt)
	f.r.recoveryGrants = []machineRecoveryGrant{request}
	f.run(4)
	retried := f.playbook()
	require.EqualValues(t, 2, testPlaybookMetadata(retried).Attempt)
	require.NotEqual(t, pb.UID, retried.UID)
	require.NotNil(t, testPlaybookMetadata(retried))
	f.complete(retried, kkcorev1.PlaybookPhaseFailed, "", false)
	retried.Status.FailureReason = "TransientFailure"
	require.NoError(t, f.c.Status().Update(f.ctx, retried))
	f.run(5)
	f.get(f.km)
	require.EqualValues(t, 2, f.km.Spec.Operation.Attempt)
	require.EqualValues(t, "RetryBudgetExhausted", f.km.Status.FailureReason)
}
