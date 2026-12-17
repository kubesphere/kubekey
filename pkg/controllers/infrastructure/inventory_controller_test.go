package infrastructure

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/utils/ptr"
	capi "sigs.k8s.io/cluster-api/api/v1beta1"
	kcp "sigs.k8s.io/cluster-api/controlplane/kubeadm/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

type inventoryFixture struct {
	cluster *capi.Cluster
	infra   *capkkinfrav1beta1.KKCluster
	inv     *kkcorev1.Inventory
	objects []client.Object
}

func inventoryMetadata(namespace, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID(namespace + "/" + name)}
}

func newInventoryFixture(ns string, names ...string) *inventoryFixture {
	cluster := &capi.Cluster{ObjectMeta: inventoryMetadata(ns, "demo")}
	infra := &capkkinfrav1beta1.KKCluster{ObjectMeta: inventoryMetadata(ns, "infra")}
	cluster.Spec.InfrastructureRef = &corev1.ObjectReference{
		APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(), Kind: "KKCluster",
		Name: infra.Name, Namespace: ns, UID: infra.UID,
	}
	infra.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(cluster, capi.GroupVersion.WithKind("Cluster"))}
	inv := &kkcorev1.Inventory{
		ObjectMeta: inventoryMetadata(ns, "physical-hosts"),
		Spec:       kkcorev1.InventorySpec{Hosts: make(kkcorev1.InventoryHost)},
	}
	inv.Generation = 1
	inv.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(infra, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKCluster"))}
	inv.Finalizers = []string{capkkinfrav1beta1.InventoryCAPKKFinalizer}
	inv.Annotations = map[string]string{kkcorev1.SourceAnnotation: kkcorev1.SourceCapkk}
	inv.Labels = map[string]string{capi.ClusterNameLabel: cluster.Name}
	setTestInventorySpec(inv, &capkkinfrav1beta1.InventoryCAPKKSpec{ClusterUID: cluster.UID})
	for _, name := range names {
		inv.Spec.Hosts[name] = runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"connector":{"host":"%s.example","type":"ssh"}}`, name))}
	}
	return &inventoryFixture{cluster: cluster, infra: infra, inv: inv, objects: []client.Object{cluster, infra, inv}}
}

func (f *inventoryFixture) machine(name string) inventoryMachine {
	m := &capi.Machine{ObjectMeta: inventoryMetadata(f.inv.Namespace, name), Spec: capi.MachineSpec{ClusterName: f.cluster.Name}}
	m.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	m.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(f.cluster, capi.GroupVersion.WithKind("Cluster"))}
	k := &capkkinfrav1beta1.KKMachine{ObjectMeta: inventoryMetadata(f.inv.Namespace, "infra-"+name)}
	k.Labels = map[string]string{capi.ClusterNameLabel: f.cluster.Name, capi.MachineDeploymentNameLabel: "workers"}
	k.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(m, capi.GroupVersion.WithKind("Machine"))}
	m.Spec.InfrastructureRef = corev1.ObjectReference{
		APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(), Kind: "KKMachine", Name: k.Name, Namespace: k.Namespace, UID: k.UID,
	}
	f.objects = append(f.objects, m, k)
	return inventoryMachine{m, k}
}

func (f *inventoryFixture) binding(req inventoryMachine, host string, state capkkinfrav1beta1.InventoryHostBindingState) capkkinfrav1beta1.InventoryHostBinding {
	scope := &clusterScope{Request: ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.cluster)}, Inventory: f.inv}
	b := makeInventoryBinding(scope, req, host, hostTarget{host + ".example", 22})
	b.State = state
	{
		state := testInventorySpec(f.inv)
		state.Bindings[host] = b
		setTestInventorySpec(f.inv, state)
	}
	return b
}

func inventoryClient(intercepts interceptor.Funcs, objects ...client.Object) client.Client {
	if intercepts.Create == nil {
		intercepts.Create = func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if obj.GetUID() == "" {
				obj.SetUID(uuid.NewUUID())
			}
			return c.Create(ctx, obj, opts...)
		}
	}
	return fake.NewClientBuilder().WithScheme(_const.Scheme).WithObjects(objects...).
		WithStatusSubresource(&kkcorev1.Inventory{}, &kkcorev1.Playbook{}).
		WithInterceptorFuncs(intercepts).Build()
}

func loadInventory(t *testing.T, c client.Client, f *inventoryFixture) *kkcorev1.Inventory {
	t.Helper()
	inv := &kkcorev1.Inventory{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.inv), inv))
	return inv
}

func runInventory(t *testing.T, r *InventoryReconciler, f *inventoryFixture) ctrl.Result {
	t.Helper()
	result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.inv)})
	require.NoError(t, err)
	return result
}

func seedHostChecks(t *testing.T, r *InventoryReconciler, f *inventoryFixture, names ...string) {
	t.Helper()
	inv := loadInventory(t, r.Client, f)
	scope, err := r.inventoryScope(t.Context(), inv)
	require.NoError(t, err)
	hosts, err := r.inventoryHostChecks(t.Context(), scope)
	require.NoError(t, err)
	for _, name := range names {
		h := hosts[name].status
		require.Empty(t, h.FailureReason)
		now := metav1.Now()
		h.Reachable, h.CheckedAt = true, &now
		scope.inventoryStatus.Hosts[name] = h
	}
	require.NoError(t, capkkinfrav1beta1.SetInventoryCAPKKStatus(inv, scope.inventoryStatus))
	require.NoError(t, r.Update(t.Context(), inv))
}

func inventoryExecutorConfig(t *testing.T) {
	t.Helper()
	t.Setenv("EXECUTOR_IMAGE", "registry.example/capkk:testing")
	t.Setenv("EXECUTOR_IMAGE_PULLPOLICY", "IfNotPresent")
	t.Setenv("EXECUTOR_VERBOSE", "2")
}

func inventoryPlaybooks(t *testing.T, c client.Client, namespace string) []kkcorev1.Playbook {
	t.Helper()
	var pbs kkcorev1.PlaybookList
	require.NoError(t, c.List(t.Context(), &pbs, client.InNamespace(namespace)))
	return pbs.Items
}

func finishHostCheck(t *testing.T, c client.Client, pb *kkcorev1.Playbook) {
	t.Helper()
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(pb), pb))
	require.NotNil(t, testPlaybookMetadata(pb))
	pb.Status.Phase = kkcorev1.PlaybookPhaseSucceeded
	pb.Status.Statistics.Success = 1
	require.NoError(t, c.Status().Update(t.Context(), pb))
}

func TestInventoryNamespaceAndUIDIsolation(t *testing.T) {
	a, b := newInventoryFixture("a", "node-a"), newInventoryFixture("b", "node-b")
	ma, mb := a.machine("machine"), b.machine("machine")
	now := metav1.Now()
	a.inv.DeletionTimestamp = &now
	a.binding(ma, "node-a", capkkinfrav1beta1.InventoryHostBindingReady)
	b.binding(mb, "node-b", capkkinfrav1beta1.InventoryHostBindingReady)
	c := inventoryClient(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			require.NotEmpty(t, (&client.ListOptions{}).ApplyOptions(opts).Namespace)
			return c.List(ctx, list, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			_, infra := obj.(*capkkinfrav1beta1.KKMachine)
			require.False(t, infra, "Inventory attempted to delete a KKMachine")
			return c.Delete(ctx, obj, opts...)
		},
	}, append(a.objects, b.objects...)...)
	r := &InventoryReconciler{Client: c}
	before := loadInventory(t, c, b)
	assert.Equal(t, []ctrl.Request{{NamespacedName: client.ObjectKeyFromObject(a.inv)}}, r.objectToInventoryMapFunc(t.Context(), ma.infra))
	stale := ma.infra.DeepCopy()
	stale.UID = "old-kkmachine-uid"
	assert.Empty(t, r.objectToInventoryMapFunc(t.Context(), stale))
	staleMachine := ma.machine.DeepCopy()
	staleMachine.UID = "old-machine-uid"
	assert.Empty(t, r.objectToInventoryMapFunc(t.Context(), staleMachine))

	runInventory(t, r, a)
	assert.Equal(t, "InventoryInUse", testInventoryStatus(loadInventory(t, c, a)).BlockedReason)
	assert.Equal(t, before, loadInventory(t, c, b))
	for _, req := range []inventoryMachine{ma, mb} {
		current := &capkkinfrav1beta1.KKMachine{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(req.infra), current))
		assert.True(t, current.DeletionTimestamp.IsZero())
		assert.Nil(t, current.Spec.ProviderID)
	}
}

func TestInventoryRejectsStaleOwnership(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*inventoryFixture, inventoryMachine)
	}{
		{"stale Machine owner", func(_ *inventoryFixture, m inventoryMachine) { m.infra.OwnerReferences[0].UID = "old" }},
		{"stale infrastructure reference", func(_ *inventoryFixture, m inventoryMachine) { m.machine.Spec.InfrastructureRef.UID = "old" }},
		{"cross-namespace infrastructure reference", func(_ *inventoryFixture, m inventoryMachine) { m.machine.Spec.InfrastructureRef.Namespace = "other" }},
		{"stale Cluster owner", func(_ *inventoryFixture, m inventoryMachine) { m.machine.OwnerReferences[0].UID = "old" }},
		{"missing infrastructure reference", func(_ *inventoryFixture, m inventoryMachine) {
			m.machine.Spec.InfrastructureRef = corev1.ObjectReference{}
		}},
		{"deleting Machine", func(_ *inventoryFixture, m inventoryMachine) {
			m.machine.DeletionTimestamp = ptr.To(metav1.Now())
			m.machine.Finalizers = []string{"test"}
		}},
		{"deleting KKMachine", func(_ *inventoryFixture, m inventoryMachine) {
			m.infra.DeletionTimestamp = ptr.To(metav1.Now())
			m.infra.Finalizers = []string{"test"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newInventoryFixture("a", "host")
			req := f.machine("machine")
			test.mutate(f, req)
			r := &InventoryReconciler{Client: inventoryClient(interceptor.Funcs{}, f.objects...)}
			seedHostChecks(t, r, f, "host")
			runInventory(t, r, f)
			assert.Empty(t, testInventorySpec(loadInventory(t, r.Client, f)).Bindings)
		})
	}
}

func TestInventoryAllocatesActualMachines(t *testing.T) {
	t.Run("first Machine in a three replica KCP", func(t *testing.T) {
		f := newInventoryFixture("a", "alpha")
		cp := &kcp.KubeadmControlPlane{
			ObjectMeta: inventoryMetadata("a", "control-plane"),
			Spec:       kcp.KubeadmControlPlaneSpec{Replicas: ptr.To[int32](3)},
		}
		cp.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(f.cluster, capi.GroupVersion.WithKind("Cluster"))}
		f.cluster.Spec.ControlPlaneRef = &corev1.ObjectReference{APIVersion: kcp.GroupVersion.String(), Kind: "KubeadmControlPlane", Name: cp.Name}
		req := f.machine("first")
		req.machine.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(cp, kcp.GroupVersion.WithKind("KubeadmControlPlane"))}
		req.machine.Labels = map[string]string{capi.MachineControlPlaneLabel: ""}
		req.infra.Spec.Roles = []string{"etcd", "worker"}
		f.objects = append(f.objects, cp)
		r := &InventoryReconciler{Client: inventoryClient(interceptor.Funcs{}, f.objects...)}
		seedHostChecks(t, r, f, "alpha")
		runInventory(t, r, f)
		inv := loadInventory(t, r.Client, f)
		binding := testInventorySpec(inv).Bindings["alpha"]
		assert.Equal(t, req.machine.UID, binding.MachineUID)
		assert.Equal(t, "kk://demo/alpha", binding.ProviderID)
		assert.Equal(t, capkkinfrav1beta1.InventoryHostBindingReserved, binding.State)
		assert.Equal(t, []string{"control-plane", "etcd", "worker"}, binding.Roles)
		assert.Equal(t, []string{"alpha"}, inv.Spec.Groups[getControlPlaneGroupName()].Hosts)
		assert.Equal(t, []string{"alpha"}, inv.Spec.Groups[getWorkerGroupName()].Hosts)
	})

	t.Run("two deployments and standalone", func(t *testing.T) {
		f := newInventoryFixture("a", "alpha", "beta", "gamma")
		var requests []inventoryMachine
		for _, name := range []string{"pool-a", "pool-b"} {
			md := &capi.MachineDeployment{ObjectMeta: inventoryMetadata("a", name)}
			md.Spec.ClusterName = f.cluster.Name
			md.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(f.cluster, capi.GroupVersion.WithKind("Cluster"))}
			ms := &capi.MachineSet{ObjectMeta: inventoryMetadata("a", "set-"+name)}
			ms.Spec.ClusterName = f.cluster.Name
			ms.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(md, capi.GroupVersion.WithKind("MachineDeployment"))}
			req := f.machine("machine-" + name)
			req.machine.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ms, capi.GroupVersion.WithKind("MachineSet"))}
			f.objects = append(f.objects, md, ms)
			requests = append(requests, req)
		}
		requests = append(requests, f.machine("standalone"))
		r := &InventoryReconciler{Client: inventoryClient(interceptor.Funcs{}, f.objects...)}
		seedHostChecks(t, r, f, "alpha", "beta", "gamma")
		runInventory(t, r, f)
		inv := loadInventory(t, r.Client, f)
		require.Len(t, testInventorySpec(inv).Bindings, 3)
		for i, name := range []string{"alpha", "beta", "gamma"} {
			assert.Equal(t, requests[i].machine.UID, testInventorySpec(inv).Bindings[name].MachineUID)
		}
		assert.Equal(t, []string{"alpha", "beta", "gamma"}, inv.Spec.Groups[getWorkerGroupName()].Hosts)
	})

	t.Run("surge and restart", func(t *testing.T) {
		f := newInventoryFixture("a", "alpha", "beta")
		old, newReq := f.machine("old"), f.machine("new")
		oldBinding := f.binding(old, "alpha", capkkinfrav1beta1.InventoryHostBindingReady)
		r := &InventoryReconciler{Client: inventoryClient(interceptor.Funcs{}, f.objects...)}
		seedHostChecks(t, r, f, "alpha", "beta")
		runInventory(t, r, f)
		before := loadInventory(t, r.Client, f)
		assert.Equal(t, oldBinding.BindingID, testInventorySpec(before).Bindings["alpha"].BindingID)
		assert.Equal(t, newReq.infra.UID, testInventorySpec(before).Bindings["beta"].KKMachineUID)
		runInventory(t, &InventoryReconciler{Client: r.Client}, f)
		assert.Equal(t, before.Spec, loadInventory(t, r.Client, f).Spec)
	})
}

func TestInventoryRecomputesAfterResourceVersionConflict(t *testing.T) {
	f := newInventoryFixture("a", "alpha", "beta")
	first, second := f.machine("first"), f.machine("second")
	var once sync.Once
	var attempts int
	c := inventoryClient(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			inv, ok := obj.(*kkcorev1.Inventory)
			if !ok || len(testInventorySpec(inv).Bindings) == 0 {
				return c.Update(ctx, obj, opts...)
			}
			attempts++
			once.Do(func() {
				// A concurrent allocator won alpha before this Update reached the API.
				current := &kkcorev1.Inventory{}
				require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(inv), current))
				scope := &clusterScope{Request: ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.cluster)}, Inventory: current}
				{
					state := testInventorySpec(current)
					state.Bindings = map[string]capkkinfrav1beta1.InventoryHostBinding{
						"alpha": makeInventoryBinding(scope, second, "alpha", hostTarget{"alpha.example", 22}),
					}
					setTestInventorySpec(current, state)
				}
				require.NoError(t, c.Update(ctx, current))
			})
			return c.Update(ctx, obj, opts...)
		},
	}, f.objects...)
	r := &InventoryReconciler{Client: c, APIReader: c}
	seedHostChecks(t, r, f, "alpha", "beta")
	runInventory(t, r, f)
	inv := loadInventory(t, c, f)
	assert.GreaterOrEqual(t, attempts, 2)
	assert.Equal(t, second.machine.UID, testInventorySpec(inv).Bindings["alpha"].MachineUID)
	assert.Equal(t, first.machine.UID, testInventorySpec(inv).Bindings["beta"].MachineUID)
	assert.Equal(t, []string{"alpha", "beta"}, inv.Spec.Groups[getWorkerGroupName()].Hosts)
}

func TestInventoryCapacityRecoversAfterHostCheck(t *testing.T) {
	inventoryExecutorConfig(t)
	f := newInventoryFixture("a")
	first, second := f.machine("first"), f.machine("second")
	c := inventoryClient(interceptor.Funcs{}, f.objects...)
	r := &InventoryReconciler{Client: c}
	runInventory(t, r, f)
	inv := loadInventory(t, c, f)
	assert.Equal(t, []string{"first", "second"}, testInventoryStatus(inv).CapacityShortage)
	assert.Equal(t, "InsufficientCapacity", testInventoryStatus(inv).BlockedReason)
	inv.Spec.Hosts = kkcorev1.InventoryHost{"alpha": {Raw: []byte(`{"connector":{"host":"alpha.example"}}`)}}
	require.NoError(t, c.Update(t.Context(), inv))
	seedHostChecks(t, r, f, "alpha")
	runInventory(t, r, f)
	inv = loadInventory(t, c, f)
	assert.Equal(t, first.machine.UID, testInventorySpec(inv).Bindings["alpha"].MachineUID)
	assert.Equal(t, []string{"second"}, testInventoryStatus(inv).CapacityShortage)

	inv.Spec.Hosts["beta"] = runtime.RawExtension{Raw: []byte(`{"connector":{"host":"beta.example"}}`)}
	require.NoError(t, c.Update(t.Context(), inv))
	runInventory(t, r, f)
	pbs := inventoryPlaybooks(t, c, "a")
	require.Len(t, pbs, 1)
	assert.Equal(t, "beta", testPlaybookMetadata(&pbs[0]).TargetHost)
	reconcileExecutor(t, c, &pbs[0])
	var pods corev1.PodList
	require.NoError(t, c.List(t.Context(), &pods, client.InNamespace("a")))
	require.Len(t, pods.Items, 1)
	assert.Equal(t, pbs[0].Name, pods.Items[0].Spec.ServiceAccountName)
	runInventory(t, r, f)
	require.NoError(t, c.List(t.Context(), &pods, client.InNamespace("a")))
	require.Len(t, pods.Items, 1, "published host check must not spawn another Pod")
	pod := &pods.Items[0]
	pod.Status.Phase = corev1.PodSucceeded
	require.NoError(t, c.Update(t.Context(), pod))
	finishHostCheck(t, c, &pbs[0])
	runInventory(t, r, f)
	inv = loadInventory(t, c, f)
	assert.Equal(t, second.machine.UID, testInventorySpec(inv).Bindings["beta"].MachineUID)
	assert.Empty(t, testInventoryStatus(inv).CapacityShortage)
	assert.Empty(t, testInventoryStatus(inv).BlockedReason)
}

func TestInventoryProtectsOccupiedTargetsAndTrimsIdleHosts(t *testing.T) {
	for _, state := range []capkkinfrav1beta1.InventoryHostBindingState{
		capkkinfrav1beta1.InventoryHostBindingReserved, capkkinfrav1beta1.InventoryHostBindingProvisioning, capkkinfrav1beta1.InventoryHostBindingReady,
		capkkinfrav1beta1.InventoryHostBindingCleaning, capkkinfrav1beta1.InventoryHostBindingReclaiming, capkkinfrav1beta1.InventoryHostBindingQuarantined,
	} {
		t.Run(string(state), func(t *testing.T) {
			f := newInventoryFixture("a", "alpha")
			req := f.machine("old")
			b := f.binding(req, "alpha", state)
			f.inv.Spec.Hosts["alpha"] = runtime.RawExtension{Raw: []byte(`{"connector":{"host":"alpha.example","port":2222}}`)}
			vars := runtime.RawExtension{Raw: []byte(`{"retained":true}`)}
			f.inv.Spec.Groups = map[string]kkcorev1.InventoryGroup{"custom": {Hosts: []string{"alpha", "idle-deleted"}, Vars: vars}}
			r := &InventoryReconciler{Client: inventoryClient(interceptor.Funcs{}, f.objects...)}
			runInventory(t, r, f)
			inv := loadInventory(t, r.Client, f)
			assert.Equal(t, b.BindingID, testInventorySpec(inv).Bindings["alpha"].BindingID)
			assert.EqualValues(t, 22, testInventorySpec(inv).Bindings["alpha"].EffectivePort)
			assert.Equal(t, "BoundHostChanged", testInventoryStatus(inv).Hosts["alpha"].FailureReason)
			assert.Equal(t, []string{"alpha"}, inv.Spec.Groups["custom"].Hosts)
			assert.JSONEq(t, string(vars.Raw), string(inv.Spec.Groups["custom"].Vars.Raw))
			assert.Empty(t, inventoryPlaybooks(t, r.Client, "a"))
			delete(inv.Spec.Hosts, "alpha")
			require.NoError(t, r.Update(t.Context(), inv))
			runInventory(t, r, f)
			inv = loadInventory(t, r.Client, f)
			assert.Contains(t, testInventorySpec(inv).Bindings, "alpha")
			assert.Equal(t, "BoundHostChanged", testInventoryStatus(inv).Hosts["alpha"].FailureReason)
		})
	}
}

func TestInventoryPauseObservesInflightCheck(t *testing.T) {
	inventoryExecutorConfig(t)
	f := newInventoryFixture("a", "alpha")
	f.machine("pending")
	c := inventoryClient(interceptor.Funcs{}, f.objects...)
	r := &InventoryReconciler{Client: c}
	runInventory(t, r, f)
	pbs := inventoryPlaybooks(t, c, "a")
	require.Len(t, pbs, 1)
	inv := loadInventory(t, c, f)
	inv.Spec.Hosts["beta"] = runtime.RawExtension{Raw: []byte(`{"connector":{"host":"beta.example"}}`)}
	require.NoError(t, c.Update(t.Context(), inv))
	cluster := &capi.Cluster{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.cluster), cluster))
	cluster.Spec.Paused = true
	require.NoError(t, c.Update(t.Context(), cluster))
	finishHostCheck(t, c, &pbs[0])
	runInventory(t, r, f)
	inv = loadInventory(t, c, f)
	assert.True(t, testInventoryStatus(inv).Hosts["alpha"].Reachable)
	assert.Empty(t, testInventorySpec(inv).Bindings)
	assert.Len(t, inventoryPlaybooks(t, c, "a"), 1)
}

type fakeWorkloadNodes struct {
	nodes           []corev1.Node
	getErr, listErr error
	gets            []string
	lists           int
}

func (r *fakeWorkloadNodes) ListNodes(context.Context) ([]corev1.Node, error) {
	r.lists++
	return r.nodes, r.listErr
}

func (r *fakeWorkloadNodes) GetNode(_ context.Context, name string) (*corev1.Node, error) {
	r.gets = append(r.gets, name)
	if r.getErr != nil {
		return nil, r.getErr
	}
	for _, node := range r.nodes {
		if node.Name == name {
			return node.DeepCopy(), nil
		}
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "nodes"}, name)
}

func verifiedCleanup(b capkkinfrav1beta1.InventoryHostBinding) *capkkinfrav1beta1.HostCleanupEvidence {
	return &capkkinfrav1beta1.HostCleanupEvidence{BindingID: b.BindingID, OperationID: "cleanup", Attempt: 1, VerifiedAt: metav1.Now()}
}

func TestInventoryReclaiming(t *testing.T) {
	for _, test := range []struct {
		name                                                       string
		nodeName, nodeUID, nodeProviderID                          string
		workloadErr, listErr, oldMachine, getMachineErr, noNodeRef bool
		want                                                       capkkinfrav1beta1.InventoryHostBindingState
	}{
		{name: "old Machine persists", oldMachine: true, want: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		{name: "management API error", getMachineErr: true, want: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		{name: "old Node remains", nodeName: "alpha", nodeUID: "old-node", want: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		{name: "missing NodeRef still checks host name", noNodeRef: true, nodeName: "alpha", nodeUID: "unknown", want: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		{name: "workload Get error", workloadErr: true, want: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		{name: "workload List error", listErr: true, want: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		{name: "same-name different UID", nodeName: "alpha", nodeUID: "replacement", want: capkkinfrav1beta1.InventoryHostBindingQuarantined},
		{name: "other Node owns providerID", noNodeRef: true, nodeName: "other", nodeUID: "replacement", nodeProviderID: "kk://demo/alpha", want: capkkinfrav1beta1.InventoryHostBindingQuarantined},
		{name: "old Node exited then successful check", want: capkkinfrav1beta1.InventoryHostBindingAvailable},
		{name: "missing NodeRef and clean exit", noNodeRef: true, want: capkkinfrav1beta1.InventoryHostBindingAvailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			inventoryExecutorConfig(t)
			f := newInventoryFixture("a", "alpha")
			req := f.machine("old")
			b := f.binding(req, "alpha", capkkinfrav1beta1.InventoryHostBindingReclaiming)
			b.CleanupEvidence = verifiedCleanup(b)
			if !test.noNodeRef {
				b.ObservedNodeName, b.ObservedNodeUID = "alpha", "old-node"
			}
			{
				state := testInventorySpec(f.inv)
				state.Bindings["alpha"] = b
				setTestInventorySpec(f.inv, state)
			}
			f.objects = f.objects[:3]
			if test.oldMachine {
				f.objects = append(f.objects, req.machine)
			}
			nodes := &fakeWorkloadNodes{}
			if test.nodeName != "" {
				nodes.nodes = []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: test.nodeName, UID: types.UID(test.nodeUID)},
					Spec: corev1.NodeSpec{ProviderID: test.nodeProviderID}}}
			}
			if test.workloadErr {
				nodes.getErr = apierrors.NewServiceUnavailable("offline")
			}
			if test.listErr {
				nodes.listErr = apierrors.NewServiceUnavailable("offline")
			}
			c := inventoryClient(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*capi.Machine); ok && test.getMachineErr {
						return apierrors.NewServiceUnavailable("management API error")
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}, f.objects...)
			r := &InventoryReconciler{Client: c, NodeReader: nodes}
			seedHostChecks(t, r, f, "alpha") // Cannot use the check that predates retirement.
			result := runInventory(t, r, f)
			inv := loadInventory(t, c, f)
			if test.want == capkkinfrav1beta1.InventoryHostBindingAvailable {
				assert.Contains(t, testInventorySpec(inv).Bindings, "alpha")
				pbs := inventoryPlaybooks(t, c, "a")
				require.Len(t, pbs, 1)
				assert.Equal(t, b.BindingID, testPlaybookMetadata(&pbs[0]).BindingID)
				finishHostCheck(t, c, &pbs[0])
				runInventory(t, r, f)
				inv = loadInventory(t, c, f)
				assert.NotContains(t, testInventorySpec(inv).Bindings, "alpha")
				assert.True(t, testInventoryStatus(inv).Hosts["alpha"].Reachable)
			} else {
				assert.Equal(t, test.want, testInventorySpec(inv).Bindings["alpha"].State)
				assert.Empty(t, inventoryPlaybooks(t, c, "a"))
				if test.want == capkkinfrav1beta1.InventoryHostBindingReclaiming {
					assert.Positive(t, result.RequeueAfter)
				} else {
					assert.Equal(t, "IdentityConflict", testInventorySpec(inv).Bindings["alpha"].Quarantine.Reason)
				}
			}
			if test.oldMachine || test.getMachineErr {
				assert.Empty(t, nodes.gets)
			} else {
				assert.Contains(t, nodes.gets, "alpha")
			}
			if test.noNodeRef && test.nodeName != "alpha" {
				assert.Positive(t, nodes.lists)
			}
		})
	}
}

func TestInventoryFullClusterTeardown(t *testing.T) {
	for _, test := range []struct {
		name                                                                            string
		verified, audit, revocations, infraExists, running, pause, listErr, wantRelease bool
	}{
		{name: "last control plane offline after verified cleanup", verified: true, wantRelease: true},
		{name: "cleanup failure with KKMachine present", infraExists: true},
		{name: "old objects missing but cleanup unconfirmed"},
		{name: "independent handover audit", audit: true, wantRelease: true},
		{name: "pending revocations", verified: true, revocations: true},
		{name: "running Cluster cannot fast-path", running: true, verified: true},
		{name: "paused Cluster cannot release finalizer", pause: true, verified: true},
		{name: "machine list failure blocks finalizer", verified: true, listErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newInventoryFixture("a", "alpha")
			req := f.machine("old")
			state := capkkinfrav1beta1.InventoryHostBindingReclaiming
			if test.infraExists || test.audit {
				state = capkkinfrav1beta1.InventoryHostBindingQuarantined
			}
			b := f.binding(req, "alpha", state)
			if test.verified {
				b.CleanupEvidence = verifiedCleanup(b)
			}
			if test.audit {
				b.HandoverAudit = &capkkinfrav1beta1.HostHandoverAudit{
					AuditRef: "audit://handover/101", Actor: "operator", Reason: "manual recovery", HandedOverAt: metav1.Now(),
				}
			}
			if test.revocations {
				b.PendingRevocations = []capkkinfrav1beta1.PendingRevocationRef{{Name: "old-token", UID: "token-uid"}}
			}
			{
				state := testInventorySpec(f.inv)
				state.Bindings["alpha"] = b
				setTestInventorySpec(f.inv, state)
			}
			now := metav1.Now()
			f.inv.DeletionTimestamp = &now
			if !test.running {
				f.cluster.DeletionTimestamp = &now
				f.cluster.Finalizers = []string{"cluster.x-k8s.io/cluster"}
			}
			f.cluster.Spec.Paused = test.pause
			f.objects = f.objects[:3]
			if test.infraExists {
				f.objects = append(f.objects, req.infra)
			}
			nodes := &fakeWorkloadNodes{getErr: apierrors.NewServiceUnavailable("last control plane shut down")}
			c := inventoryClient(interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if _, ok := list.(*capkkinfrav1beta1.KKMachineList); ok && test.listErr {
						return apierrors.NewServiceUnavailable("list failed")
					}
					return c.List(ctx, list, opts...)
				},
			}, f.objects...)
			r := &InventoryReconciler{Client: c, NodeReader: nodes}
			_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.inv)})
			if test.listErr {
				require.ErrorContains(t, err, "list failed")
			} else {
				require.NoError(t, err)
			}
			if test.wantRelease {
				assert.True(t, apierrors.IsNotFound(c.Get(t.Context(), client.ObjectKeyFromObject(f.inv), &kkcorev1.Inventory{})))
			} else {
				inv := loadInventory(t, c, f)
				assert.Contains(t, inv.Finalizers, capkkinfrav1beta1.InventoryCAPKKFinalizer)
				binding := testInventorySpec(inv).Bindings["alpha"]
				assert.NotEqual(t, capkkinfrav1beta1.InventoryHostBindingAvailable, binding.State)
				if !test.verified {
					assert.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, binding.State)
				}
			}
			assert.Zero(t, nodes.lists)
			assert.Empty(t, nodes.gets)
			assert.Empty(t, inventoryPlaybooks(t, c, "a"))
			if test.infraExists {
				assert.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(req.infra), &capkkinfrav1beta1.KKMachine{}))
			}
		})
	}
}

func TestInventoryLegacyProviderIDPrecheckAndBackfill(t *testing.T) {
	f := newInventoryFixture("a", "clean", "shared", "spare")
	clean, duplicate1, duplicate2, missing := f.machine("clean"), f.machine("duplicate-a"), f.machine("duplicate-b"), f.machine("missing")
	clean.infra.Spec.ProviderID = ptr.To("kk://demo/clean")
	clean.infra.Status.Ready = true
	duplicate1.infra.Spec.ProviderID = ptr.To("kk://demo/shared")
	duplicate2.infra.Spec.ProviderID = ptr.To("kk://demo/shared")
	missing.infra.Spec.ProviderID = ptr.To("kk://demo/unlisted")
	c := inventoryClient(interceptor.Funcs{}, f.objects...)
	r := &InventoryReconciler{Client: c}
	key := client.ObjectKeyFromObject(f.inv)
	before := loadInventory(t, c, f)
	claims, err := r.PrecheckAndBackfillBindings(t.Context(), key, false)
	require.NoError(t, err)
	require.Len(t, claims, 4)
	assert.Equal(t, []string{"", "DuplicateHostClaim", "DuplicateHostClaim", "MissingHostAddress"},
		[]string{claims[0].Reason, claims[1].Reason, claims[2].Reason, claims[3].Reason})
	assert.Equal(t, before, loadInventory(t, c, f))
	_, err = r.PrecheckAndBackfillBindings(t.Context(), key, true)
	require.NoError(t, err)
	current := loadInventory(t, c, f)
	require.Len(t, testInventorySpec(current).Bindings, 3)
	assert.Equal(t, capkkinfrav1beta1.InventoryHostBindingReady, testInventorySpec(current).Bindings["clean"].State)
	assert.Equal(t, clean.infra.UID, testInventorySpec(current).Bindings["clean"].KKMachineUID)
	assert.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(current).Bindings["shared"].State)
	assert.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(current).Bindings["unlisted"].State)
	assert.NotContains(t, testInventorySpec(current).Bindings, "spare")
	_, err = r.PrecheckAndBackfillBindings(t.Context(), key, true)
	require.NoError(t, err)
	assert.Equal(t, current, loadInventory(t, c, f))
}

func TestInventoryPauseBetweenAuthorizationAndPlaybookCreation(t *testing.T) {
	inventoryExecutorConfig(t)
	f := newInventoryFixture("a", "alpha")
	pauseOnce := true
	c := inventoryClient(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			obj.SetUID(uuid.NewUUID())
			if err := c.Create(ctx, obj, opts...); err != nil {
				return err
			}
			if _, ok := obj.(*rbacv1.RoleBinding); ok && pauseOnce {
				pauseOnce = false
				cluster := &capi.Cluster{}
				require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(f.cluster), cluster))
				cluster.Spec.Paused = true
				return c.Update(ctx, cluster)
			}
			return nil
		},
	}, f.objects...)
	r := &InventoryReconciler{Client: c}
	runInventory(t, r, f)
	require.Empty(t, inventoryPlaybooks(t, c, "a"))
	var accounts corev1.ServiceAccountList
	require.NoError(t, c.List(t.Context(), &accounts))
	require.Empty(t, accounts.Items)
	var pods corev1.PodList
	require.NoError(t, c.List(t.Context(), &pods))
	require.Empty(t, pods.Items)

	cluster := &capi.Cluster{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(f.cluster), cluster))
	cluster.Spec.Paused = false
	require.NoError(t, c.Update(t.Context(), cluster))
	runInventory(t, r, f)
	pbs := inventoryPlaybooks(t, c, "a")
	require.Len(t, pbs, 1)
	require.NoError(t, c.List(t.Context(), &pods))
	require.Empty(t, pods.Items)
	reconcileExecutor(t, c, &pbs[0])
	require.NoError(t, c.List(t.Context(), &pods))
	require.Len(t, pods.Items, 1)
}

func TestInventoryPersistsRetirementEvidenceBeforeInfrastructureExit(t *testing.T) {
	f := newInventoryFixture("a", "alpha")
	req := f.machine("old")
	binding := f.binding(req, "alpha", capkkinfrav1beta1.InventoryHostBindingCleaning)
	req.infra.DeletionTimestamp = ptr.To(metav1.Now())
	req.infra.Finalizers = []string{capkkinfrav1beta1.KKMachineFinalizer}
	req.infra.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{
		BindingID: binding.BindingID, Action: capkkinfrav1beta1.KKMachineOperationActionCleanup,
		OperationID: "cleanup-attempt", Attempt: 1, PlaybookUID: "cleanup-pb", LastVerifiedAt: ptr.To(metav1.Now()),
	}
	req.machine.Status.NodeRef = &corev1.ObjectReference{Name: "old-node", UID: "untrusted-node-ref-uid"}
	c := inventoryClient(interceptor.Funcs{}, f.objects...)
	r := &InventoryReconciler{Client: c, NodeReader: &fakeWorkloadNodes{}}
	seedHostChecks(t, r, f, "alpha")
	runInventory(t, r, f)
	inv := loadInventory(t, c, f)
	got := testInventorySpec(inv).Bindings["alpha"]
	assert.Equal(t, capkkinfrav1beta1.InventoryHostBindingReclaiming, got.State)
	assert.Equal(t, "old-node", got.ObservedNodeName)
	assert.Empty(t, got.ObservedNodeUID)
	require.NotNil(t, got.CleanupEvidence)
	assert.Equal(t, req.infra.Spec.Operation.OperationID, got.CleanupEvidence.OperationID)
	assert.Empty(t, inv.Spec.Groups[getWorkerGroupName()].Hosts)
	assert.Empty(t, inventoryPlaybooks(t, c, "a"))
}

func TestInventoryObservesNodeUIDFromWorkloadAPI(t *testing.T) {
	f := newInventoryFixture("a", "alpha")
	req := f.machine("ready")
	binding := f.binding(req, "alpha", capkkinfrav1beta1.InventoryHostBindingReady)
	req.machine.Status.NodeRef = &corev1.ObjectReference{Name: "alpha", UID: "old-ref"}
	node := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha", UID: "live-node", CreationTimestamp: metav1.Now()},
		Spec:       corev1.NodeSpec{ProviderID: binding.ProviderID},
	}
	c := inventoryClient(interceptor.Funcs{}, f.objects...)
	r := &InventoryReconciler{Client: c, NodeReader: &fakeWorkloadNodes{nodes: []corev1.Node{node}}}
	seedHostChecks(t, r, f, "alpha")
	runInventory(t, r, f)
	got := testInventorySpec(loadInventory(t, c, f)).Bindings["alpha"]
	assert.Equal(t, "alpha", got.ObservedNodeName)
	assert.Equal(t, node.UID, got.ObservedNodeUID)
}
