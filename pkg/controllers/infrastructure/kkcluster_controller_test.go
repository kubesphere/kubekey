package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

// Temporary fixture adapter for the Wave 1 tests in inventory_hosts_test.go.
// Remove it when Track B moves host-check invalidation checks to Inventory.
func (*KKClusterReconciler) reconcileNormal(_ context.Context, scope *clusterScope) error {
	hosts, err := converter.ConvertKKClusterToInventoryHost(scope.KKCluster)
	if err != nil || inventoryHostsEqual(scope.Inventory.Spec.Hosts, hosts) {
		return err
	}
	scope.Inventory.Spec.Hosts = hosts
	scope.Inventory.Annotations[kkcorev1.HostCheckPlaybookAnnotation] = ""
	scope.Inventory.Status.Phase = kkcorev1.InventoryPhasePending
	scope.Inventory.Status.Ready = false
	return nil
}

func clusterFixture(namespace string) (*clusterv1.Cluster, *capkkinfrav1beta1.KKCluster, *clusterv1.Machine, *capkkinfrav1beta1.KKMachine) {
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: namespace, UID: types.UID(namespace + "-cluster")}}
	kk := &capkkinfrav1beta1.KKCluster{ObjectMeta: metav1.ObjectMeta{Name: "infra-demo", Namespace: namespace, UID: types.UID(namespace + "-infra"),
		Generation: 7, Finalizers: []string{capkkinfrav1beta1.KKClusterFinalizer},
		Labels:          map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind("Cluster"))}}}
	cluster.Spec.InfrastructureRef = &corev1.ObjectReference{APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2", Kind: "KKCluster", Name: kk.Name, Namespace: namespace, UID: kk.UID}
	m := &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "machine", Namespace: namespace, UID: types.UID(namespace + "-machine"),
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cluster, clusterv1.GroupVersion.WithKind("Cluster"))}},
		Spec: clusterv1.MachineSpec{ClusterName: cluster.Name, Version: ptr.To("v1.36.0")}}
	km := &capkkinfrav1beta1.KKMachine{ObjectMeta: metav1.ObjectMeta{Name: "infra-machine", Namespace: namespace, UID: types.UID(namespace + "-infra-machine"),
		Labels:          map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(m, clusterv1.GroupVersion.WithKind("Machine"))}}}
	m.Spec.InfrastructureRef = corev1.ObjectReference{APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2", Kind: "KKMachine", Name: km.Name, UID: km.UID}
	return cluster, kk, m, km
}

func clusterTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, register := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, clusterv1.AddToScheme, capkkinfrav1beta1.AddToScheme, kkcorev1.AddToScheme} {
		require.NoError(t, register(scheme))
	}
	return scheme
}

func clusterTestClient(scheme *runtime.Scheme, objects ...ctrlclient.Object) *fake.ClientBuilder {
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(
		&clusterv1.Cluster{}, &clusterv1.Machine{}, &capkkinfrav1beta1.KKCluster{}, &capkkinfrav1beta1.KKMachine{},
		&kkcorev1.Inventory{}, &kkcorev1.Playbook{}, &corev1.Pod{}).
		WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
			if obj.GetUID() == "" {
				obj.SetUID(uuid.NewUUID())
			}
			if created := obj.GetCreationTimestamp(); created.IsZero() {
				obj.SetCreationTimestamp(metav1.Now())
			}
			return c.Create(ctx, obj, opts...)
		}})
}

func clusterInventory(cluster *clusterv1.Cluster, kk *capkkinfrav1beta1.KKCluster) *kkcorev1.Inventory {
	return &kkcorev1.Inventory{ObjectMeta: metav1.ObjectMeta{Name: cluster.Name, Namespace: cluster.Namespace, UID: types.UID(cluster.Namespace + "-inventory"),
		Labels:          map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
		Annotations:     map[string]string{kkcorev1.SourceAnnotation: kkcorev1.SourceCapkk, kkcorev1.HostCheckPlaybookAnnotation: "host-check"},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(kk, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKCluster"))}},
		Status: kkcorev1.InventoryStatus{Ready: true, Phase: kkcorev1.InventoryPhaseSucceeded}}
}

func reconcileClusterTest(t *testing.T, r *KKClusterReconciler, kk *capkkinfrav1beta1.KKCluster) {
	t.Helper()
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(kk)})
	require.NoError(t, err)
	require.NoError(t, r.Get(context.Background(), ctrlclient.ObjectKeyFromObject(kk), kk))
}

