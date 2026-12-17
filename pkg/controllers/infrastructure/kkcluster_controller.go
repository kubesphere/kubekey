package infrastructure

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/secret"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

type KKClusterReconciler struct {
	*runtime.Scheme
	ctrlclient.Client
	events.EventRecorder
	APIReader       ctrlclient.Reader
	WorkloadFactory WorkloadClusterClientFactory
	migrations      []migrationGrant
}

var _ options.Controller = &KKClusterReconciler{}

func (r *KKClusterReconciler) Name() string { return "kkcluster-reconciler" }

func (r *KKClusterReconciler) SetupWithManager(mgr manager.Manager, o options.ControllerManagerServerOptions) error {
	r.Scheme = mgr.GetScheme()
	r.Client = mgr.GetClient()
	r.APIReader = mgr.GetAPIReader()
	r.EventRecorder = mgr.GetEventRecorder(r.Name())
	var err error
	r.migrations, err = migrationGrants()
	if err != nil {
		return err
	}
	if err := errors.Join(admissionv1.AddToScheme(r.Scheme), storagev1.AddToScheme(r.Scheme)); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(ctrlcontroller.Options{MaxConcurrentReconciles: o.MaxConcurrentReconciles}).
		For(&capkkinfrav1beta1.KKCluster{}).
		Watches(&kkcorev1.Inventory{}, handler.EnqueueRequestsFromMapFunc(r.ownerToKKClusterMapFunc)).
		Watches(&kkcorev1.Playbook{}, handler.EnqueueRequestsFromMapFunc(r.ownerToKKClusterMapFunc)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.componentPodMap)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.workloadSecretMap)).
		Watches(&clusterv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.clusterMap)).
		Watches(&clusterv1.Machine{}, handler.EnqueueRequestsFromMapFunc(r.machineMap)).
		Watches(&capkkinfrav1beta1.KKMachine{}, handler.EnqueueRequestsFromMapFunc(r.kkmachineMap)).
		Complete(r)
}

func (r *KKClusterReconciler) reader() ctrlclient.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func objectRefMatches(ref *corev1.ObjectReference, obj ctrlclient.Object, gvk schema.GroupVersionKind) bool {
	return ref != nil && ref.Name != "" && ref.Name == obj.GetName() && obj.GetUID() != "" &&
		(ref.Namespace == "" || ref.Namespace == obj.GetNamespace()) &&
		(ref.UID == "" || ref.UID == obj.GetUID()) && refKind(ref, gvk.Group, gvk.Kind)
}

func refKind(ref *corev1.ObjectReference, group, kind string) bool {
	return ref != nil && ref.Kind == kind && inAPIGroup(ref.APIVersion, group)
}

func hasOwner(obj, owner ctrlclient.Object) bool {
	return obj.GetNamespace() == owner.GetNamespace() && slices.ContainsFunc(obj.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
		return ownerref.MatchesOwnerRef(ref, owner)
	})
}

