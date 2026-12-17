package infrastructure

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	yaml "gopkg.in/yaml.v3"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
	"github.com/kubesphere/kubekey/v4/pkg/modules/cabpk"
)

const (
	inventoryIdentityAnnotation = "infrastructure.cluster.x-k8s.io/capkk-inventory-uid"
	kkclusterIdentityAnnotation = "infrastructure.cluster.x-k8s.io/capkk-cluster-uid"
	machinePoll                 = 10 * time.Second
)

var errMachineIdentity = errors.New("IdentityConflict")

// KKMachineReconciler observes exclusive bindings and drives their node operations.
type KKMachineReconciler struct {
	client.Client
	APIReader      client.Reader
	Dispatcher     *ManagedDispatcher
	Now            func() time.Time
	recoveryGrants []machineRecoveryGrant
}

var _ options.Controller = &KKMachineReconciler{}

func (r *KKMachineReconciler) Name() string { return "kkmachine-reconciler" }

func (r *KKMachineReconciler) SetupWithManager(mgr ctrl.Manager, o options.ControllerManagerServerOptions) error {
	if err := admissionv1.AddToScheme(mgr.GetScheme()); err != nil {
		return err
	}
	r.Client, r.APIReader = mgr.GetClient(), mgr.GetAPIReader()
	if config := os.Getenv("CAPKK_MACHINE_RECOVERY_GRANTS"); config != "" {
		if err := json.Unmarshal([]byte(config), &r.recoveryGrants); err != nil {
			return errors.Wrap(err, "decode CAPKK_MACHINE_RECOVERY_GRANTS")
		}
	}
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: o.MaxConcurrentReconciles}).
		For(&capkkinfrav1beta1.KKMachine{}).
		Watches(&kkcorev1.Playbook{}, handler.EnqueueRequestsFromMapFunc(r.playbookToMachine)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.podToMachine)).
		Watches(&kkcorev1.Inventory{}, handler.EnqueueRequestsFromMapFunc(r.inventoryToMachines)).
		Watches(&clusterv1.Machine{}, handler.EnqueueRequestsFromMapFunc(r.machineToKKMachine)).
		Watches(&clusterv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.clusterToMachines)).
		Watches(&capkkinfrav1beta1.KKCluster{}, handler.EnqueueRequestsFromMapFunc(r.kkclusterToMachines)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.secretToMachines)).
		Watches(&admissionv1.ValidatingWebhookConfiguration{}, handler.EnqueueRequestsFromMapFunc(r.webhookToMachines)).
		Complete(r)
}

func (r *KKMachineReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *KKMachineReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *KKMachineReconciler) dispatcher() *ManagedDispatcher {
	if r.Dispatcher != nil {
		return r.Dispatcher
	}
	return &ManagedDispatcher{Client: r.Client, APIReader: r.reader(), Scheme: r.Scheme(),
		Config: executorpod.LoadExecutorPodConfig(), VerifyWebhook: VerifyManagedStatusWebhook}
}

func (r *KKMachineReconciler) playbookToMachine(ctx context.Context, obj client.Object) []reconcile.Request {
	machine := &capkkinfrav1beta1.KKMachine{}
	if err := ownerref.GetOwnerFromObject(ctx, r.Client, obj, machine); err != nil {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(machine)}}
}

func (r *KKMachineReconciler) podToMachine(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj.GetLabels()[executorpod.ExecutorPlaybookUIDLabel] == "" {
		return nil
	}
	pb := &kkcorev1.Playbook{}
	if err := ownerref.GetOwnerFromObject(ctx, r.Client, obj, pb); err != nil {
		return nil
	}
	return r.playbookToMachine(ctx, pb)
}

func (r *KKMachineReconciler) inventoryToMachines(ctx context.Context, obj client.Object) []reconcile.Request {
	inv := obj.(*kkcorev1.Inventory)
	var requests []reconcile.Request
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil || spec == nil {
		return requests
	}
	seen := make(map[types.UID]bool)
	for _, binding := range spec.Bindings {
		if binding.KKMachineName == "" || binding.KKMachineUID == "" || seen[binding.KKMachineUID] {
			continue
		}
		key := client.ObjectKey{Namespace: inv.Namespace, Name: binding.KKMachineName}
		machine := &capkkinfrav1beta1.KKMachine{}
		if err := r.Get(ctx, key, machine); err == nil && machine.UID == binding.KKMachineUID {
			requests = append(requests, reconcile.Request{NamespacedName: key})
			seen[binding.KKMachineUID] = true
		}
	}
	return requests
}

func (r *KKMachineReconciler) machineToKKMachine(ctx context.Context, obj client.Object) []reconcile.Request {
	machine := obj.(*clusterv1.Machine)
	ref := &machine.Spec.InfrastructureRef
	if ref.Name == "" || !matchesReference(ref, machine.Namespace, "KKMachine", capkkinfrav1beta1.SchemeGroupVersion.Group) {
		return nil
	}
	key := client.ObjectKey{Namespace: machine.Namespace, Name: ref.Name}
	kkm := &capkkinfrav1beta1.KKMachine{}
	if err := r.Get(ctx, key, kkm); err != nil || !machineReferencesKKMachine(machine, kkm) {
		return nil
	}
	return []reconcile.Request{{NamespacedName: key}}
}

func (r *KKMachineReconciler) clusterToMachines(ctx context.Context, obj client.Object) []reconcile.Request {
	var machines clusterv1.MachineList
	if err := r.List(ctx, &machines, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range machines.Items {
		m := &machines.Items[i]
		if m.Spec.ClusterName == obj.GetName() {
			requests = append(requests, r.machineToKKMachine(ctx, m)...)
		}
	}
	var kkms capkkinfrav1beta1.KKMachineList
	if err := r.List(ctx, &kkms, client.InNamespace(obj.GetNamespace())); err == nil {
		for i := range kkms.Items {
			kkm := &kkms.Items[i]
			if info := kkm.Spec.CleanupInfo; info != nil && info.ClusterUID == obj.GetUID() {
				request := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(kkm)}
				if !slices.Contains(requests, request) {
					requests = append(requests, request)
				}
			}
		}
	}
	return requests
}

