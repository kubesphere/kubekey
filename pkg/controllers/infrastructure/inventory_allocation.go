package infrastructure

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
	clusterannotations "sigs.k8s.io/cluster-api/util/annotations"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

type inventoryMachine struct {
	machine *clusterv1beta1.Machine
	infra   *capkkinfrav1beta1.KKMachine
}

type inventoryMachines struct {
	requests []inventoryMachine
	machines map[string]*clusterv1beta1.Machine
	infra    map[string]*capkkinfrav1beta1.KKMachine
	// A Machine naming this Cluster whose owner has not been established can
	// neither request a host nor serve as proof that the Cluster has exited.
	unverified bool
}

func machineRefMatches(machine *clusterv1beta1.Machine, infra *capkkinfrav1beta1.KKMachine) bool {
	return ownerref.HasControllerOwner(infra, machine) &&
		matchesInventoryRef(&machine.Spec.InfrastructureRef, machine.Namespace, infra, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKMachine")
}

func hasRecordedMachine(inv *kkcorev1.Inventory, obj ctrlclient.Object) bool {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil || spec == nil || obj.GetUID() == "" || obj.GetNamespace() != inv.Namespace {
		return false
	}
	for _, b := range spec.Bindings {
		switch obj.(type) {
		case *clusterv1beta1.Machine:
			if b.MachineName == obj.GetName() && b.MachineUID == obj.GetUID() {
				return true
			}
		case *capkkinfrav1beta1.KKMachine:
			if b.KKMachineName == obj.GetName() && b.KKMachineUID == obj.GetUID() {
				return true
			}
		}
	}
	return false
}

func ownedByInventoryCluster(obj ctrlclient.Object, scope *clusterScope) bool {
	return slices.ContainsFunc(obj.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
		return ownerref.MatchesOwnerRef(ref, scope.Cluster)
	})
}

func (r *InventoryReconciler) machineInCluster(ctx context.Context, scope *clusterScope, machine *clusterv1beta1.Machine) (bool, error) {
	if machine.Namespace != scope.Namespace || machine.Spec.ClusterName != scope.Name || machine.UID == "" {
		return false, nil
	}
	if ownedByInventoryCluster(machine, scope) {
		return true, nil
	}
	owner := metav1.GetControllerOfNoCopy(machine)
	if owner == nil {
		return false, nil
	}
	if ownerKind(*owner, clusterv1beta1.GroupVersion.Group, "MachineSet") {
		set := &clusterv1beta1.MachineSet{}
		found, err := getInventoryObject(ctx, r.reader(), ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: owner.Name}, set)
		if err != nil || !found {
			return false, err
		}
		if !ownerref.MatchesOwnerRef(*owner, set) || set.Spec.ClusterName != scope.Name {
			return false, nil
		}
		if ownedByInventoryCluster(set, scope) {
			return true, nil
		}
		parent := metav1.GetControllerOfNoCopy(set)
		if parent == nil || !ownerKind(*parent, clusterv1beta1.GroupVersion.Group, "MachineDeployment") {
			return false, nil
		}
		deploy := &clusterv1beta1.MachineDeployment{}
		found, err = getInventoryObject(ctx, r.reader(), ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: parent.Name}, deploy)
		if err != nil || !found {
			return false, err
		}

		return ownerref.MatchesOwnerRef(*parent, deploy) && deploy.Spec.ClusterName == scope.Name &&
			ownedByInventoryCluster(deploy, scope), nil
	}

	ref := scope.Cluster.Spec.ControlPlaneRef
	if ref == nil || ref.Name != owner.Name || (ref.Namespace != "" && ref.Namespace != scope.Namespace) ||
		!ownerKind(*owner, ref.GroupVersionKind().Group, ref.Kind) {
		return false, nil
	}
	cp := &unstructured.Unstructured{}
	cp.SetGroupVersionKind(ref.GroupVersionKind())
	found, err := getInventoryObject(ctx, r.reader(), ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: owner.Name}, cp)
	if err != nil || !found {
		return false, err
	}

	return ownerref.MatchesOwnerRef(*owner, cp) && ownedByInventoryCluster(cp, scope) &&
		(ref.UID == "" || ref.UID == cp.GetUID()), nil
}