func clusterOwnsKKCluster(cluster *clusterv1.Cluster, kk *capkkinfrav1beta1.KKCluster) bool {
	return hasOwner(kk, cluster) && objectRefMatches(cluster.Spec.InfrastructureRef, kk, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKCluster")) &&
		(kk.Labels[clusterv1.ClusterNameLabel] == "" || kk.Labels[clusterv1.ClusterNameLabel] == cluster.Name)
}

func machineInCluster(machine *clusterv1.Machine, cluster *clusterv1.Cluster) bool {
	if machine.Namespace != cluster.Namespace || machine.Spec.ClusterName != cluster.Name ||
		!cluster.CreationTimestamp.IsZero() && !machine.CreationTimestamp.IsZero() && machine.CreationTimestamp.Before(&cluster.CreationTimestamp) {
		return false
	}
	if label := machine.Labels[clusterv1.ClusterNameLabel]; label != "" && label != cluster.Name {
		return false
	}
	// CAPI adds a direct Cluster owner to standalone machines. Machines from
	// a MachineSet or KubeadmControlPlane use spec.clusterName instead.
	for _, ref := range machine.OwnerReferences {
		if ref.Kind == "Cluster" && inAPIGroup(ref.APIVersion, clusterv1.GroupVersion.Group) && !ownerref.MatchesOwnerRef(ref, cluster) {
			return false
		}
	}
	return true
}

func machineOwnsKKMachine(machine *clusterv1.Machine, kk *capkkinfrav1beta1.KKMachine) bool {
	return hasOwner(kk, machine) && objectRefMatches(&machine.Spec.InfrastructureRef, kk, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKMachine")) &&
		(kk.Labels[clusterv1.ClusterNameLabel] == "" || kk.Labels[clusterv1.ClusterNameLabel] == machine.Spec.ClusterName)
}

func (r *KKClusterReconciler) ownerToKKClusterMapFunc(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	kk := &capkkinfrav1beta1.KKCluster{}
	if err := ownerref.GetOwnerFromObject(ctx, r.Client, obj, kk); err == nil && ownerref.HasControllerOwner(obj, kk) {
		return []ctrl.Request{{NamespacedName: ctrlclient.ObjectKeyFromObject(kk)}}
	}
	return nil
}

func (r *KKClusterReconciler) clusterMap(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	cluster := obj.(*clusterv1.Cluster)
	ref := cluster.Spec.InfrastructureRef
	if !refKind(ref, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKCluster") || ref.Name == "" || ref.Namespace != "" && ref.Namespace != cluster.Namespace {
		return nil
	}
	kk := &capkkinfrav1beta1.KKCluster{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: cluster.Namespace, Name: ref.Name}, kk); err == nil && clusterOwnsKKCluster(cluster, kk) {
		return []ctrl.Request{{NamespacedName: ctrlclient.ObjectKeyFromObject(kk)}}
	}
	return nil
}

func (r *KKClusterReconciler) kkmachineMap(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	machine := &clusterv1.Machine{}
	if err := ownerref.GetOwnerFromObject(ctx, r.Client, obj, machine); err != nil || !machineOwnsKKMachine(machine, obj.(*capkkinfrav1beta1.KKMachine)) {
		return nil
	}
	return r.machineMap(ctx, machine)
}

func (r *KKClusterReconciler) machineMap(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	machine := obj.(*clusterv1.Machine)
	cluster := &clusterv1.Cluster{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: machine.Namespace, Name: machine.Spec.ClusterName}, cluster); err != nil || !machineInCluster(machine, cluster) {
		return nil
	}
	return r.clusterMap(ctx, cluster)
}

func (r *KKClusterReconciler) componentPodMap(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	if obj.GetLabels()[executorpod.ExecutorPlaybookUIDLabel] == "" {
		return nil
	}
	pb := &kkcorev1.Playbook{}
	if err := ownerref.GetOwnerFromObject(ctx, r.Client, obj, pb); err != nil || !ownerref.HasControllerOwner(obj, pb) {
		return nil
	}
	return r.ownerToKKClusterMapFunc(ctx, pb)
}

func (r *KKClusterReconciler) workloadSecretMap(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	name, ok := strings.CutSuffix(obj.GetName(), "-"+string(secret.Kubeconfig))
	if !ok {
		return nil
	}
	cluster := &clusterv1.Cluster{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: obj.GetNamespace(), Name: name}, cluster); err != nil {
		return nil
	}
	return r.clusterMap(ctx, cluster)
}

// +kubebuilder:rbac:groups=kubekey.kubesphere.io,resources=inventories,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=kubekey.kubesphere.io,resources=playbooks,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=kubekey.kubesphere.io,resources=playbooks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=kkclusters;kkclusters/status;kkclusters/finalizers,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=kkmachines;kkmachinetemplates,verbs=get;list;watch
// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kubeadmcontrolplanes,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines;machinedeployments,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=secrets;serviceaccounts,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations,verbs=get;list;watch

