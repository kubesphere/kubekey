package infrastructure

import (
	"context"
	"reflect"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

const inventoryPollInterval = 15 * time.Second

// InventoryReconciler owns CAPKK Inventory allocation, checks and retirement.
type InventoryReconciler struct {
	ctrlclient.Client
	APIReader  ctrlclient.Reader
	NodeReader WorkloadNodeReader
	migrations []migrationGrant
}

var _ options.Controller = &InventoryReconciler{}

func (r *InventoryReconciler) Name() string {
	return "inventory-reconciler"
}

func (r *InventoryReconciler) SetupWithManager(mgr manager.Manager, o options.ControllerManagerServerOptions) error {
	r.Client = mgr.GetClient()
	r.APIReader = mgr.GetAPIReader()
	var err error
	r.migrations, err = migrationGrants()
	if err != nil {
		return err
	}
	enqueue := handler.EnqueueRequestsFromMapFunc(r.objectToInventoryMapFunc)

	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(ctrlcontroller.Options{MaxConcurrentReconciles: o.MaxConcurrentReconciles}).
		For(&kkcorev1.Inventory{}).
		Watches(&capkkinfrav1beta1.KKMachine{}, enqueue).
		Watches(&clusterv1beta1.Machine{}, enqueue).
		Watches(&capkkinfrav1beta1.KKCluster{}, enqueue).
		Watches(&clusterv1beta1.Cluster{}, enqueue).
		Watches(&corev1.Secret{}, enqueue).
		Watches(&kkcorev1.Playbook{}, enqueue).
		Complete(r)
}

func (r *InventoryReconciler) reader() ctrlclient.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}

	return r.Client
}

func (r *InventoryReconciler) objectToInventoryMapFunc(ctx context.Context, obj ctrlclient.Object) []ctrl.Request {
	if obj.GetNamespace() == "" {
		return nil
	}
	invs := &kkcorev1.InventoryList{}
	if err := r.reader().List(ctx, invs, ctrlclient.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var reqs []ctrl.Request
	for i := range invs.Items {
		inv := &invs.Items[i]
		scope, err := r.inventoryScope(ctx, inv)
		if err != nil || scope == nil {
			continue
		}
		match := false
		switch obj := obj.(type) {
		case *clusterv1beta1.Cluster:
			match = obj.Name == scope.Name && obj.UID == scope.Cluster.UID
		case *capkkinfrav1beta1.KKCluster:
			match = obj.Name == scope.KKCluster.Name && obj.UID == scope.KKCluster.UID
		case *clusterv1beta1.Machine:
			match = hasRecordedMachine(inv, obj)
			if !match && r.currentInventoryEvent(ctx, obj) {
				match, _ = r.machineInCluster(ctx, scope, obj)
			}
		case *capkkinfrav1beta1.KKMachine:
			match = hasRecordedMachine(inv, obj)
			if !match && r.currentInventoryEvent(ctx, obj) {
				machine := &clusterv1beta1.Machine{}
				ref := metav1.GetControllerOfNoCopy(obj)
				if ref != nil && ownerKind(*ref, clusterv1beta1.GroupVersion.Group, "Machine") &&
					r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: obj.Namespace, Name: ref.Name}, machine) == nil &&
					machineRefMatches(machine, obj) {
					match, _ = r.machineInCluster(ctx, scope, machine)
				}
			}
		case *corev1.Secret:
			match = inventoryUsesSecret(scope, obj.Name)
		case *kkcorev1.Playbook:
			match = ownerref.HasControllerOwner(obj, inv)
		}
		if match {
			reqs = append(reqs, ctrl.Request{NamespacedName: ctrlclient.ObjectKeyFromObject(inv)})
		}
	}

	return reqs
}

func (r *InventoryReconciler) currentInventoryEvent(ctx context.Context, obj ctrlclient.Object) bool {
	current := obj.DeepCopyObject().(ctrlclient.Object)
	return obj.GetUID() != "" && r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(obj), current) == nil &&
		current.GetUID() == obj.GetUID()
}