func (r *KKMachineReconciler) kkclusterToMachines(ctx context.Context, obj client.Object) []reconcile.Request {
	var clusters clusterv1.ClusterList
	if err := r.List(ctx, &clusters, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range clusters.Items {
		cluster := &clusters.Items[i]
		if clusterReferencesKKCluster(cluster, obj.(*capkkinfrav1beta1.KKCluster)) {
			requests = append(requests, r.clusterToMachines(ctx, cluster)...)
		}
	}
	var kkms capkkinfrav1beta1.KKMachineList
	if err := r.List(ctx, &kkms, client.InNamespace(obj.GetNamespace())); err == nil {
		for i := range kkms.Items {
			kkm := &kkms.Items[i]
			if obj.GetUID() != "" && kkm.Annotations[kkclusterIdentityAnnotation] == string(obj.GetUID()) {
				request := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(kkm)}
				if !slices.Contains(requests, request) {
					requests = append(requests, request)
				}
			}
		}
	}
	return requests
}

func (r *KKMachineReconciler) webhookToMachines(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj.GetName() != "validate-capkk" {
		return nil
	}
	var machines capkkinfrav1beta1.KKMachineList
	if err := r.List(ctx, &machines); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range machines.Items {
		kkm := &machines.Items[i]
		if kkm.Spec.Operation != nil && kkm.Spec.Operation.Phase == phaseActive {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(kkm)})
		}
	}
	return requests
}

func (r *KKMachineReconciler) secretToMachines(ctx context.Context, obj client.Object) []reconcile.Request {
	// Per-attempt resources are tracked through the Playbook and Inventory.
	if ref := metav1.GetControllerOfNoCopy(obj); ref != nil && ref.Kind == "Playbook" {
		return nil
	}
	var machines clusterv1.MachineList
	if err := r.List(ctx, &machines, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range machines.Items {
		m := &machines.Items[i]
		if ptr.Deref(m.Spec.Bootstrap.DataSecretName, "") == obj.GetName() {
			requests = append(requests, r.machineToKKMachine(ctx, m)...)
		}
	}
	var kkms capkkinfrav1beta1.KKMachineList
	if err := r.List(ctx, &kkms, client.InNamespace(obj.GetNamespace())); err == nil {
		for i := range kkms.Items {
			kkm := &kkms.Items[i]
			if info := kkm.Spec.CleanupInfo; info != nil && info.SecretRefName == obj.GetName() {
				requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(kkm)})
			}
		}
	}
	return requests
}

func matchesReference(ref *corev1.ObjectReference, namespace, kind, group string) bool {
	return ref != nil && ref.Name != "" && ref.Kind == kind &&
		(ref.Namespace == "" || ref.Namespace == namespace) && inAPIGroup(ref.APIVersion, group)
}

func machineReferencesKKMachine(machine *clusterv1.Machine, kkm *capkkinfrav1beta1.KKMachine) bool {
	ref := &machine.Spec.InfrastructureRef
	return machine.Namespace == kkm.Namespace && matchesReference(ref, kkm.Namespace, "KKMachine", capkkinfrav1beta1.SchemeGroupVersion.Group) &&
		ref.Name == kkm.Name && (ref.UID == "" || ref.UID == kkm.UID) && hasOwner(kkm, machine)
}

func clusterReferencesKKCluster(cluster *clusterv1.Cluster, kkc *capkkinfrav1beta1.KKCluster) bool {
	ref := cluster.Spec.InfrastructureRef
	return cluster.Namespace == kkc.Namespace && matchesReference(ref, kkc.Namespace, "KKCluster", capkkinfrav1beta1.SchemeGroupVersion.Group) &&
		ref.Name == kkc.Name && (ref.UID == "" || ref.UID == kkc.UID) && hasOwner(kkc, cluster)
}

type machineScope struct {
	inventorySpec *capkkinfrav1beta1.InventoryCAPKKSpec
	cluster       *clusterv1.Cluster
	kkcluster     *capkkinfrav1beta1.KKCluster
	machine       *clusterv1.Machine
	inventory     *kkcorev1.Inventory
	binding       capkkinfrav1beta1.InventoryHostBinding
	clusterName   string
}

func (s *machineScope) paused(kkm *capkkinfrav1beta1.KKMachine) bool {
	return isMachinePaused(s.cluster, s.kkcluster, kkm)
}