func (r *KKClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, retErr error) {
	kk := &capkkinfrav1beta1.KKCluster{}
	if err := r.reader().Get(ctx, req.NamespacedName, kk); err != nil {
		return ctrl.Result{}, ctrlclient.IgnoreNotFound(err)
	}
	cluster, err := r.parentCluster(ctx, kk)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		patch, err := ownerref.NewPatchHelper(r.Client, kk)
		if err != nil {
			return ctrl.Result{}, err
		}
		kk.Status.ObservedGeneration, kk.Status.Ready = kk.Generation, false
		reportMoveBlock(kk, "Cluster ownership could not be verified")
		conditions.MarkUnknown(kk, capkkinfrav1beta1.KKClusterReadyCondition, "WaitingForCluster", "Waiting for a Cluster with a matching infrastructure reference")
		return ctrl.Result{}, patch.Patch(ctx, kk)
	}
	scope := &clusterScope{client: r.Client, Request: ctrl.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(cluster)}, Cluster: cluster, KKCluster: kk, Inventory: &kkcorev1.Inventory{}}
	if err := scope.newPatchHelper(kk); err != nil {
		return ctrl.Result{}, err
	}
	kk.Status.ObservedGeneration = kk.Generation
	paused := clusterPaused(cluster, kk)
	if paused {
		conditions.Set(kk, &clusterv1.Condition{Type: capkkinfrav1beta1.KKClusterPausedCondition, Status: corev1.ConditionTrue, Reason: capkkinfrav1beta1.KKClusterPausedReason})
	} else {
		conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterPausedCondition, "NotPaused", clusterv1.ConditionSeverityInfo, "")
	}
	defer func() {
		retErr = errors.Join(retErr, scope.Patch(ctx, kk))
	}()

	if !kk.DeletionTimestamp.IsZero() {
		reportMoveBlock(kk, "KKCluster/"+kk.Name+" is being deleted")
		result.RequeueAfter, err = r.reconcileClusterComponents(ctx, scope, nil, paused)
		if err != nil || paused {
			return result, err
		}
		return result, r.reconcileDelete(ctx, scope)
	}
	if !controllerutil.ContainsFinalizer(kk, capkkinfrav1beta1.KKClusterFinalizer) && !paused {
		reportMoveBlock(kk, "Waiting for KKCluster initialization")
		controllerutil.AddFinalizer(kk, capkkinfrav1beta1.KKClusterFinalizer)
		return ctrl.Result{}, nil
	}

	inventories, err := r.clusterInventories(ctx, scope)
	if err != nil {
		reportMoveBlock(kk, err.Error())
		// Inventory lookup failure blocks new mutations independently of
		// observation and revocation for already dispatched components.
		conditions.MarkUnknown(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition, "InventoryReadFailed", "%s", err)
		result.RequeueAfter, retErr = r.reconcileClusterComponents(ctx, scope, nil, true)
		r.summarizeClusterHealth(kk, paused)
		return result, errors.Join(err, retErr)
	}
	if len(inventories) > 1 {
		reportMoveBlock(kk, "Multiple Inventories have the same KKCluster owner")
		return ctrl.Result{}, errors.New("multiple CAPKK inventories belong to this KKCluster")
	}
	if len(inventories) == 1 {
		scope.Inventory = &inventories[0]
	}
	if migrationPending(scope.Inventory) || r.waitingForMigration(scope) {
		reportMoveBlock(kk, "Inventory migration handover is pending")
		conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterReadyCondition, capkkinfrav1beta1.KKClusterMigrationBlockedReason,
			clusterv1.ConditionSeverityWarning, "Waiting for verified migration ownership, bindings and credentials")
		kk.Status.Ready = false
		return ctrl.Result{RequeueAfter: inventoryPollInterval}, nil
	}
	defer func() {
		retErr = errors.Join(retErr, r.syncClusterMove(ctx, scope))
	}()
	endpoint := cluster.Spec.ControlPlaneEndpoint
	if !validClusterEndpoint(endpoint) && !paused && cluster.DeletionTimestamp.IsZero() && validClusterEndpoint(kk.Spec.ControlPlaneEndpoint) {
		before := cluster.DeepCopy()
		cluster.Spec.ControlPlaneEndpoint = kk.Spec.ControlPlaneEndpoint
		if err := r.Patch(ctx, cluster, ctrlclient.MergeFromWithOptions(before, ctrlclient.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, errors.Wrap(err, "sync control plane endpoint")
		}
		endpoint = cluster.Spec.ControlPlaneEndpoint
	}

	var hostsChanged bool
	var syncErr error
	inventoryDeleting := !scope.Inventory.DeletionTimestamp.IsZero()
	if !paused && !inventoryDeleting && cluster.DeletionTimestamp.IsZero() {
		hostsChanged, syncErr = r.reconcileInventoryHosts(ctx, scope)
	}
	machines, machineErr := r.clusterMachines(ctx, scope)
	r.reconcileClusterHealth(scope, endpoint, hostsChanged || inventoryDeleting, syncErr, machines, machineErr)
	stopping := paused || inventoryDeleting || !cluster.DeletionTimestamp.IsZero()
	if legacyClusterComponentsUnmanaged(kk, machines) {
		conditions.MarkTrue(kk, capkkinfrav1beta1.KKClusterComponentsReadyCondition)
	} else {
		var desired map[string]componentConfig
		configure := !stopping && syncErr == nil && validClusterEndpoint(endpoint) && machineErr == nil
		if configure {
			desired, err = r.clusterComponentConfigs(ctx, scope, machines)
		}
		configErr := err
		result.RequeueAfter, err = r.reconcileClusterComponents(ctx, scope, desired, stopping)
		if configErr != nil {
			conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterComponentsReadyCondition, "InvalidComponentConfiguration", clusterv1.ConditionSeverityError, "%s", configErr)
		} else if configure && desired == nil && result.RequeueAfter == 0 {
			conditions.MarkUnknown(kk, capkkinfrav1beta1.KKClusterComponentsReadyCondition, "WaitingForWorkloadVersion", "Waiting for the workload Kubernetes version")
			result.RequeueAfter = componentPoll
		}
	}
	spec, specErr := capkkinfrav1beta1.GetInventoryCAPKKSpec(scope.Inventory)
	if !stopping && validClusterEndpoint(endpoint) && spec != nil && spec.ClusterUID == cluster.UID {
		if retry := r.reconcileNodeLabels(ctx, scope, spec.Bindings); retry && (result.RequeueAfter == 0 || result.RequeueAfter > 30*time.Second) {
			result.RequeueAfter = 30 * time.Second
		}
	}
	r.summarizeClusterHealth(kk, paused)
	return result, errors.Join(syncErr, machineErr, specErr, err)
}