func TestKKClusterOwnershipAndInitialization(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)
	a, kk, am, akm := clusterFixture("a")
	b, bkk, bm, bkm := clusterFixture("b")
	bkm.Status.FailureReason = capkkinfrav1beta1.KKMachineFailedReason("failed")
	ai, bi := clusterInventory(a, kk), clusterInventory(b, bkk)
	foreign := bi.DeepCopy()
	foreign.Namespace, foreign.Name, foreign.UID = a.Namespace, "foreign", "foreign"
	foreign.OwnerReferences[0].Name = kk.Name // stale UID
	c := clusterTestClient(scheme, a, kk, am, akm, ai, b, bkk, bm, bkm, bi, foreign).Build()
	r := &KKClusterReconciler{Client: c, Scheme: scheme}
	want := []ctrl.Request{{NamespacedName: ctrlclient.ObjectKeyFromObject(kk)}}
	require.Equal(t, want, r.kkmachineMap(ctx, akm))
	stale := akm.DeepCopy()
	stale.OwnerReferences[0].UID = "previous-machine"
	require.Empty(t, r.kkmachineMap(ctx, stale))
	stale = akm.DeepCopy()
	stale.UID = "previous-infra-machine"
	require.Empty(t, r.kkmachineMap(ctx, stale))
	badCluster := a.DeepCopy()
	badCluster.Spec.InfrastructureRef.UID = "previous-infra"
	require.Empty(t, r.clusterMap(ctx, badCluster))
	badCluster = a.DeepCopy()
	badCluster.Spec.InfrastructureRef.Namespace = b.Namespace
	require.Empty(t, r.clusterMap(ctx, badCluster))

	reconcileClusterTest(t, r, kk)
	require.False(t, kk.Status.ControlPlaneInitialized)
	require.False(t, kk.Status.Ready)
	require.Equal(t, capkkinfrav1beta1.KKClusterWaitingForControlPlaneEndpointReason, conditions.GetReason(kk, clusterv1.ReadyCondition))
	require.Equal(t, kk.Generation, kk.Status.ObservedGeneration)

	a.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "api.demo.example", Port: 6443}
	require.NoError(t, c.Update(ctx, a))
	reconcileClusterTest(t, r, kk)
	require.True(t, kk.Status.ControlPlaneInitialized)
	require.True(t, kk.Status.Ready)
	require.True(t, conditions.IsFalse(kk, capkkinfrav1beta1.KKClusterKKMachineConditionReady))

	akm.Status.Ready = true
	am.Status.InfrastructureReady = true
	conditions.MarkTrue(am, clusterv1.ReadyCondition)
	require.NoError(t, c.Status().Update(ctx, akm))
	require.NoError(t, c.Status().Update(ctx, am))
	require.Equal(t, want, r.machineMap(ctx, am))
	reconcileClusterTest(t, r, kk)
	require.True(t, conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterKKMachineConditionReady))

	scope := &clusterScope{Request: ctrl.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(a)}, Cluster: a, KKCluster: kk}
	// Component intents are cleared here to test Inventory deletion in isolation.
	kk.Status.Components = nil
	require.NoError(t, r.reconcileDelete(ctx, scope))
	require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlclient.ObjectKeyFromObject(ai), &kkcorev1.Inventory{})))
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(bi), &kkcorev1.Inventory{}))
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(foreign), &kkcorev1.Inventory{}))
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(bkm), &capkkinfrav1beta1.KKMachine{}))
}