func getMachineScope(ctx context.Context, reader client.Reader, kkm *capkkinfrav1beta1.KKMachine) (*machineScope, error) {
	scope := &machineScope{}
	deleting := !kkm.DeletionTimestamp.IsZero()
	info := kkm.Spec.CleanupInfo
	for _, ref := range kkm.OwnerReferences {
		if ref.Kind != "Machine" || !inAPIGroup(ref.APIVersion, clusterv1.GroupVersion.Group) || ref.UID == "" {
			continue
		}
		if scope.machine != nil {
			return nil, errors.Wrap(errMachineIdentity, "multiple Machine owners")
		}
		machine := &clusterv1.Machine{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: ref.Name}, machine); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		if machine.UID != ref.UID || !machineReferencesKKMachine(machine, kkm) {
			return nil, errors.Wrap(errMachineIdentity, "Machine owner or infrastructure reference changed")
		}
		scope.machine, scope.clusterName = machine, machine.Spec.ClusterName
	}
	if info != nil {
		if scope.clusterName != "" && scope.clusterName != info.ClusterName {
			return nil, errors.Wrap(errMachineIdentity, "Machine cluster differs from persisted cleanup identity")
		}
		scope.clusterName = info.ClusterName
	}
	if scope.clusterName == "" {
		return scope, nil
	}

	cluster := &clusterv1.Cluster{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: scope.clusterName}, cluster); err == nil {
		if info != nil && info.ClusterUID != cluster.UID {
			return nil, errors.Wrap(errMachineIdentity, "Cluster UID differs from persisted cleanup identity")
		}
		scope.cluster = cluster
		if ref := cluster.Spec.InfrastructureRef; ref != nil {
			if !matchesReference(ref, kkm.Namespace, "KKCluster", capkkinfrav1beta1.SchemeGroupVersion.Group) {
				return nil, errors.Wrap(errMachineIdentity, "invalid Cluster infrastructure reference")
			}
			kkc := &capkkinfrav1beta1.KKCluster{}
			if err := reader.Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: ref.Name}, kkc); err == nil {
				if !clusterReferencesKKCluster(cluster, kkc) ||
					(kkm.Annotations[kkclusterIdentityAnnotation] != "" && kkm.Annotations[kkclusterIdentityAnnotation] != string(kkc.UID)) {
					return nil, errors.Wrap(errMachineIdentity, "KKCluster owner or UID changed")
				}
				scope.kkcluster = kkc
			} else if !apierrors.IsNotFound(err) {
				return nil, err
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}
	if !deleting && (scope.cluster == nil || scope.machine == nil || scope.kkcluster == nil) {
		return scope, nil
	}

	clusterUID := types.UID("")
	if scope.cluster != nil {
		clusterUID = scope.cluster.UID
	} else if info != nil {
		clusterUID = info.ClusterUID
	}
	var invs kkcorev1.InventoryList
	if err := reader.List(ctx, &invs, client.InNamespace(kkm.Namespace)); err != nil {
		return nil, err
	}
	for i := range invs.Items {
		inv := &invs.Items[i]
		bindings, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
		if err != nil {
			return nil, errors.Mark(err, errMachineIdentity)
		}
		if bindings == nil || clusterUID == "" || bindings.ClusterUID != clusterUID ||
			kkcorev1.SourceOf(inv) != "" && kkcorev1.SourceOf(inv) != kkcorev1.SourceCapkk {
			continue
		}
		if scope.kkcluster != nil {
			if !ownerref.HasControllerOwner(inv, scope.kkcluster) {
				continue
			}
		} else {
			owner := metav1.GetControllerOfNoCopy(inv)
			if owner == nil || owner.Kind != "KKCluster" || !inAPIGroup(owner.APIVersion, capkkinfrav1beta1.SchemeGroupVersion.Group) ||
				owner.UID == "" || string(owner.UID) != kkm.Annotations[kkclusterIdentityAnnotation] {
				continue
			}
		}
		for host, b := range bindings.Bindings {
			if b.KKMachineUID != kkm.UID || b.KKMachineName != kkm.Name {
				continue
			}
			if scope.inventory != nil || inv.UID == "" || b.BindingID == "" || b.HostName != host || host == _const.VariableLocalHost ||
				b.State == capkkinfrav1beta1.InventoryHostBindingAvailable || b.MachineUID == "" || b.MachineName == "" ||
				!bindingMachineOwner(kkm, b) ||
				(kkm.Annotations[inventoryIdentityAnnotation] != "" && kkm.Annotations[inventoryIdentityAnnotation] != string(inv.UID)) {
				return nil, errors.Wrap(errMachineIdentity, "exclusive Inventory binding does not match the Machine")
			}
			scope.inventory, scope.binding, scope.inventorySpec = inv, b, bindings
		}
	}
	if scope.kkcluster == nil && scope.inventory != nil {
		owner := metav1.GetControllerOfNoCopy(scope.inventory)
		kkc := &capkkinfrav1beta1.KKCluster{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: owner.Name}, kkc); err == nil {
			if kkc.UID != owner.UID || !slices.ContainsFunc(kkc.OwnerReferences, func(ref metav1.OwnerReference) bool {
				return ref.UID == clusterUID && ref.Name == scope.clusterName && ref.Kind == "Cluster" &&
					inAPIGroup(ref.APIVersion, clusterv1.GroupVersion.Group)
			}) {
				return nil, errors.Wrap(errMachineIdentity, "retained KKCluster does not match cleanup identity")
			}
			scope.kkcluster = kkc
		} else if !apierrors.IsNotFound(err) {
			return nil, err
		}
	}
	return scope, nil
}

func bindingMachineOwner(kkm *capkkinfrav1beta1.KKMachine, b capkkinfrav1beta1.InventoryHostBinding) bool {
	for _, ref := range kkm.OwnerReferences {
		if ref.Kind == "Machine" && inAPIGroup(ref.APIVersion, clusterv1.GroupVersion.Group) &&
			ref.Name == b.MachineName && ref.UID == b.MachineUID {
			return true
		}
	}
	return false
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=kkmachines;kkmachines/status;kkmachines/finalizers,verbs=get;list;watch;update;patch

func (r *KKMachineReconciler) Reconcile(ctx context.Context, req reconcile.Request) (result reconcile.Result, retErr error) {
	kkm := &capkkinfrav1beta1.KKMachine{}
	if err := r.reader().Get(ctx, req.NamespacedName, kkm); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	before := kkm.DeepCopy()
	defer func() {
		retErr = errors.Join(retErr, r.persistMachine(ctx, before, kkm))
	}()

	scope, err := getMachineScope(ctx, r.reader(), kkm)
	if err != nil {
		setMoveBlock(kkm, true)
	} else {
		defer func() { syncMachineMove(scope, kkm) }()
	}
	if errors.Is(err, errMachineIdentity) {
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineIdentityConflictReason, err.Error())
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	if scope.inventory != nil && migrationPending(scope.inventory) {
		return reconcile.Result{RequeueAfter: inventoryPollInterval}, nil
	}
	paused := scope.paused(kkm)
	if paused {
		conditions.MarkTrue(kkm, capkkinfrav1beta1.KKMachinePausedCondition)
	} else {
		conditions.MarkFalse(kkm, capkkinfrav1beta1.KKMachinePausedCondition, "NotPaused", clusterv1.ConditionSeverityInfo, "")
	}
	if kkm.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer) {
		if !paused {
			controllerutil.AddFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer)
		}
		return reconcile.Result{}, nil
	}
	if !kkm.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer) {
			return reconcile.Result{}, nil
		}
		if historicalDelivery(scope, kkm) || legacyDeletableDelivery(scope, kkm) {
			if paused {
				return reconcile.Result{}, nil
			}
			if err := checkProviderIdentity(scope, kkm); err != nil {
				machineNotReady(kkm, capkkinfrav1beta1.KKMachineIdentityConflictReason, err.Error())
				return reconcile.Result{}, nil
			}
			if kkm.Spec.CleanupInfo == nil {
				projectLegacyCleanupInfo(scope, kkm)
			}
			return r.ensureMachineAttempt(ctx, scope, kkm, capkkinfrav1beta1.KKMachineOperationActionCleanup)
		}
		return r.reconcileDelete(ctx, scope, kkm)
	}
	if scope.inventory == nil {
		machineNotReady(kkm, "WaitingForBinding", "Waiting for a verified Inventory binding")
		return reconcile.Result{}, nil
	}
	if err := checkProviderIdentity(scope, kkm); err != nil {
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineIdentityConflictReason, err.Error())
		return reconcile.Result{}, nil
	}
	if !paused && kkm.Spec.ProviderID == nil && kkm.Spec.CleanupInfo != nil {
		kkm.Spec.ProviderID = _const.Host2ProviderID(scope.clusterName, scope.binding.HostName)
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	if paused && kkm.Spec.Operation == nil {
		return reconcile.Result{}, nil
	}
	if historicalDelivery(scope, kkm) {
		setDeliveredHealth(kkm, scope)
		return reconcile.Result{}, nil
	}
	return r.reconcileNormal(ctx, scope, kkm)
}