func legacyClusterComponentsUnmanaged(kk *capkkinfrav1beta1.KKCluster, machines []clusterMachine) bool {
	if kk.Spec.Components != nil || len(kk.Status.Components) != 0 || !kk.Status.ControlPlaneInitialized {
		return false
	}
	for _, pair := range machines {
		if pair.infra != nil && pair.infra.Spec.Operation == nil &&
			(pair.infra.Status.Ready || (pair.infra.Status.Initialization != nil && pair.infra.Status.Initialization.Provisioned)) &&
			pair.machine.Status.NodeRef != nil && pair.machine.Status.NodeRef.Name != "" {
			return true
		}
	}
	return false
}

func (r *KKClusterReconciler) parentCluster(ctx context.Context, kk *capkkinfrav1beta1.KKCluster) (*clusterv1.Cluster, error) {
	for _, ref := range kk.OwnerReferences {
		if ref.Kind != "Cluster" || ref.Name == "" || ref.UID == "" || !inAPIGroup(ref.APIVersion, clusterv1.GroupVersion.Group) {
			continue
		}
		cluster := &clusterv1.Cluster{}
		err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: kk.Namespace, Name: ref.Name}, cluster)
		if err != nil {
			return nil, ctrlclient.IgnoreNotFound(err)
		}
		if clusterOwnsKKCluster(cluster, kk) {
			return cluster, nil
		}
	}
	return nil, nil
}

func clusterPaused(cluster *clusterv1.Cluster, kk *capkkinfrav1beta1.KKCluster) bool {
	_, clusterPaused := cluster.Annotations[clusterv1.PausedAnnotation]
	_, kkPaused := kk.Annotations[clusterv1.PausedAnnotation]
	return cluster.Spec.Paused || clusterPaused || kkPaused
}

func validClusterEndpoint(endpoint clusterv1.APIEndpoint) bool {
	if endpoint.Host == "" || endpoint.Port < 1 || endpoint.Port > 65535 {
		return false
	}
	if ip, err := netip.ParseAddr(endpoint.Host); err == nil {
		return ip.Zone() == ""
	}
	return len(validation.IsDNS1123Subdomain(strings.TrimSuffix(strings.ToLower(endpoint.Host), "."))) == 0
}