// inventoryScope resolves the ownership chain without requiring a control plane
// or MachineDeployment to exist.
func (r *InventoryReconciler) inventoryScope(ctx context.Context, inv *kkcorev1.Inventory) (*clusterScope, error) {
	if source := kkcorev1.SourceOf(inv); source != "" && source != kkcorev1.SourceCapkk {
		return nil, nil
	}
	owner := metav1.GetControllerOfNoCopy(inv)
	if inv.Namespace == "" || inv.UID == "" || owner == nil ||
		!ownerKind(*owner, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKCluster") {
		return nil, nil
	}
	namespace := inv.Namespace
	infra := &capkkinfrav1beta1.KKCluster{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: owner.Name}, infra); err != nil {
		return nil, errors.Wrap(err, "get Inventory's KKCluster")
	}
	if !ownerref.HasControllerOwner(inv, infra) {
		return nil, errors.New("Inventory owner no longer matches KKCluster identity")
	}

	var clusterOwner *metav1.OwnerReference
	for i := range infra.OwnerReferences {
		if ownerKind(infra.OwnerReferences[i], clusterv1beta1.GroupVersion.Group, "Cluster") {
			clusterOwner = &infra.OwnerReferences[i]

			break
		}
	}
	if clusterOwner == nil {
		return nil, errors.New("waiting for KKCluster's Cluster owner")
	}
	req := ctrl.Request{NamespacedName: ctrlclient.ObjectKey{Namespace: namespace, Name: clusterOwner.Name}}
	cluster := &clusterv1beta1.Cluster{}
	if err := r.reader().Get(ctx, req.NamespacedName, cluster); err != nil {
		return nil, errors.Wrap(err, "get KKCluster's Cluster")
	}
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil {
		return nil, err
	}
	status, err := capkkinfrav1beta1.GetInventoryCAPKKStatus(inv)
	if err != nil {
		return nil, err
	}
	if !ownerref.MatchesOwnerRef(*clusterOwner, cluster) ||
		!matchesInventoryRef(cluster.Spec.InfrastructureRef, namespace, infra, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKCluster") ||
		spec != nil && spec.ClusterUID != cluster.UID {
		return nil, errors.New("Inventory ownership no longer matches Cluster identity")
	}

	return &clusterScope{Request: req, Cluster: cluster, KKCluster: infra, Inventory: inv, inventorySpec: spec, inventoryStatus: status, client: r.Client}, nil
}

func ownerKind(ref metav1.OwnerReference, group, kind string) bool {
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	return err == nil && gv.Version != "" && gv.Group == group && ref.Kind == kind && ref.Name != "" && ref.UID != ""
}

func matchesInventoryRef(ref *corev1.ObjectReference, namespace string, obj ctrlclient.Object, group, kind string) bool {
	if ref == nil || obj.GetNamespace() != namespace || obj.GetUID() == "" {
		return false
	}
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	return err == nil && gv.Version != "" && gv.Group == group && ref.Kind == kind &&
		ref.Name == obj.GetName() && (ref.Namespace == "" || ref.Namespace == namespace) &&
		(ref.UID == "" || ref.UID == obj.GetUID())
}

// +kubebuilder:rbac:groups=kubekey.kubesphere.io,resources=inventories;inventories/status;inventories/finalizers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kubekey.kubesphere.io,resources=playbooks;playbooks/status;playbooks/finalizers,verbs=get;list;watch;create;update;patch;delete

func (r *InventoryReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var result ctrl.Result
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var err error
		result, err = r.reconcileInventory(ctx, req)
		return err
	})

	return result, err
}