func (r *KKMachineReconciler) persistMachine(ctx context.Context, before, after *capkkinfrav1beta1.KKMachine) error {
	status := after.Status.DeepCopy()
	after.Status = before.Status
	if !reflect.DeepEqual(before, after) {
		if err := r.Patch(ctx, after, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
	}
	status.ObservedGeneration = after.Generation
	if reflect.DeepEqual(&after.Status, status) {
		return nil
	}
	// Removing the finalizer may already have deleted the object.
	if !after.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(after, capkkinfrav1beta1.KKMachineFinalizer) {
		return nil
	}
	current := after.DeepCopy()
	after.Status = *status
	return r.Status().Patch(ctx, after, client.MergeFromWithOptions(current, client.MergeFromWithOptimisticLock{}))
}

func checkProviderIdentity(s *machineScope, kkm *capkkinfrav1beta1.KKMachine) error {
	providerID := *_const.Host2ProviderID(s.clusterName, s.binding.HostName)
	if (kkm.Spec.ProviderID != nil && *kkm.Spec.ProviderID != providerID) ||
		(s.binding.ProviderID != "" && s.binding.ProviderID != providerID) {
		return errors.Wrap(errMachineIdentity, "providerID differs from the exclusive binding")
	}
	if info := kkm.Spec.CleanupInfo; info != nil && (info.ProviderID != providerID || info.HostName != s.binding.HostName) {
		return errors.Wrap(errMachineIdentity, "cleanup identity differs from the exclusive binding")
	}
	if op := kkm.Spec.Operation; op != nil && op.BindingID != s.binding.BindingID {
		return errors.Wrap(errMachineIdentity, "operation belongs to a different binding")
	}
	return nil
}

func (r *KKMachineReconciler) reconcileNormal(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	if op != nil && op.Action != capkkinfrav1beta1.KKMachineOperationActionProvision {
		return r.unconfirmed(ctx, s, kkm, "A cleanup operation is already recorded")
	}
	if op != nil && op.Phase != phaseIntent {
		return r.reconcileAttempt(ctx, s, kkm, false)
	}
	if delivered(kkm) || kkm.Status.Ready && op == nil {
		// Legacy ready status cannot authorize a new installation; only a conflict-free
		// Ready binding backed by an observed CAPI NodeRef can be adopted in-place.
		if !delivered(kkm) {
			if !legacyDelivered(s, kkm) {
				return r.unconfirmed(ctx, s, kkm, "Legacy readiness requires verified delivery evidence")
			}
			if kkm.Spec.CleanupInfo == nil {
				projectLegacyCleanupInfo(s, kkm)
			}
		}
		setDeliveredHealth(kkm, s)
		return reconcile.Result{}, nil
	}
	if s.paused(kkm) {
		return reconcile.Result{}, nil
	}
	if op == nil && (kkm.Annotations[capkkinfrav1beta1.AddNodePlaybookAnnotation] != "" ||
		kkm.Annotations[capkkinfrav1beta1.DeleteNodePlaybookAnnotation] != "" ||
		s.binding.ProvisionedAt != nil || s.binding.State == capkkinfrav1beta1.InventoryHostBindingReady) {
		return r.unconfirmed(ctx, s, kkm, "Historical execution requires verification before provisioning")
	}
	if op != nil {
		// Recover the deterministic object first. A changed bootstrap input must
		// not hide work whose Create succeeded before the identity write-back.
		pb, err := r.operationPlaybook(ctx, kkm)
		if err != nil {
			return r.handleAttemptError(ctx, s, kkm, err)
		}
		if pb != nil {
			recordPlaybook(op, pb)
			return reconcile.Result{RequeueAfter: time.Millisecond}, nil
		}
	}
	if !s.cluster.DeletionTimestamp.IsZero() || !s.kkcluster.DeletionTimestamp.IsZero() ||
		!s.machine.DeletionTimestamp.IsZero() || !s.inventory.DeletionTimestamp.IsZero() || !r.canProvision(s.binding, op, kkm) {
		machineNotReady(kkm, "BindingUnavailable", "The binding is unavailable for a new provision attempt")
		return reconcile.Result{}, nil
	}
	if kkm.Spec.ProviderID == nil || kkm.Spec.CleanupInfo == nil {
		projectMachineIdentity(s, kkm)
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	if s.machine.Spec.Bootstrap.DataSecretName == nil {
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineWaitingForBootstrapDataReason, "Waiting for the Machine's CABPK Secret reference")
		return reconcile.Result{}, nil
	}
	return r.ensureMachineAttempt(ctx, s, kkm, capkkinfrav1beta1.KKMachineOperationActionProvision)
}

func projectMachineIdentity(s *machineScope, kkm *capkkinfrav1beta1.KKMachine) {
	kkm.Spec.ProviderID = _const.Host2ProviderID(s.clusterName, s.binding.HostName)
	kkm.Spec.Version = s.machine.Spec.Version
	info := &capkkinfrav1beta1.KKMachineCleanupInfo{
		ClusterName: s.clusterName, ClusterUID: s.cluster.UID, HostName: s.binding.HostName,
		ProviderID: *kkm.Spec.ProviderID, KubeVersion: ptr.Deref(s.machine.Spec.Version, ""),
		ControlPlaneEndpointType: s.kkcluster.Spec.ControlPlaneEndpointType, Roles: slices.Clone(s.binding.Roles),
	}
	if info.ControlPlaneEndpointType == "" {
		info.ControlPlaneEndpointType = capkkinfrav1beta1.ControlPlaneEndpointTypeVIP
	}
	if info.ControlPlaneEndpointType == capkkinfrav1beta1.ControlPlaneEndpointTypeVIP {
		info.VIPAddress = s.cluster.Spec.ControlPlaneEndpoint.Host
	}
	for _, host := range s.kkcluster.Spec.InventoryHosts {
		if host.Name == s.binding.HostName && host.Connector.SecretRef != nil {
			info.SecretRefName = host.Connector.SecretRef.Name
			break
		}
	}
	kkm.Spec.CleanupInfo = info
	setAnnotation(kkm, inventoryIdentityAnnotation, string(s.inventory.UID))
	setAnnotation(kkm, kkclusterIdentityAnnotation, string(s.kkcluster.UID))
}

func machineNotReady(kkm *capkkinfrav1beta1.KKMachine, reason, message string) {
	kkm.Status.Ready = false
	kkm.Status.FailureReason = capkkinfrav1beta1.KKMachineFailedReason(reason)
	kkm.Status.FailureMessage = message
	conditions.MarkFalse(kkm, capkkinfrav1beta1.KKMachineReadyCondition, reason, clusterv1.ConditionSeverityWarning, "%s", message)
}

func delivered(kkm *capkkinfrav1beta1.KKMachine) bool {
	return kkm.Status.Initialization != nil && kkm.Status.Initialization.Provisioned
}

func legacyDelivered(s *machineScope, kkm *capkkinfrav1beta1.KKMachine) bool {
	if s.inventory == nil || s.machine == nil || kkm.Spec.Operation != nil || !kkm.Status.Ready || kkm.Spec.ProviderID == nil {
		return false
	}
	if s.binding.State != capkkinfrav1beta1.InventoryHostBindingReady || s.binding.HandoverAudit != nil ||
		len(s.binding.PendingRevocations) != 0 || s.binding.ProviderID == "" ||
		*kkm.Spec.ProviderID != s.binding.ProviderID || s.binding.KKMachineUID != kkm.UID ||
		s.binding.MachineUID != s.machine.UID {
		return false
	}
	return s.machine.Status.NodeRef != nil && s.machine.Status.NodeRef.Name != ""
}

func legacyDeletableDelivery(s *machineScope, kkm *capkkinfrav1beta1.KKMachine) bool {
	if kkm.Spec.Operation != nil {
		return false
	}
	if legacyDelivered(s, kkm) {
		return true
	}
	return s.inventory != nil && delivered(kkm) && kkm.Spec.CleanupInfo != nil &&
		s.binding.State == capkkinfrav1beta1.InventoryHostBindingReady && s.binding.HandoverAudit == nil &&
		len(s.binding.PendingRevocations) == 0 && s.binding.KKMachineUID == kkm.UID
}

func projectLegacyCleanupInfo(s *machineScope, kkm *capkkinfrav1beta1.KKMachine) {
	projectMachineIdentity(s, kkm)
	if kkm.Spec.CleanupInfo == nil || len(kkm.Spec.Config.Raw) == 0 {
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(kkm.Spec.Config.Raw, &raw); err != nil {
		return
	}
	if cm, _, _ := unstructured.NestedString(raw, "cri", "container_manager"); cm != "" {
		kkm.Spec.CleanupInfo.ContainerManager = cm
	} else if cm, _, _ := unstructured.NestedString(raw, "container_manager"); cm != "" {
		kkm.Spec.CleanupInfo.ContainerManager = cm
	}
	if cni, _, _ := unstructured.NestedString(raw, "cni", "type"); cni != "" {
		kkm.Spec.CleanupInfo.CNIType = cni
	}
}

func setDeliveredHealth(kkm *capkkinfrav1beta1.KKMachine, s *machineScope) {
	if kkm.Spec.ProviderID == nil {
		machineNotReady(kkm, "WaitingForProviderID", "Waiting for the verified binding's providerID")
		return
	}
	kkm.Status.Initialization = &capkkinfrav1beta1.KKMachineInitializationStatus{Provisioned: true}
	op, quarantine := kkm.Spec.Operation, s.binding.Quarantine
	recovered := op != nil && op.Phase == phaseVerified && op.RetryRequestID != "" && quarantine != nil &&
		quarantine.OperationID == op.OperationID && quarantine.Attempt < op.Attempt && s.binding.HandoverAudit == nil
	if s.binding.State == capkkinfrav1beta1.InventoryHostBindingQuarantined && !recovered {
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineHostQuarantinedReason, "The delivered host is quarantined")
		return
	}
	if s.machine != nil && conditions.IsFalse(s.machine, clusterv1.MachineHealthCheckSucceededCondition) {
		machineNotReady(kkm, "MachineUnhealthy", "CAPI reported a failed Machine health check")
		return
	}
	kkm.Status.Ready, kkm.Status.FailureReason, kkm.Status.FailureMessage = true, "", ""
	conditions.MarkTrue(kkm, capkkinfrav1beta1.KKMachineReadyCondition)
}

type machineInputs struct {
	config         map[string]any
	mounts         executionMounts
	bootstrap, ssh *corev1.Secret
	digest         string
}

func machineAttemptInputs(ctx context.Context, reader client.Reader, s *machineScope, kkm *capkkinfrav1beta1.KKMachine,
	action capkkinfrav1beta1.KKMachineOperationAction,
) (*machineInputs, error) {
	info := kkm.Spec.CleanupInfo
	if info == nil || kkm.Spec.ProviderID == nil || info.ClusterUID != s.inventorySpec.ClusterUID {
		return nil, errors.Wrap(errMachineIdentity, "cleanup identity was not persisted")
	}
	sshRef, ssh, legacy, err := readBoundSSH(ctx, reader, s, kkm)
	if err != nil {
		return nil, err
	}
	in := &machineInputs{ssh: ssh, mounts: executionMounts{playbook: _const.CAPKKPlaybookDeleteNode, ssh: sshRef, legacySSH: legacy}}
	cfg := _const.LoadCAPKKRuntimeConfig()
	roles := info.Roles
	if action == capkkinfrav1beta1.KKMachineOperationActionProvision {
		in.mounts.playbook = _const.CAPKKPlaybookAddNode
		in.mounts.bootstrap = ptr.Deref(s.machine.Spec.Bootstrap.DataSecretName, "")
		if in.mounts.bootstrap == "" || ssh != nil && in.mounts.bootstrap == ssh.Name {
			return nil, errors.Wrap(errBootstrapInput, "a dedicated CABPK source Secret is required")
		}
		in.bootstrap = &corev1.Secret{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: in.mounts.bootstrap}, in.bootstrap); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, errors.Wrap(errBootstrapInput, "CABPK Secret is missing")
			}
			return nil, err
		}
		if in.bootstrap.UID == "" || in.bootstrap.ResourceVersion == "" || !in.bootstrap.DeletionTimestamp.IsZero() ||
			len(in.bootstrap.Data["value"]) == 0 || (len(in.bootstrap.Data["format"]) != 0 && string(in.bootstrap.Data["format"]) != cabpk.CloudConfigFormat) {
			return nil, errors.Wrap(errBootstrapInput, "CABPK Secret has invalid identity, format or value")
		}
		configured := kkcorev1.Config{Spec: kkm.Spec.Config}
		if len(configured.Spec.Raw) != 0 && !json.Valid(configured.Spec.Raw) {
			return nil, errors.Wrap(errManagedConfig, "invalid Machine config")
		}
		endpoint := s.cluster.Spec.ControlPlaneEndpoint
		input := converter.CAPKKConfigInput{
			Overrides: configured.Value(), WorkDir: cfg.WorkDir, DefaultsDir: cfg.DefaultsDir,
			KubeVersion: ptr.Deref(s.machine.Spec.Version, ""), NodeName: info.HostName, ProviderID: info.ProviderID,
			ClusterName: info.ClusterName, Roles: slices.Clone(s.binding.Roles),
			EndpointType: s.kkcluster.Spec.ControlPlaneEndpointType, EndpointHost: endpoint.Host, EndpointPort: endpoint.Port,
		}
		if input.EndpointType == "" {
			input.EndpointType = capkkinfrav1beta1.ControlPlaneEndpointTypeVIP
		}
		if net := s.cluster.Spec.ClusterNetwork; net != nil {
			if net.Pods != nil {
				input.PodCIDRs = net.Pods.CIDRBlocks
			}
			if net.Services != nil {
				input.ServiceCIDRs = net.Services.CIDRBlocks
			}
		}
		if _, exists := input.Overrides[_const.VariableConnector]; exists {
			return nil, errors.Wrap(errManagedConfig, "Machine config cannot override the bound connector")
		}
		socket, err := bootstrapCRISocket(in.bootstrap.Data["value"])
		if err != nil {
			return nil, err
		}
		input.CRISocket = socket
		result, err := converter.ConvertAndMergeCAPKKConfig(input)
		if socket == "" && err != nil {
			// An omitted socket allows kubeadm to detect the sole configured CRI.
			for _, fallback := range []string{"unix:///var/run/containerd/containerd.sock", "unix:///var/run/cri-dockerd.sock"} {
				input.CRISocket = fallback
				if candidate, candidateErr := converter.ConvertAndMergeCAPKKConfig(input); candidateErr == nil {
					result, err = candidate, nil
					break
				}
			}
		}
		if err != nil {
			return nil, errors.Mark(err, errManagedConfig)
		}
		in.config = result.Config
		in.config["cloud_config_dir"] = path.Dir(cfg.CloudConfigPath)
	} else {
		// Cleanup uses the recorded inputs and installed resource evidence.
		// It does not load the install version catalog or new bootstrap data.
		endpointType := string(info.ControlPlaneEndpointType)
		if endpointType == string(capkkinfrav1beta1.ControlPlaneEndpointTypeVIP) {
			endpointType = "kube-vip"
		}
		in.config = map[string]any{
			_const.Workdir: cfg.WorkDir, "node_name": info.HostName, "provider_id": info.ProviderID,
			"kube_version": info.KubeVersion, "container_manager": info.ContainerManager,
			"cri": map[string]any{"container_manager": info.ContainerManager},
			"cni": map[string]any{"type": info.CNIType},
			"kubernetes": map[string]any{"cluster_name": info.ClusterName, "roles": roles,
				"control_plane_endpoint": map[string]any{"type": endpointType,
					"kube_vip": map[string]any{"address": info.VIPAddress}}},
		}
	}
	in.config["binary_dir"], in.config["capkk_binary_dir"] = cfg.BinaryDir, cfg.BinaryDir
	cfgDigest, err := converter.ComputeComponentConfigDigest(string(action), "", in.config)
	if err != nil {
		return nil, err
	}
	in.digest, err = operationDigest([]any{s.binding.BindingID, s.binding.HostName, s.binding.TargetAddress,
		s.binding.EffectivePort, s.inventory.UID, cfgDigest, sshRef, secretIdentity(ssh), secretIdentity(in.bootstrap)})
	return in, err
}