func (r *KKClusterReconciler) clusterInventories(ctx context.Context, scope *clusterScope) ([]kkcorev1.Inventory, error) {
	list := &kkcorev1.InventoryList{}
	if err := r.reader().List(ctx, list, ctrlclient.InNamespace(scope.Namespace)); err != nil {
		return nil, errors.Wrap(err, "list cluster inventories")
	}
	var inventories []kkcorev1.Inventory
	for _, inv := range list.Items {
		source := inv.Annotations[kkcorev1.SourceAnnotation]
		if owner := metav1.GetControllerOfNoCopy(&inv); (inv.Name == scope.Name || migrationPending(&inv)) &&
			owner != nil && owner.Name == scope.KKCluster.Name &&
			ownerKind(*owner, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKCluster") && owner.UID != scope.KKCluster.UID {
			return nil, errors.Errorf("Inventory %q has a different KKCluster UID", inv.Name)
		}
		if ownerref.HasControllerOwner(&inv, scope.KKCluster) && (source == "" || source == kkcorev1.SourceCapkk) &&
			(inv.Labels[clusterv1.ClusterNameLabel] == "" || inv.Labels[clusterv1.ClusterNameLabel] == scope.Name) {
			spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(&inv)
			if err != nil {
				return nil, err
			}
			if spec != nil && spec.ClusterUID != scope.Cluster.UID && !migrationPending(&inv) {
				return nil, errors.Errorf("Inventory %q has a different CAPKK cluster UID", inv.Name)
			}
			inventories = append(inventories, inv)
		}
	}
	return inventories, nil
}

func (r *KKClusterReconciler) reconcileDelete(ctx context.Context, scope *clusterScope) error {
	for _, op := range scope.KKCluster.Status.Components {
		if op.PlaybookName != "" || len(op.PendingRevocations) != 0 {
			return nil
		}
	}
	inventories, err := r.clusterInventories(ctx, scope)
	if err != nil {
		return err
	}
	for _, inv := range inventories {
		// The Inventory controller owns binding retirement and its finalizer.
		// Deleting a KKCluster alone must not start retirement of active hosts.
		spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(&inv)
		if err != nil {
			return err
		}
		if scope.Cluster.DeletionTimestamp.IsZero() && spec != nil {
			for _, binding := range spec.Bindings {
				if binding.State != capkkinfrav1beta1.InventoryHostBindingAvailable {
					return errors.New("cannot delete Inventory with occupied hosts while its Cluster is active")
				}
			}
		}
		if inv.DeletionTimestamp.IsZero() {
			if err := r.Delete(ctx, &inv, ctrlclient.Preconditions{UID: &inv.UID, ResourceVersion: &inv.ResourceVersion}); ctrlclient.IgnoreNotFound(err) != nil {
				return errors.Wrapf(err, "delete Inventory %q", inv.Name)
			}
		}
	}
	if len(inventories) == 0 {
		controllerutil.RemoveFinalizer(scope.KKCluster, capkkinfrav1beta1.KKClusterFinalizer)
	}
	return nil
}

func (r *KKClusterReconciler) reconcileInventoryHosts(ctx context.Context, scope *clusterScope) (bool, error) {
	hosts, err := converter.ConvertKKClusterToInventoryHost(scope.KKCluster)
	if err == nil && len(hosts) != len(scope.KKCluster.Spec.InventoryHosts) {
		err = errors.New("Inventory host names must be unique")
	}
	if err == nil {
		err = protectBoundHosts(scope.Inventory, hosts)
	}
	if err != nil {
		scope.KKCluster.Status.FailureReason = capkkinfrav1beta1.KKClusterFailedInvalidHosts
		return false, err
	}
	if scope.Inventory.Name == "" {
		inv := &kkcorev1.Inventory{
			ObjectMeta: metav1.ObjectMeta{Name: scope.Name, Namespace: scope.Namespace,
				Labels: map[string]string{clusterv1.ClusterNameLabel: scope.Name}},
			Spec: kkcorev1.InventorySpec{Hosts: hosts},
		}
		kkcorev1.SetSource(inv, kkcorev1.SourceCapkk)
		if err := ctrl.SetControllerReference(scope.KKCluster, inv, r.Scheme); err != nil {
			return false, err
		}
		if err := r.Create(ctx, inv); err != nil {
			return false, errors.Wrap(err, "create CAPKK Inventory")
		}
		scope.Inventory = inv
		return true, nil
	}
	if inventoryHostsEqual(scope.Inventory.Spec.Hosts, hosts) {
		return false, nil
	}
	next := scope.Inventory.DeepCopy()
	next.Spec.Hosts = hosts
	if err := r.Patch(ctx, next, ctrlclient.MergeFromWithOptions(scope.Inventory, ctrlclient.MergeFromWithOptimisticLock{})); err != nil {
		return false, errors.Wrap(err, "sync CAPKK Inventory hosts")
	}
	scope.Inventory = next
	return true, nil
}