func (r *InventoryReconciler) reconcileInventory(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	inv := &kkcorev1.Inventory{}
	if err := r.reader().Get(ctx, req.NamespacedName, inv); err != nil {
		return ctrl.Result{}, ctrlclient.IgnoreNotFound(err)
	}
	if source := kkcorev1.SourceOf(inv); source != "" && source != kkcorev1.SourceCapkk {
		return ctrl.Result{}, nil
	}
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil {
		return ctrl.Result{}, err
	}
	if migrationPending(inv) {
		return ctrl.Result{RequeueAfter: inventoryPollInterval}, r.migrateInventory(ctx, inv)
	}
	scope, err := r.inventoryScope(ctx, inv)
	if err != nil || scope == nil {
		if err != nil && spec != nil {
			err = errors.Join(err, r.markInventoryMove(ctx, inv, true))
		}
		return ctrl.Result{}, err
	}
	if inv.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer) {
		controllerutil.AddFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer)
		return ctrl.Result{}, r.Update(ctx, inv)
	}
	if !inv.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer) {
		return ctrl.Result{}, nil
	}

	before := inv.DeepCopy()
	machines, err := r.listInventoryMachines(ctx, scope)
	if err != nil {
		return ctrl.Result{}, err
	}
	rejectStaleMigrationClaims(scope, &machines)
	playbooks, err := r.listHostCheckPlaybooks(ctx, inv)
	if err != nil {
		return ctrl.Result{}, err
	}
	hosts, err := r.inventoryHostChecks(ctx, scope)
	if err != nil {
		return ctrl.Result{}, err
	}
	paused := scope.isPaused()
	retiring := !inv.DeletionTimestamp.IsZero() || !scope.Cluster.DeletionTimestamp.IsZero() ||
		!scope.KKCluster.DeletionTimestamp.IsZero()
	var legacy []LegacyBindingClaim
	waiting := false
	if !paused {
		if scope.inventorySpec == nil {
			scope.inventorySpec = &capkkinfrav1beta1.InventoryCAPKKSpec{ClusterUID: scope.Cluster.UID}
		}
		if scope.inventorySpec.Bindings == nil {
			scope.inventorySpec.Bindings = make(map[string]capkkinfrav1beta1.InventoryHostBinding)
		}
		legacy = backfillBindings(scope, machines, hosts, true)
		markHostConflicts(scope, hosts)
		waiting = r.observeInventoryBindings(ctx, scope, machines, hosts, !retiring)
	} else if !retiring && scope.inventorySpec != nil {
		for name, b := range scope.inventorySpec.Bindings {
			if h := hosts[name]; h != nil && b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming {
				h.recheck = true
			}
		}
	}
	checks, pending, err := r.reconcileHostChecks(ctx, scope, hosts, playbooks, paused || retiring)
	if err != nil {
		return ctrl.Result{}, err
	}
	waiting = waiting || pending || machines.unverified
	if !paused {
		if !inv.DeletionTimestamp.IsZero() {
			waiting, err = r.reconcileDelete(ctx, scope, machines, playbooks)
			if err != nil {
				return ctrl.Result{}, err
			}
		} else if !retiring {
			for name, h := range hosts {
				if h.passedRecheck {
					delete(scope.inventorySpec.Bindings, name)
				}
			}
			r.allocateInventoryHosts(scope, machines, hosts, legacy)
		}
		syncInventoryGroups(inv, scope.inventorySpec, hosts)
		if len(scope.inventorySpec.Bindings) == 0 {
			scope.inventorySpec.Bindings = nil
		}
	}
	writeStatus := controllerutil.ContainsFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer)
	if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(inv, scope.inventorySpec); err != nil {
		return ctrl.Result{}, err
	}
	if writeStatus {
		scope.inventoryStatus.ObservedGeneration = inv.Generation
		if len(scope.inventoryStatus.Hosts) == 0 {
			scope.inventoryStatus.Hosts = nil
		}
		if err := capkkinfrav1beta1.SetInventoryCAPKKStatus(inv, scope.inventoryStatus); err != nil {
			return ctrl.Result{}, err
		}
	}
	if !reflect.DeepEqual(before.Spec, inv.Spec) || !reflect.DeepEqual(before.Finalizers, inv.Finalizers) || !reflect.DeepEqual(before.Annotations, inv.Annotations) {
		setMoveBlock(inv, len(checks) != 0 || pending || len(inventoryMoveBlockers(inv, playbooks)) != 0)
		current, err := r.inventoryScope(ctx, inv)
		if err != nil {
			return ctrl.Result{}, err
		}
		if current == nil || current.isPaused() != paused ||
			current.Cluster.DeletionTimestamp.IsZero() != scope.Cluster.DeletionTimestamp.IsZero() ||
			current.KKCluster.DeletionTimestamp.IsZero() != scope.KKCluster.DeletionTimestamp.IsZero() {
			return ctrl.Result{RequeueAfter: inventoryPollInterval}, nil
		}
		valid, err := r.verifyInventoryClaims(ctx, current, before)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !valid {
			return ctrl.Result{RequeueAfter: inventoryPollInterval}, nil
		}
		status := inv.Status
		// Update keeps the resourceVersion of the read that selected the hosts.
		// RetryOnConflict rebuilds the entire plan from a fresh read.
		if err := r.Update(ctx, inv); err != nil {
			return ctrl.Result{}, err
		}
		inv.Status = status
	}
	if writeStatus {
		if !reflect.DeepEqual(before.Status, inv.Status) {
			if err := r.Status().Update(ctx, inv); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	// Persist the guard before creating a host-check Playbook.
	if writeStatus {
		if err := r.markInventoryMove(ctx, inv, len(checks) != 0 || pending || len(inventoryMoveBlockers(inv, playbooks)) != 0); err != nil {
			return ctrl.Result{}, err
		}
	}
	for _, check := range checks {
		if err := r.dispatchHostCheck(ctx, scope, check); err != nil {
			return ctrl.Result{}, err
		}
	}
	if writeStatus && (waiting || paused || retiring) {
		return ctrl.Result{RequeueAfter: inventoryPollInterval}, nil
	}

	return ctrl.Result{}, nil
}

func (r *InventoryReconciler) listHostCheckPlaybooks(ctx context.Context, inv *kkcorev1.Inventory) ([]kkcorev1.Playbook, error) {
	list := &kkcorev1.PlaybookList{}
	if err := r.reader().List(ctx, list, ctrlclient.InNamespace(inv.Namespace)); err != nil {
		return nil, errors.Wrap(err, "list Inventory Playbooks")
	}
	var owned []kkcorev1.Playbook
	for _, pb := range list.Items {
		if ownerref.HasControllerOwner(&pb, inv) && pb.Spec.Playbook == _const.CAPKKPlaybookHostCheck &&
			(kkcorev1.SourceOf(&pb) == kkcorev1.SourceCapkk ||
				kkcorev1.SourceOf(&pb) == "" && pb.Spec.Project.Addr == _const.CAPKKProjectdir) {
			owned = append(owned, pb)
		}
	}

	return owned, nil
}

func (r *InventoryReconciler) deleteOwnedObject(ctx context.Context, owner, obj ctrlclient.Object) error {
	if !ownerref.HasControllerOwner(obj, owner) || obj.GetUID() == "" {
		return errors.Errorf("cannot delete %s without verification of its owner and UID", ctrlclient.ObjectKeyFromObject(obj))
	}
	uid, version := obj.GetUID(), obj.GetResourceVersion()
	err := r.Delete(ctx, obj, ctrlclient.Preconditions{UID: &uid, ResourceVersion: &version})

	return ctrlclient.IgnoreNotFound(err)
}

func getInventoryObject(ctx context.Context, reader ctrlclient.Reader, key ctrlclient.ObjectKey, obj ctrlclient.Object) (bool, error) {
	err := reader.Get(ctx, key, obj)
	if apierrors.IsNotFound(err) {
		return false, nil
	}

	return err == nil, err
}