func (r *InventoryReconciler) listInventoryMachines(ctx context.Context, scope *clusterScope) (inventoryMachines, error) {
	machines := &clusterv1beta1.MachineList{}
	if err := r.reader().List(ctx, machines, ctrlclient.InNamespace(scope.Namespace)); err != nil {
		return inventoryMachines{}, errors.Wrap(err, "list Machines for Inventory")
	}
	infra := &capkkinfrav1beta1.KKMachineList{}
	if err := r.reader().List(ctx, infra, ctrlclient.InNamespace(scope.Namespace)); err != nil {
		return inventoryMachines{}, errors.Wrap(err, "list KKMachines for Inventory")
	}

	found := inventoryMachines{
		machines: make(map[string]*clusterv1beta1.Machine),
		infra:    make(map[string]*capkkinfrav1beta1.KKMachine),
	}
	byName := make(map[string]*capkkinfrav1beta1.KKMachine, len(infra.Items))
	machineUIDs := make(map[types.UID]bool, len(machines.Items))
	for _, machine := range machines.Items {
		machineUIDs[machine.UID] = true
	}
	for i := range infra.Items {
		kkm := &infra.Items[i]
		byName[kkm.Name] = kkm
		// CleanupInfo and persisted bindings keep an identity after the owner exits.
		info := kkm.Spec.CleanupInfo
		if hasRecordedMachine(scope.Inventory, kkm) ||
			info != nil && info.ClusterUID == scope.Cluster.UID && info.ClusterName == scope.Name ||
			ownedByInventoryCluster(kkm, scope) ||
			slices.ContainsFunc(kkm.OwnerReferences, func(ref metav1.OwnerReference) bool {
				return ownerref.MatchesOwnerRef(ref, scope.KKCluster)
			}) {
			found.infra[kkm.Name] = kkm
		} else if ref := metav1.GetControllerOfNoCopy(kkm); ref != nil &&
			ownerKind(*ref, clusterv1beta1.GroupVersion.Group, "Machine") && !machineUIDs[ref.UID] &&
			kkm.Labels[clusterv1beta1.ClusterNameLabel] == scope.Name {
			found.unverified = true
		}
	}

	for i := range machines.Items {
		machine := &machines.Items[i]
		belongs, err := r.machineInCluster(ctx, scope, machine)
		if err != nil {
			return inventoryMachines{}, errors.Wrapf(err, "verify Machine %q ownership", machine.Name)
		}
		if belongs || hasRecordedMachine(scope.Inventory, machine) {
			found.machines[machine.Name] = machine
		} else if machine.Spec.ClusterName == scope.Name && !hasOtherClusterOwner(machine, scope) {
			found.unverified = true
		}
		kkm := byName[machine.Spec.InfrastructureRef.Name]
		if !belongs || kkm == nil {
			continue
		}
		if machineRefMatches(machine, kkm) {
			found.infra[kkm.Name] = kkm
			found.requests = append(found.requests, inventoryMachine{machine, kkm})
		} else if matchesInventoryRef(&machine.Spec.InfrastructureRef, scope.Namespace, kkm, capkkinfrav1beta1.SchemeGroupVersion.Group, "KKMachine") {
			found.unverified = true
		}
	}
	slices.SortFunc(found.requests, func(a, b inventoryMachine) int {
		return cmp.Or(a.machine.CreationTimestamp.Compare(b.machine.CreationTimestamp.Time), strings.Compare(a.machine.Name, b.machine.Name))
	})

	return found, nil
}

func hasOtherClusterOwner(machine *clusterv1beta1.Machine, scope *clusterScope) bool {
	return slices.ContainsFunc(machine.OwnerReferences, func(ref metav1.OwnerReference) bool {
		return ownerKind(ref, clusterv1beta1.GroupVersion.Group, "Cluster") && !ownerref.MatchesOwnerRef(ref, scope.Cluster)
	})
}

func inventoryMachineRoles(req inventoryMachine) []string {
	_, controlPlane := req.machine.Labels[clusterv1beta1.MachineControlPlaneLabel]
	roles := slices.Clone(req.infra.Spec.Roles)
	if controlPlane {
		roles = append(roles, "control-plane")
	} else {
		roles = append(slices.DeleteFunc(roles, func(role string) bool { return role == "control-plane" }), "worker")
	}
	slices.Sort(roles)

	return slices.Compact(roles)
}