// Read only the CRI selection needed by the config converter. The executor
// validates and applies the complete payload.
func bootstrapCRISocket(payload []byte) (string, error) {
	var cloud struct {
		Files []struct {
			Path    string `yaml:"path"`
			Content string `yaml:"content"`
		} `yaml:"write_files"`
	}
	if err := yaml.Unmarshal(payload, &cloud); err != nil {
		return "", errors.Wrap(errBootstrapInput, "malformed cloud-config")
	}
	found := false
	var socket string
	for _, file := range cloud.Files {
		if file.Path != "/run/kubeadm/kubeadm.yaml" && file.Path != "/run/kubeadm/kubeadm-join-config.yaml" {
			continue
		}
		decoder := yaml.NewDecoder(bytes.NewBufferString(file.Content))
		for {
			var doc struct {
				Kind string `yaml:"kind"`
				Node struct {
					Socket string `yaml:"criSocket"`
				} `yaml:"nodeRegistration"`
			}
			err := decoder.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", errors.Wrap(errBootstrapInput, "malformed kubeadm configuration")
			}
			if doc.Kind != "InitConfiguration" && doc.Kind != "JoinConfiguration" {
				continue
			}
			if found {
				return "", errors.Wrap(errBootstrapInput, "multiple kubeadm node registration configurations")
			}
			found, socket = true, doc.Node.Socket
		}
	}
	if !found {
		return "", errors.Wrap(errBootstrapInput, "missing kubeadm node registration configuration")
	}
	switch socket {
	case "", "unix:///var/run/containerd/containerd.sock", "unix:///run/containerd/containerd.sock",
		"unix:///var/run/cri-dockerd.sock", "unix:///var/run/dockershim.sock":
		return socket, nil
	default:
		return "", errors.Wrap(errBootstrapInput, "unsupported kubeadm nodeRegistration.criSocket")
	}
}