func protectBoundHosts(inv *kkcorev1.Inventory, hosts kkcorev1.InventoryHost) error {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil || spec == nil {
		return err
	}
	for name, binding := range spec.Bindings {
		if binding.State == capkkinfrav1beta1.InventoryHostBindingAvailable {
			continue
		}
		host, ok := hosts[name]
		if !ok {
			return errors.Errorf("cannot remove or rename in-use host %q (%s)", name, binding.State)
		}
		var vars struct {
			Connector struct {
				Host string `json:"host"`
				Port int32  `json:"port"`
			} `json:"connector"`
		}
		if err := json.Unmarshal(host.Raw, &vars); err != nil {
			return errors.Wrapf(err, "read connector target for in-use host %q", name)
		}
		addr, port, err := converter.NormalizeHostTarget(name, vars.Connector.Host, vars.Connector.Port)
		boundAddr, boundPort, boundErr := converter.NormalizeHostTarget(name, binding.TargetAddress, binding.EffectivePort)
		if err != nil || boundErr != nil || addr != boundAddr || port != boundPort {
			return errors.Errorf("cannot change the target address or port of in-use host %q (%s)", name, binding.State)
		}
	}
	return nil
}

type clusterMachine struct {
	machine *clusterv1.Machine
	infra   *capkkinfrav1beta1.KKMachine
}

func (r *KKClusterReconciler) clusterMachines(ctx context.Context, scope *clusterScope) ([]clusterMachine, error) {
	opts := []ctrlclient.ListOption{ctrlclient.InNamespace(scope.Namespace), ctrlclient.MatchingLabels{clusterv1.ClusterNameLabel: scope.Name}}
	infra := &capkkinfrav1beta1.KKMachineList{}
	if err := r.reader().List(ctx, infra, opts...); err != nil {
		return nil, errors.Wrap(err, "list KKMachines")
	}
	byName := make(map[string]*capkkinfrav1beta1.KKMachine, len(infra.Items))
	for i := range infra.Items {
		byName[infra.Items[i].Name] = &infra.Items[i]
	}
	machines := &clusterv1.MachineList{}
	// spec.clusterName is authoritative, including before CAPI sets labels.
	if err := r.reader().List(ctx, machines, ctrlclient.InNamespace(scope.Namespace)); err != nil {
		return nil, errors.Wrap(err, "list Machines")
	}
	var pairs []clusterMachine
	for i := range machines.Items {
		machine := &machines.Items[i]
		if !machineInCluster(machine, scope.Cluster) ||
			!refKind(&machine.Spec.InfrastructureRef, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKMachine") {
			continue
		}
		kk := byName[machine.Spec.InfrastructureRef.Name]
		if kk != nil && !machineOwnsKKMachine(machine, kk) {
			kk = nil
		}
		pairs = append(pairs, clusterMachine{machine: machine, infra: kk})
	}
	return pairs, nil
}