func TestKKClusterEndpointAndPause(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)
	cluster, kk, _, _ := clusterFixture("a")
	inv := clusterInventory(cluster, kk)
	kk.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "2001:db8::1", Port: 6443}
	cluster.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
	c := clusterTestClient(scheme, cluster, kk, inv).Build()
	r := &KKClusterReconciler{Scheme: scheme, Client: c}
	reconcileClusterTest(t, r, kk)
	require.True(t, conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterPausedCondition))
	require.False(t, kk.Status.ControlPlaneInitialized)
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(cluster), cluster))
	require.Empty(t, cluster.Spec.ControlPlaneEndpoint.Host)
	delete(cluster.Annotations, clusterv1.PausedAnnotation)
	require.NoError(t, c.Update(ctx, cluster))
	reconcileClusterTest(t, r, kk)
	require.True(t, kk.Status.ControlPlaneInitialized)
	require.False(t, conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterPausedCondition))
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(cluster), cluster))
	require.Equal(t, kk.Spec.ControlPlaneEndpoint, cluster.Spec.ControlPlaneEndpoint)
	kk.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "not/a/host", Port: 6443}
	require.True(t, apierrors.IsInvalid((&KKClusterWebhook{}).Default(ctx, kk)))
}

func TestKKClusterInventorySingleWriter(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)
	cluster, kk, _, _ := clusterFixture("a")
	kk.Spec.InventoryHosts = []capkkinfrav1beta1.InventoryHost{
		{Name: "busy", Connector: capkkinfrav1beta1.InventoryHostConnector{Host: "10.0.0.1"}},
		{Name: "idle", Connector: capkkinfrav1beta1.InventoryHostConnector{Host: "10.0.0.2"}},
	}
	c := clusterTestClient(scheme, cluster, kk).Build()
	r := &KKClusterReconciler{Client: c, Scheme: scheme}
	scope := &clusterScope{Request: ctrl.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(cluster)}, Cluster: cluster, KKCluster: kk, Inventory: &kkcorev1.Inventory{}}
	changed, err := r.reconcileInventoryHosts(ctx, scope)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, ownerref.HasControllerOwner(scope.Inventory, kk))
	require.Equal(t, kkcorev1.SourceCapkk, kkcorev1.SourceOf(scope.Inventory))
	inv := scope.Inventory
	setTestInventorySpec(inv, &capkkinfrav1beta1.InventoryCAPKKSpec{ClusterUID: cluster.UID, Bindings: map[string]capkkinfrav1beta1.InventoryHostBinding{
		"busy": {HostName: "busy", TargetAddress: "10.0.0.1", EffectivePort: 22, State: capkkinfrav1beta1.InventoryHostBindingReady},
		"idle": {HostName: "idle", TargetAddress: "10.0.0.2", EffectivePort: 22, State: capkkinfrav1beta1.InventoryHostBindingAvailable},
	}})
	inv.Spec.Groups = map[string]kkcorev1.InventoryGroup{"work": {Hosts: []string{"busy", "idle"}}}
	inv.Annotations[kkcorev1.HostCheckPlaybookAnnotation] = "check"
	require.NoError(t, c.Update(ctx, inv))
	inv.Status.Ready, inv.Status.Phase = true, kkcorev1.InventoryPhaseSucceeded
	require.NoError(t, c.Status().Update(ctx, inv))
	before := inv.DeepCopy()
	kk.Spec.InventoryHosts[0].Connector.Host = "10.0.0.4"
	changed, err = r.reconcileInventoryHosts(ctx, scope)
	require.ErrorContains(t, err, "in-use host")
	require.False(t, changed)
	require.Equal(t, capkkinfrav1beta1.KKClusterFailedInvalidHosts, kk.Status.FailureReason)
	require.Equal(t, before.Spec.Hosts, scope.Inventory.Spec.Hosts)
	kk.Spec.InventoryHosts[0].Connector.Host = "10.0.0.1"
	kk.Spec.InventoryHosts = kk.Spec.InventoryHosts[:1]
	changed, err = r.reconcileInventoryHosts(ctx, scope)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, scope.Inventory.Spec.Hosts, 1)
	require.Equal(t, before.Spec.Groups, scope.Inventory.Spec.Groups)
	require.Equal(t, testInventorySpec(before), testInventorySpec(scope.Inventory))
	require.Equal(t, before.Annotations, scope.Inventory.Annotations)
	require.Equal(t, before.Status, scope.Inventory.Status)
}

type testWorkloadFactory struct{ access *WorkloadClusterAccess }

func (f testWorkloadFactory) Connect(context.Context, *clusterv1.Cluster) (*WorkloadClusterAccess, error) {
	return f.access, nil
}