func secretIdentity(s *corev1.Secret) []string {
	if s == nil {
		return nil
	}
	return []string{s.Namespace, s.Name, string(s.UID), s.ResourceVersion}
}

func readBoundSSH(ctx context.Context, reader client.Reader, s *machineScope, kkm *capkkinfrav1beta1.KKMachine,
) (*capkkinfrav1beta1.InventoryHostSecretRef, *corev1.Secret, bool, error) {
	raw, ok := s.inventory.Spec.Hosts[s.binding.HostName]
	if !ok {
		return nil, nil, false, errors.Wrap(errMachineIdentity, "bound host is missing from Inventory")
	}
	var hostVars struct {
		Connector struct {
			Host       string `json:"host"`
			Port       int32  `json:"port"`
			Type       string `json:"type"`
			PrivateKey string `json:"private_key"`
		} `json:"connector"`
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, false, errors.Mark(err, errManagedConfig)
	}
	if err := json.Unmarshal(data, &hostVars); err != nil {
		return nil, nil, false, errors.Wrap(errManagedConfig, "invalid bound connector")
	}
	conn := hostVars.Connector
	if conn.Type != "" && conn.Type != "ssh" {
		return nil, nil, false, errors.Wrap(errManagedConfig, "bound connector must be SSH")
	}
	addr, effectivePort, err := converter.NormalizeHostTarget(s.binding.HostName, conn.Host, conn.Port)
	if err != nil || addr != s.binding.TargetAddress || effectivePort != s.binding.EffectivePort {
		return nil, nil, false, errors.Wrap(errMachineIdentity, "Inventory connector target differs from the binding")
	}
	keyPath := conn.PrivateKey
	ref, err := connectorSecretRef(keyPath)
	if err != nil {
		return nil, nil, false, err
	}
	legacy := false
	if s.kkcluster != nil {
		for _, h := range s.kkcluster.Spec.InventoryHosts {
			if h.Name == s.binding.HostName && h.Connector.SecretRef != nil {
				wanted := h.Connector.SecretRef
				if wanted.PrivateKeyKey != "" && (ref == nil || ref.Name != wanted.Name || ref.PrivateKeyKey != wanted.PrivateKeyKey) {
					return nil, nil, false, errors.Wrap(errMachineIdentity, "Inventory credential does not match the bound host reference")
				}
				ref = wanted
			}
		}
		if name, present := s.kkcluster.Annotations[capkkinfrav1beta1.KKClusterSSHPrivateKeyAnnotation]; ref == nil && present &&
			strings.HasPrefix(keyPath, "/root/.ssh/") && path.Dir(keyPath) == "/root/.ssh" {
			if name == "" {
				name = s.clusterName + "-ssh"
			}
			ref = &capkkinfrav1beta1.InventoryHostSecretRef{Name: name, PrivateKeyKey: path.Base(keyPath)}
			legacy = true
		}
	}
	info := kkm.Spec.CleanupInfo
	if s.kkcluster == nil && (ref == nil || info == nil || info.SecretRefName == "" || ref.Name != info.SecretRefName) {
		return nil, nil, false, errors.Wrap(errMachineIdentity, "cannot verify the same-namespace credential after losing KKCluster")
	}
	if ref == nil {
		return nil, nil, false, nil
	}
	if ref.PrivateKeyKey == "" && ref.PasswordKey != "" {
		opts, err := inventoryConnectorOptions(s.inventory, s.binding.HostName)
		if err != nil {
			return nil, nil, false, errors.Mark(err, errManagedConfig)
		}
		if !hasInlineSSHCredential(opts) {
			return nil, nil, false, errors.Wrap(errManagedConfig, "use an SSH private key reference or an inline Inventory credential")
		}
	}
	if len(validation.IsDNS1123Subdomain(ref.Name)) != 0 || ref.Name == s.clusterName+"-kubeconfig" {
		return nil, nil, false, errors.Wrap(errManagedConfig, "invalid bound SSH Secret name")
	}
	sec := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: ref.Name}, sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, false, errors.Wrap(errManagedConfig, "bound SSH Secret is missing")
		}
		return nil, nil, false, err
	}
	if sec.UID == "" || sec.ResourceVersion == "" || sec.Namespace != kkm.Namespace || !sec.DeletionTimestamp.IsZero() ||
		ref.PrivateKeyKey != "" && len(sec.Data[ref.PrivateKeyKey]) == 0 {
		return nil, nil, false, errors.Wrap(errManagedConfig, "bound SSH credential is missing required keys")
	}
	return ref, sec, legacy, nil
}