func inventoryID(fields ...string) string {
	// A JSON tuple avoids ambiguous joins for externally supplied identity fields.
	data, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func makeInventoryBinding(scope *clusterScope, req inventoryMachine, name string, target hostTarget) capkkinfrav1beta1.InventoryHostBinding {
	now := metav1.Now()
	return capkkinfrav1beta1.InventoryHostBinding{
		BindingID: inventoryID(string(scope.Inventory.UID), string(req.machine.UID), string(req.infra.UID), name),
		HostName:  name, TargetAddress: target.address, EffectivePort: target.port,
		MachineName: req.machine.Name, MachineUID: req.machine.UID,
		KKMachineName: req.infra.Name, KKMachineUID: req.infra.UID,
		Roles: inventoryMachineRoles(req), State: capkkinfrav1beta1.InventoryHostBindingReserved,
		ProviderID: *_const.Host2ProviderID(scope.Name, name), UpdatedAt: &now,
	}
}

func bindingOccupies(b capkkinfrav1beta1.InventoryHostBinding) bool {
	// Treat unrecognized states as occupied. An explicit Available record must
	// have no outstanding retirement obligations.
	return b.State != capkkinfrav1beta1.InventoryHostBindingAvailable || b.HandoverAudit != nil ||
		b.Quarantine != nil || len(b.PendingRevocations) > 0
}

func (r *InventoryReconciler) allocateInventoryHosts(scope *clusterScope, machines inventoryMachines, hosts map[string]*inventoryHost, legacy []LegacyBindingClaim) {
	inv := scope.Inventory
	status := scope.inventoryStatus
	bound := make(map[types.UID]bool)
	for _, b := range scope.inventorySpec.Bindings {
		if bindingOccupies(b) {
			bound[b.MachineUID], bound[b.KKMachineUID] = true, true
		}
	}
	var available []string
	var required []string
	checkGroup := scope.KKCluster.Spec.HostCheckGroup
	checkAll := checkGroup == "" || checkGroup == _const.VariableGroupsAll || checkGroup == _const.VariableUnGrouped
	if !checkAll {
		required = kkcorev1.GetHostsFromGroup(inv, checkGroup, map[string]struct{}{}, map[string]struct{}{})
	}
	failed, requiredFailed, pending, passed, drift := false, false, false, false, false
	for _, name := range slices.Sorted(maps.Keys(hosts)) {
		h := hosts[name].status
		b, exists := scope.inventorySpec.Bindings[name]
		status.Hosts[name] = h
		drift = drift || h.IdentityMismatch
		switch {
		case h.FailureReason != "":
			failed = true
			requiredFailed = requiredFailed || checkAll || slices.Contains(required, name)
		case h.CheckedAt == nil:
			pending = true
		case h.Reachable:
			passed = true
			if !exists || !bindingOccupies(b) {
				available = append(available, name)
			}
		}
	}

	status.CapacityShortage = nil
	blocked := requiredFailed && !scope.KKCluster.Spec.Tolerate
	for _, req := range machines.requests {
		if bound[req.machine.UID] || bound[req.infra.UID] || req.infra.Spec.ProviderID != nil ||
			!req.machine.DeletionTimestamp.IsZero() || !req.infra.DeletionTimestamp.IsZero() ||
			clusterannotations.IsPaused(scope.Cluster, req.machine) || clusterannotations.IsPaused(scope.Cluster, req.infra) {
			continue
		}
		if blocked || len(available) == 0 {
			status.CapacityShortage = append(status.CapacityShortage, req.machine.Name)
			continue
		}
		name := available[0]
		available = available[1:]
		scope.inventorySpec.Bindings[name] = makeInventoryBinding(scope, req, name, hosts[name].target)
		bound[req.machine.UID], bound[req.infra.UID] = true, true
	}

	reason, message := "", ""
	switch {
	case blocked:
		reason, message = "HostCheckFailed", "At least one required Inventory host failed its current check."
	case drift:
		reason, message = "BoundHostChanged", "An occupied host must retain its recorded address and port."
	case slices.ContainsFunc(legacy, func(claim LegacyBindingClaim) bool { return claim.Reason != "" }):
		reason, message = "LegacyClaimConflict", "One or more legacy provider IDs require review."
	case len(status.CapacityShortage) > 0:
		reason, message = "InsufficientCapacity", "Waiting for checked hosts for "+strings.Join(status.CapacityShortage, ", ")+"."
	}
	setInventoryBlocked(scope, reason, message)
	inv.Status.Ready = passed && !blocked
	switch {
	case blocked:
		inv.Status.Phase = kkcorev1.InventoryPhaseFailed
	case passed:
		inv.Status.Phase = kkcorev1.InventoryPhaseSucceeded
	case pending:
		inv.Status.Phase = kkcorev1.InventoryPhaseRunning
	case failed:
		inv.Status.Phase = kkcorev1.InventoryPhaseFailed
	default:
		inv.Status.Phase = kkcorev1.InventoryPhasePending
	}
}

// Recheck new claimants after reading host checks and workload Nodes. These
// reads do not replace the Inventory resourceVersion condition on the write.
func (r *InventoryReconciler) verifyInventoryClaims(ctx context.Context, current *clusterScope, before *kkcorev1.Inventory) (bool, error) {
	inv := current.Inventory
	if current.inventorySpec == nil {
		return true, nil
	}
	var previous map[string]capkkinfrav1beta1.InventoryHostBinding
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(before)
	if err != nil {
		return false, err
	}
	if spec != nil {
		previous = spec.Bindings
	}
	var hosts map[string]*inventoryHost
	for name, b := range current.inventorySpec.Bindings {
		if b.State != capkkinfrav1beta1.InventoryHostBindingReserved || previous[name].BindingID == b.BindingID {
			continue
		}
		if hosts == nil {
			snapshot := *current
			snapshot.Inventory = before.DeepCopy()
			snapshot.inventorySpec = spec
			snapshot.inventoryStatus, err = capkkinfrav1beta1.GetInventoryCAPKKStatus(before)
			if err != nil {
				return false, err
			}
			hosts, err = r.inventoryHostChecks(ctx, &snapshot)
			if err != nil {
				return false, err
			}
		}
		h := hosts[name]
		opts, err := inventoryConnectorOptions(inv, name)
		if err != nil {
			return false, err
		}
		target, err := readInventoryTarget(name, opts)
		if err != nil {
			return false, err
		}
		if target != (hostTarget{b.TargetAddress, b.EffectivePort}) ||
			h == nil || h.status.ConfigDigest == "" || h.status.ConfigDigest != current.inventoryStatus.Hosts[name].ConfigDigest ||
			h.target != (hostTarget{b.TargetAddress, b.EffectivePort}) {
			return false, nil
		}
		machine, infra := &clusterv1beta1.Machine{}, &capkkinfrav1beta1.KKMachine{}
		found, err := getInventoryObject(ctx, r.reader(), ctrlclient.ObjectKey{Namespace: inv.Namespace, Name: b.MachineName}, machine)
		if err != nil || !found {
			return false, err
		}
		found, err = getInventoryObject(ctx, r.reader(), ctrlclient.ObjectKey{Namespace: inv.Namespace, Name: b.KKMachineName}, infra)
		if err != nil || !found {
			return false, err
		}
		if machine.UID != b.MachineUID || infra.UID != b.KKMachineUID || infra.Spec.ProviderID != nil ||
			!machine.DeletionTimestamp.IsZero() || !infra.DeletionTimestamp.IsZero() ||
			clusterannotations.IsPaused(current.Cluster, machine) || clusterannotations.IsPaused(current.Cluster, infra) ||
			!machineRefMatches(machine, infra) || !slices.Equal(b.Roles, inventoryMachineRoles(inventoryMachine{machine, infra})) {
			return false, nil
		}
		belongs, err := r.machineInCluster(ctx, current, machine)
		if err != nil || !belongs {
			return false, err
		}
	}
	return true, nil
}

func setInventoryBlocked(scope *clusterScope, reason, message string) {
	inv := scope.Inventory
	scope.inventoryStatus.BlockedReason = reason
	if reason == "" {
		meta.RemoveStatusCondition(&inv.Status.Conditions, "CAPKKAllocationBlocked")
		return
	}
	meta.SetStatusCondition(&inv.Status.Conditions, metav1.Condition{
		Type: "CAPKKAllocationBlocked", Status: metav1.ConditionTrue, Reason: reason,
		Message: message, ObservedGeneration: inv.Generation,
	})
}