func componentAdmissionFixture() *admissionv1.ValidatingWebhookConfiguration {
	return &admissionv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "validate-capkk"},
		Webhooks: []admissionv1.ValidatingWebhook{{
			Name: "status.playbook.capkk.kubesphere.io",
			ClientConfig: admissionv1.WebhookClientConfig{CABundle: []byte("management CA"), Service: &admissionv1.ServiceReference{
				Namespace: "capkk-system", Name: "capkk-webhook-service", Path: ptr.To("/validate-kubekey-kubesphere-io-v1-playbook-status")}},
			AdmissionReviewVersions: []string{"v1"}, FailurePolicy: ptr.To(admissionv1.Fail),
			Rules: []admissionv1.RuleWithOperations{{Operations: []admissionv1.OperationType{admissionv1.Update}, Rule: admissionv1.Rule{
				APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, APIVersions: []string{"v1"}, Resources: []string{"playbooks/status"}}}},
		}}}
}

func TestKKClusterComponentsScopedAccessAndUpdates(t *testing.T) {
	ctx := context.Background()
	t.Setenv("EXECUTOR_IMAGE", "registry.example/kk/executor:release")
	t.Setenv("EXECUTOR_IMAGE_PULLPOLICY", "IfNotPresent")
	t.Setenv("EXECUTOR_VERBOSE", "5")
	t.Setenv("CAPKK_VOLUME_PROJECT", "")
	t.Setenv("CAPKK_VOLUME_BINARY", "")
	scheme := clusterTestScheme(t)
	cluster, kk, m, km := clusterFixture("a")
	cluster.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "demo.example", Port: 6443}
	cni := func(values string) *runtime.RawExtension {
		return &runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"type":"flannel","flannel_version":"v0.28.9","flannel":{"values":%s}}`, values))}
	}
	kk.Spec.Components = &capkkinfrav1beta1.KKClusterComponentsSpec{
		CNI: cni(`{"backend":"vxlan","foo":1}`), StorageClass: &runtime.RawExtension{Raw: []byte(`{"local":{"enabled":false}}`)},
	}
	kk.Annotations = map[string]string{capkkinfrav1beta1.KKClusterSSHPrivateKeyAnnotation: "node-ssh"}
	inv := clusterInventory(cluster, kk)
	c := clusterTestClient(scheme, cluster, kk, m, km, inv, componentAdmissionFixture()).Build()
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "control-plane", UID: "node"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}}}
	steady := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "flannel", Namespace: "kube-flannel", UID: "steady"}}
	work := clusterTestClient(scheme, node, steady).Build()
	kube := kubefake.NewSimpleClientset()
	requests := 0
	var failToken bool
	kube.PrependReactor("create", "serviceaccounts", func(action ktesting.Action) (bool, runtime.Object, error) {
		require.Equal(t, "token", action.GetSubresource())
		require.Equal(t, "kube-flannel", action.GetNamespace())
		request := action.(ktesting.CreateAction).GetObject().(*authv1.TokenRequest)
		require.Equal(t, int64(1800), ptr.Deref(request.Spec.ExpirationSeconds, 0))
		requests++
		if failToken {
			return true, nil, fmt.Errorf("token signer unavailable")
		}
		return true, &authv1.TokenRequest{Status: authv1.TokenRequestStatus{
			Token: "short-lived", ExpirationTimestamp: metav1.NewTime(time.Now().Add(29 * time.Minute)),
		}}, nil
	})
	r := &KKClusterReconciler{Client: c, Scheme: scheme, WorkloadFactory: testWorkloadFactory{&WorkloadClusterAccess{
		Client: work, Kubernetes: kube, Config: &rest.Config{Host: "https://demo.example:6443", BearerToken: "admin", TLSClientConfig: rest.TLSClientConfig{CAData: []byte("workload CA")}},
	}}}
	runUntil := func(check func() bool) {
		t.Helper()
		for range 15 {
			reconcileClusterTest(t, r, kk)
			var pbs kkcorev1.PlaybookList
			require.NoError(t, c.List(ctx, &pbs, ctrlclient.InNamespace(kk.Namespace)))
			for i := range pbs.Items {
				reconcileExecutor(t, c, &pbs.Items[i])
			}
			if check() {
				return
			}
		}
		t.Fatalf("component did not converge: %+v, conditions: %+v", kk.Status.Components, kk.Status.Conditions)
	}
	pods := &corev1.PodList{}
	pb := &kkcorev1.Playbook{}
	waitForPod := func(name string) {
		runUntil(func() bool {
			var playbooks kkcorev1.PlaybookList
			require.NoError(t, c.List(ctx, &playbooks, ctrlclient.InNamespace(kk.Namespace)))
			for i := range playbooks.Items {
				current := &playbooks.Items[i]
				if current.Name != name && controllerutil.ContainsFinalizer(current, kkcorev1.PlaybookCompletedFinalizer) {
					reconcileExecutor(t, c, current)
					require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(current), pb))
					require.NoError(t, c.List(ctx, pods, ctrlclient.InNamespace(kk.Namespace)))
					return true
				}
			}
			return false
		})
	}
	markSucceeded := func() {
		t.Helper()
		meta := testPlaybookMetadata(pb)
		version := strings.Split(meta.OperationID, "/")[1]
		raw, err := json.Marshal(map[string]any{
			"operationID": meta.OperationID, "component": meta.Action, "version": version, "digest": meta.InputDigest, "verified": true,
		})
		require.NoError(t, err)
		pb.Status.Phase = kkcorev1.PlaybookPhaseSucceeded
		pb.Status.Statistics.Success = 1
		pb.Status.Result.Raw = raw
		require.NoError(t, c.Status().Update(ctx, pb))
	}
	waitForPod("")
	first, firstDigest := pb.Name, kk.Status.Components[componentCNI].InputDigest
	require.Equal(t, 1, requests)
	require.Len(t, kk.Status.Components[componentCNI].PendingRevocations, 9)
	require.Nil(t, pb.Spec.InventoryRef)
	require.Equal(t, _const.CAPKKPlaybookClusterComponents, pb.Spec.Playbook)
	require.True(t, controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer))
	require.Len(t, pb.Spec.Volumes, 1)
	require.True(t, pb.Spec.VolumeMounts[0].ReadOnly)
	require.Equal(t, first, pb.Spec.Volumes[0].Secret.SecretName)
	require.False(t, conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterKKMachineConditionReady))
	tmp := &corev1.Secret{}
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(pb), tmp))
	require.True(t, ptr.Deref(tmp.Immutable, false))
	require.True(t, ownerref.HasControllerOwner(tmp, kk))
	scoped, err := clientcmd.Load(tmp.Data[componentKubeconfigKey])
	require.NoError(t, err)
	require.Equal(t, "short-lived", scoped.AuthInfos["component"].Token)
	require.Empty(t, scoped.AuthInfos["component"].ClientCertificateData)
	require.Equal(t, []byte("workload CA"), scoped.Clusters["workload"].CertificateAuthorityData)
	require.Equal(t, "https://demo.example:6443", scoped.Clusters["workload"].Server)
	mgmtRole := &rbacv1.Role{}
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(pb), mgmtRole))
	require.Len(t, mgmtRole.Rules, 2)
	require.Equal(t, []string{"playbooks"}, mgmtRole.Rules[0].Resources)
	require.Equal(t, []string{first}, mgmtRole.Rules[0].ResourceNames)

	// Record the latest desired values during the first in-flight operation.
	kk.Spec.Components.CNI = cni(`{"backend":"vxlan","foo":2}`)
	require.NoError(t, c.Update(ctx, kk))
	reconcileClusterTest(t, r, kk)
	require.NotEqual(t, firstDigest, kk.Status.Components[componentCNI].DesiredDigest)
	require.Equal(t, first, pb.Name)
	require.Equal(t, 1, requests)

	cluster.Spec.Paused = true
	require.NoError(t, c.Update(ctx, cluster))
	markSucceeded()
	reconcileClusterTest(t, r, kk)
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(pb), tmp), "live Pod still has the credential")
	pod := &pods.Items[0]
	pod.Status.Phase = corev1.PodSucceeded
	require.NoError(t, c.Status().Update(ctx, pod))
	runUntil(func() bool { return kk.Status.Components[componentCNI].PlaybookName == "" })
	require.Equal(t, firstDigest, kk.Status.Components[componentCNI].AppliedDigest)
	require.Equal(t, 1, requests)
	require.True(t, conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterPausedCondition))
	require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlclient.ObjectKeyFromObject(pb), tmp)))
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(pb), pb), "history survives credential revocation")
	require.False(t, controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer))
	require.True(t, apierrors.IsNotFound(work.Get(ctx, ctrlclient.ObjectKey{Name: first, Namespace: "kube-flannel"}, &corev1.ServiceAccount{})))
	require.True(t, apierrors.IsNotFound(work.Get(ctx, ctrlclient.ObjectKey{Name: first}, &rbacv1.ClusterRoleBinding{})))
	require.NoError(t, work.Get(ctx, ctrlclient.ObjectKeyFromObject(steady), steady))

	cluster.Spec.Paused = false
	require.NoError(t, c.Update(ctx, cluster))
	waitForPod(first)
	require.Equal(t, 2, requests)
	require.NotEqual(t, first, pb.Name)
	markSucceeded()
	pod = &pods.Items[0]
	pod.Status.Phase = corev1.PodSucceeded
	require.NoError(t, c.Status().Update(ctx, pod))
	runUntil(func() bool { return kk.Status.Components[componentCNI].PlaybookName == "" })
	digest := kk.Status.Components[componentCNI].AppliedDigest
	kk.Spec.Components.CNI = cni(`{"foo":2,"backend":"vxlan"}`)
	require.NoError(t, c.Update(ctx, kk))
	for range 4 {
		reconcileClusterTest(t, r, kk)
	}
	require.Equal(t, digest, kk.Status.Components[componentCNI].DesiredDigest)
	require.Equal(t, 2, requests)
	require.NoError(t, c.List(ctx, pods))
	require.Empty(t, pods.Items)

	failToken = true
	kk.Spec.Components.CNI = cni(`{"foo":3,"backend":"vxlan"}`)
	require.NoError(t, c.Update(ctx, kk))
	runUntil(func() bool { return kk.Status.Components[componentCNI].FailureReason == "PrepareComponentAccessFailed" })
	op := kk.Status.Components[componentCNI]
	require.Contains(t, op.FailureMessage, "TokenRequest")
	require.NotNil(t, op.NextRetryAt)
	runUntil(func() bool { return kk.Status.Components[componentCNI].PlaybookName == "" })
	require.NoError(t, c.List(ctx, pods))
	require.Empty(t, pods.Items, "TokenRequest failure must not create an executor")
	require.Equal(t, 3, requests)
}

func TestKKClusterNodeRolesAndTaints(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)
	_, kk, _, _ := clusterFixture("a")
	kk.Spec.Components = &capkkinfrav1beta1.KKClusterComponentsSpec{
		NodeLabelPolicy: &capkkinfrav1beta1.KKClusterNodeLabelPolicy{RemoveControlPlaneTaintForWorkers: true},
	}
	cpTaint := corev1.Taint{Key: nodeRolePrefix + "control-plane", Effect: corev1.TaintEffectNoSchedule}
	master := corev1.Taint{Key: nodeRolePrefix + "master", Effect: corev1.TaintEffectNoSchedule}
	custom := corev1.Taint{Key: "example.com/custom", Value: "keep", Effect: corev1.TaintEffectNoSchedule}
	noExecute := corev1.Taint{Key: nodeRolePrefix + "control-plane", Effect: corev1.TaintEffectNoExecute}
	for _, tc := range []struct {
		name       string
		roles      []string
		bindingUID types.UID
		providerID string
		taints     []corev1.Taint
		conflict   bool
	}{
		{"worker", []string{"worker"}, "node", "capkk://node", []corev1.Taint{cpTaint, master, custom, noExecute}, false},
		{"control-plane", []string{"control-plane"}, "node", "capkk://node", []corev1.Taint{cpTaint, master, custom, noExecute}, false},
		{"dual-role", []string{"control-plane", "worker"}, "node", "capkk://node", []corev1.Taint{custom, noExecute}, false},
		{"stale UID", []string{"worker"}, "old", "capkk://node", nil, true},
		{"different providerID", []string{"worker"}, "node", "capkk://another", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "registered", UID: "node", Labels: map[string]string{"user-label": "keep"}},
				Spec: corev1.NodeSpec{ProviderID: "capkk://node", Taints: []corev1.Taint{cpTaint, master, custom, noExecute}}}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node).Build()
			binding := capkkinfrav1beta1.InventoryHostBinding{State: capkkinfrav1beta1.InventoryHostBindingReady, HostName: "source", ObservedNodeName: node.Name,
				ObservedNodeUID: tc.bindingUID, ProviderID: tc.providerID, Roles: tc.roles}
			scope := &clusterScope{KKCluster: kk}
			err := ReconcileNodeRolesAndTaints(ctx, c, scope, map[string]capkkinfrav1beta1.InventoryHostBinding{"source": binding})
			got := &corev1.Node{}
			require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(node), got))
			if tc.conflict {
				require.True(t, apierrors.IsConflict(err), "%v", err)
				require.Equal(t, node.Labels, got.Labels)
				require.Equal(t, node.Spec.Taints, got.Spec.Taints)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "keep", got.Labels["user-label"])
			for _, role := range tc.roles {
				require.Contains(t, got.Labels, nodeRolePrefix+role)
			}
			require.Equal(t, tc.taints, got.Spec.Taints)
			rv := got.ResourceVersion
			require.NoError(t, ReconcileNodeRolesAndTaints(ctx, c, scope, map[string]capkkinfrav1beta1.InventoryHostBinding{"source": binding}))
			require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(node), got))
			require.Equal(t, rv, got.ResourceVersion)
		})
	}
}

func TestKKClusterInventoryListFailureDoesNotCreate(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)
	cluster, kk, _, _ := clusterFixture("a")
	var creates int
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster, kk).
		WithStatusSubresource(kk).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
				if _, ok := list.(*kkcorev1.InventoryList); ok {
					options := (&ctrlclient.ListOptions{}).ApplyOptions(opts)
					require.Equal(t, cluster.Namespace, options.Namespace)
					return fmt.Errorf("temporary list failure")
				}
				return c.List(ctx, list, opts...)
			},
			Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
				creates++
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	r := &KKClusterReconciler{Client: c, Scheme: scheme}
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(kk)})
	require.ErrorContains(t, err, "temporary list failure")
	require.Zero(t, creates)
}

func TestKKClusterNodePatchConflictsOnConcurrentReplacement(t *testing.T) {
	ctx := context.Background()
	scheme := clusterTestScheme(t)
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node", UID: "original"},
		Spec: corev1.NodeSpec{ProviderID: "capkk://node"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
				replacement := &corev1.Node{}
				require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(obj), replacement))
				replacement.UID = "replacement"
				require.NoError(t, c.Update(ctx, replacement))
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	err := patchNodeRoles(ctx, c, capkkinfrav1beta1.InventoryHostBinding{
		HostName: node.Name, ProviderID: node.Spec.ProviderID, ObservedNodeUID: node.UID, Roles: []string{"worker"},
	}, false)
	require.True(t, apierrors.IsConflict(err), "%v", err)
	require.NoError(t, c.Get(ctx, ctrlclient.ObjectKeyFromObject(node), node))
	require.Equal(t, types.UID("replacement"), node.UID)
	require.NotContains(t, node.Labels, nodeRolePrefix+"worker")
}

func TestKKClusterVersionScopedComponentPolicies(t *testing.T) {
	calico := componentConfig{version: "v3.32.2", values: map[string]any{componentCNI: map[string]any{"type": "calico"}}}
	policy, err := componentPolicy(componentCNI, calico)
	require.NoError(t, err)
	require.Equal(t, "tigera-operator", policy.namespace)
	require.Contains(t, policy.cluster, rbacv1.PolicyRule{APIGroups: []string{"apiextensions.k8s.io"},
		Resources: []string{"customresourcedefinitions"}, Verbs: []string{"get", "list", "watch", "create", "patch", "update"}})
	for _, rule := range append(policy.cluster, policy.namespaced...) {
		require.NotContains(t, rule.Resources, "secrets")
		require.NotContains(t, rule.Verbs, "escalate")
		require.NotContains(t, rule.Verbs, "bind")
	}
	calico.version = "v9.0.0"
	_, err = componentPolicy(componentCNI, calico)
	require.ErrorContains(t, err, "no scoped Calico access profile")

	local := componentConfig{version: "4.4.0", values: map[string]any{componentStorage: map[string]any{"local": map[string]any{"enabled": true}}}}
	policy, err = componentPolicy(componentStorage, local)
	require.NoError(t, err)
	require.Equal(t, "kube-system", policy.namespace)
}