func (r *KKClusterReconciler) reconcileClusterHealth(scope *clusterScope, endpoint clusterv1.APIEndpoint, hostsChanged bool, syncErr error, machines []clusterMachine, machineErr error) {
	kk := scope.KKCluster
	status := &kk.Status
	if syncErr == nil {
		status.FailureReason, status.FailureMessage = "", ""
	} else {
		status.FailureMessage = syncErr.Error()
	}
	switch {
	case syncErr != nil:
		reason := "InventorySyncFailed"
		if status.FailureReason == capkkinfrav1beta1.KKClusterFailedInvalidHosts {
			reason = "InvalidHosts"
		}
		conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition, reason, clusterv1.ConditionSeverityError, "%s", syncErr)
	case hostsChanged:
		conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition, "WaitingForHostChecks", clusterv1.ConditionSeverityInfo, "")
	case scope.Inventory.Status.Ready:
		conditions.MarkTrue(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition)
	case scope.Inventory.Status.Phase == kkcorev1.InventoryPhaseFailed:
		conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition, capkkinfrav1beta1.KKClusterHostCheckFailedReason, clusterv1.ConditionSeverityError, "Required Inventory host checks failed")
	default:
		conditions.MarkFalse(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition, "WaitingForHostChecks", clusterv1.ConditionSeverityInfo, "")
	}
	status.Ready = validClusterEndpoint(endpoint) && conditions.IsTrue(kk, capkkinfrav1beta1.KKClusterNodeReachedCondition)
	status.ControlPlaneInitialized = status.ControlPlaneInitialized || status.Ready
	if validClusterEndpoint(endpoint) {
		conditions.MarkTrue(kk, endpointCondition)
	} else {
		conditions.MarkFalse(kk, endpointCondition, capkkinfrav1beta1.KKClusterWaitingForControlPlaneEndpointReason, clusterv1.ConditionSeverityInfo, "Provide an IP address or DNS name and a port in 1-65535")
	}
	var pending, failed []string
	for _, pair := range machines {
		machine, infra := pair.machine, pair.infra
		switch {
		//nolint:staticcheck // CAPI v1beta1 MachineStatus.FailureReason is still populated by v1beta1 controllers.
		case machine.Status.FailureReason != nil || infra != nil && infra.Status.FailureReason != "":
			failed = append(failed, machine.Name)
		case infra == nil || !machine.DeletionTimestamp.IsZero() || !infra.DeletionTimestamp.IsZero() ||
			!infra.Status.Ready || conditions.IsFalse(infra, clusterv1.ReadyCondition) ||
			!machine.Status.InfrastructureReady || !conditions.IsTrue(machine, clusterv1.ReadyCondition):
			pending = append(pending, machine.Name)
		}
	}
	slices.Sort(failed)
	slices.Sort(pending)
	cond := capkkinfrav1beta1.KKClusterKKMachineConditionReady
	switch {
	case machineErr != nil:
		conditions.MarkUnknown(kk, cond, "MachineReadFailed", "%s", machineErr)
	case len(failed) != 0:
		conditions.MarkFalse(kk, cond, "MachineFailed", clusterv1.ConditionSeverityError, "Failed Machines: %s", strings.Join(failed, ", "))
	case len(pending) != 0 || len(machines) == 0:
		conditions.MarkFalse(kk, cond, "WaitingForMachines", clusterv1.ConditionSeverityInfo, "Machines pending: %s", strings.Join(pending, ", "))
	default:
		conditions.MarkTrue(kk, cond)
	}
}

const endpointCondition clusterv1.ConditionType = "ControlPlaneEndpointReady"

func (r *KKClusterReconciler) summarizeClusterHealth(kk *capkkinfrav1beta1.KKCluster, paused bool) {
	ready := capkkinfrav1beta1.KKClusterReadyCondition
	if paused {
		conditions.MarkFalse(kk, ready, capkkinfrav1beta1.KKClusterPausedReason, clusterv1.ConditionSeverityInfo, "Cluster reconciliation is paused")
		return
	}
	for _, kind := range []clusterv1.ConditionType{endpointCondition, capkkinfrav1beta1.KKClusterNodeReachedCondition,
		capkkinfrav1beta1.KKClusterComponentsReadyCondition, capkkinfrav1beta1.KKClusterKKMachineConditionReady} {
		if dep := conditions.Get(kk, kind); dep != nil && dep.Status != corev1.ConditionTrue {
			conditions.Set(kk, &clusterv1.Condition{Type: ready, Status: dep.Status, Reason: dep.Reason, Severity: dep.Severity, Message: dep.Message})
			return
		}
	}
	conditions.MarkTrue(kk, ready)
}

// Log failed remote reads without including kubeconfig contents in conditions.
func logWorkloadError(ctx context.Context, err error, stage string) {
	klog.FromContext(ctx).V(4).Info("Workload cluster request failed", "stage", stage, "reason", apierrors.ReasonForError(err))
}