func connectorSecretRef(keyPath string) (*capkkinfrav1beta1.InventoryHostSecretRef, error) {
	keyPath, mounted := strings.CutPrefix(keyPath, "/capkk/ssh/")
	if !mounted {
		return nil, nil
	}
	name, key, ok := strings.Cut(keyPath, "/")
	if !ok || name == "" || len(validation.IsConfigMapKey(key)) != 0 {
		return nil, errors.Wrap(errManagedConfig, "bound SSH private key must select a key from a credential Secret")
	}
	return &capkkinfrav1beta1.InventoryHostSecretRef{Name: name, PrivateKeyKey: key}, nil
}

func (r *KKMachineReconciler) ensureMachineAttempt(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine,
	action capkkinfrav1beta1.KKMachineOperationAction,
) (reconcile.Result, error) {
	in, err := machineAttemptInputs(ctx, r.reader(), s, kkm, action)
	if err != nil {
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	op := kkm.Spec.Operation
	if op == nil || op.Action != action {
		id, err := operationDigest([]any{kkm.UID, s.binding.BindingID, action})
		if err != nil {
			return reconcile.Result{}, err
		}
		delete(kkm.Annotations, retryStartedAnnotation)
		kkm.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{
			BindingID: s.binding.BindingID, Action: action, OperationID: id, InputDigest: in.digest, Attempt: 1, Phase: phaseIntent,
		}
		if action == capkkinfrav1beta1.KKMachineOperationActionProvision {
			saveCleanupConfig(kkm, s, in)
		}
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	if op.InputDigest != in.digest {
		op.InputDigest = in.digest
		if action == capkkinfrav1beta1.KKMachineOperationActionProvision {
			saveCleanupConfig(kkm, s, in)
		}
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	m := &capkkinfrav1beta1.PlaybookCAPKKMetadata{
		BindingID: op.BindingID, OperationID: op.OperationID, Action: string(op.Action),
		Attempt: op.Attempt, InputDigest: op.InputDigest, TargetHost: s.binding.HostName, StrictSingleTarget: true,
	}
	vols, mounts := (&clusterScope{Request: reconcile.Request{NamespacedName: client.ObjectKey{Namespace: kkm.Namespace, Name: s.clusterName}}}).getVolumeMounts(ctx, in.mounts)
	ref := ownerref.ObjectRef(r.Client, s.inventory)
	if ref == nil {
		return reconcile.Result{}, errAttemptIdentity
	}
	ref.UID = s.inventory.UID
	config, err := marshalMachineAttemptConfig(in.config, op.BindingID, op.OperationID)
	if err != nil {
		return reconcile.Result{}, err
	}
	want := &kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{clusterv1.ClusterNameLabel: s.clusterName}},
		Spec: kkcorev1.PlaybookSpec{
			Project: kkcorev1.PlaybookProject{Addr: _const.LoadCAPKKRuntimeConfig().ProjectDir}, Playbook: in.mounts.playbook,
			InventoryRef: ref, Volumes: vols, VolumeMounts: mounts,
			Config: kkcorev1.Config{Spec: runtime.RawExtension{Raw: config}},
		},
	}
	d := r.dispatcher()
	if err := setMachinePlaybookIdentity(want, kkm, d.Scheme, m); err != nil {
		return reconcile.Result{}, err
	}
	if err := r.checkMachineDispatch(ctx, r.reader(), s, kkm, want); err != nil {
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	if err := d.prepare(ctx, want); err != nil {
		if revokeErr := d.revokePrepared(ctx, want); revokeErr != nil {
			return reconcile.Result{}, errors.Join(err, revokeErr)
		}
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	if err := r.checkMachineDispatch(ctx, r.reader(), s, kkm, want); err != nil {
		if revokeErr := d.revokePrepared(ctx, want); revokeErr != nil {
			return reconcile.Result{}, errors.Join(err, revokeErr)
		}
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	pb, err := d.publish(ctx, kkm, want)
	if err != nil {
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	recordPlaybook(op, pb)
	return reconcile.Result{RequeueAfter: time.Millisecond}, nil
}

func saveCleanupConfig(kkm *capkkinfrav1beta1.KKMachine, s *machineScope, in *machineInputs) {
	info := kkm.Spec.CleanupInfo
	kkm.Spec.Version = s.machine.Spec.Version
	info.KubeVersion = ptr.Deref(s.machine.Spec.Version, "")
	info.Roles = slices.Clone(s.binding.Roles)
	info.ContainerManager, _, _ = unstructured.NestedString(in.config, "cri", "container_manager")
	info.CNIType, _, _ = unstructured.NestedString(in.config, "cni", "type")
	info.ControlPlaneEndpointType = s.kkcluster.Spec.ControlPlaneEndpointType
	if info.ControlPlaneEndpointType == "" {
		info.ControlPlaneEndpointType = capkkinfrav1beta1.ControlPlaneEndpointTypeVIP
	}
	info.VIPAddress, _, _ = unstructured.NestedString(in.config, "kubernetes", "control_plane_endpoint", "kube_vip", "address")
	info.SecretRefName = ""
	if in.ssh != nil {
		info.SecretRefName = in.ssh.Name
	}
}

func (r *KKMachineReconciler) canProvision(binding capkkinfrav1beta1.InventoryHostBinding, op *capkkinfrav1beta1.KKMachineOperationRecord, kkm *capkkinfrav1beta1.KKMachine) bool {
	if binding.HandoverAudit != nil || delivered(kkm) {
		return false
	}
	switch binding.State {
	case capkkinfrav1beta1.InventoryHostBindingReserved, capkkinfrav1beta1.InventoryHostBindingProvisioning:
		return true
	case capkkinfrav1beta1.InventoryHostBindingQuarantined:
		return op != nil && slices.ContainsFunc(r.recoveryGrants, func(grant machineRecoveryGrant) bool {
			return grant.Action == "retry" && grant.RequestID != "" && grant.RequestID == op.RetryRequestID &&
				grant.MachineUID == kkm.UID && grant.Namespace == kkm.Namespace && grant.BindingID == op.BindingID &&
				grant.OperationID == op.OperationID && grant.Attempt == op.Attempt-1
		})
	default:
		return false
	}
}

func marshalMachineAttemptConfig(cfg map[string]any, bindingID, operationID string) ([]byte, error) {
	out := maps.Clone(cfg)
	out["binding_id"] = bindingID
	out["operation_id"] = operationID
	return json.Marshal(out)
}

func recordPlaybook(op *capkkinfrav1beta1.KKMachineOperationRecord, pb *kkcorev1.Playbook) {
	op.PlaybookName, op.PlaybookUID, op.Phase = pb.Name, pb.UID, phaseActive
}
