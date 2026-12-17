package infrastructure

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/secret"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

const neverProvisionedOperation = "never-provisioned"

// WorkloadNodeReader observes workload Node identity for Inventory retirement.
type WorkloadNodeReader interface {
	ListNodes(ctx context.Context) ([]corev1.Node, error)
	GetNode(ctx context.Context, name string) (*corev1.Node, error)
}

type workloadNodes struct{ nodes typedcorev1.NodeInterface }

func (r workloadNodes) ListNodes(ctx context.Context) ([]corev1.Node, error) {
	list, err := r.nodes.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

func (r workloadNodes) GetNode(ctx context.Context, name string) (*corev1.Node, error) {
	return r.nodes.Get(ctx, name, metav1.GetOptions{})
}

func (r *InventoryReconciler) workloadNodeReader(ctx context.Context, scope *clusterScope) (WorkloadNodeReader, error) {
	if r.NodeReader != nil {
		return r.NodeReader, nil
	}
	creds := &corev1.Secret{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKey{
		Namespace: scope.Namespace, Name: secret.Name(scope.Name, secret.Kubeconfig),
	}, creds); err != nil {
		return nil, errors.Wrap(err, "get workload kubeconfig Secret")
	}
	if !ownedByInventoryCluster(creds, scope) {
		// CAPI also allows the control-plane provider to own the kubeconfig.
		ref := scope.Cluster.Spec.ControlPlaneRef
		if ref == nil || (ref.Namespace != "" && ref.Namespace != scope.Namespace) {
			return nil, errors.New("workload kubeconfig does not belong to the Cluster")
		}
		cp := &unstructured.Unstructured{}
		cp.SetGroupVersionKind(ref.GroupVersionKind())
		if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: ref.Name}, cp); err != nil {
			return nil, errors.Wrap(err, "verify workload kubeconfig owner")
		}
		if !ownedByInventoryCluster(cp, scope) || !ownerref.HasControllerOwner(creds, cp) ||
			(ref.UID != "" && ref.UID != cp.GetUID()) {
			return nil, errors.New("workload kubeconfig does not belong to the Cluster's control plane")
		}
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(creds.Data[secret.KubeconfigDataName])
	if err != nil {
		return nil, errors.New("invalid workload kubeconfig")
	}
	cfg.Timeout = 5 * time.Second
	client, err := typedcorev1.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("failed to construct workload Node reader")
	}
	return workloadNodes{nodes: client.Nodes()}, nil
}

func (r *InventoryReconciler) observeInventoryBindings(ctx context.Context, scope *clusterScope, machines inventoryMachines, hosts map[string]*inventoryHost, active bool) bool {
	var nodes WorkloadNodeReader
	var nodeErr error
	readNodes := func() bool {
		if nodes == nil && nodeErr == nil {
			nodes, nodeErr = r.workloadNodeReader(ctx, scope)
		}
		return nodes != nil && nodeErr == nil
	}
	waiting := false
	for _, name := range slices.Sorted(maps.Keys(scope.inventorySpec.Bindings)) {
		b := scope.inventorySpec.Bindings[name]
		if !bindingOccupies(b) {
			continue
		}
		kkm := machines.infra[b.KKMachineName]
		machine := machines.machines[b.MachineName]
		if kkm != nil && kkm.UID == b.KKMachineUID {
			if machine != nil && machine.UID != b.MachineUID {
				machine = nil
			}
			b = observeMachineOperation(b, machine, kkm)
		}
		if active && b.State == capkkinfrav1beta1.InventoryHostBindingReady && b.ObservedNodeUID == "" && machine != nil &&
			machine.UID == b.MachineUID && !machine.CreationTimestamp.IsZero() && readNodes() {
			nodeName := b.HostName
			if ref := machine.Status.NodeRef; ref != nil && ref.Name != "" {
				nodeName = ref.Name
			}
			node, err := nodes.GetNode(ctx, nodeName)
			if err == nil && node != nil && node.UID != "" && node.Spec.ProviderID == b.ProviderID &&
				!node.CreationTimestamp.Before(&machine.CreationTimestamp) {
				b.ObservedNodeName, b.ObservedNodeUID = node.Name, node.UID
			} else {
				waiting = true
			}
		}
		if active && b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming && b.HandoverAudit == nil {
			h := hosts[name]
			if h != nil && !h.status.IdentityMismatch && cleanupVerified(b) && len(b.PendingRevocations) == 0 &&
				r.oldMachinesExited(ctx, scope, b) && readNodes() {
				gone, conflict := workloadNodeExited(ctx, nodes, b)
				if conflict != "" {
					b = quarantineBinding(b, "IdentityConflict", conflict)
					h.fail("IdentityConflict", conflict, true)
				} else {
					h.recheck = gone
				}
			}
			waiting = true
		}
		scope.inventorySpec.Bindings[name] = b
	}
	return waiting
}

func observeMachineOperation(b capkkinfrav1beta1.InventoryHostBinding, machine *clusterv1beta1.Machine, kkm *capkkinfrav1beta1.KKMachine) capkkinfrav1beta1.InventoryHostBinding {
	if b.HandoverAudit != nil || ambiguousLegacyBinding(b) {
		return b
	}
	op := kkm.Spec.Operation
	if op != nil && op.BindingID != b.BindingID {
		return quarantineBinding(b, "IdentityConflict", "KKMachine operation refers to a different binding.")
	}
	if b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming {
		return b
	}
	if !kkm.DeletionTimestamp.IsZero() && b.State == capkkinfrav1beta1.InventoryHostBindingReserved &&
		op == nil && b.ProvisionedAt == nil && b.ObservedNodeUID == "" && b.ObservedNodeName == "" &&
		!kkm.Status.Ready && (kkm.Status.Initialization == nil || !kkm.Status.Initialization.Provisioned) &&
		kkm.Annotations[capkkinfrav1beta1.AddNodePlaybookAnnotation] == "" &&
		(machine == nil || machine.Status.NodeRef == nil) && len(b.PendingRevocations) == 0 {
		now := metav1.Now()
		b.CleanupEvidence = &capkkinfrav1beta1.HostCleanupEvidence{BindingID: b.BindingID, OperationID: neverProvisionedOperation, VerifiedAt: now}
		b.State, b.UpdatedAt = capkkinfrav1beta1.InventoryHostBindingReclaiming, &now
		return b
	}
	if op == nil || op.OperationID == "" || op.Attempt < 1 {
		return b
	}
	verified := !op.LastVerifiedAt.IsZero() && op.FailureReason == ""
	var state capkkinfrav1beta1.InventoryHostBindingState
	switch op.Action {
	case capkkinfrav1beta1.KKMachineOperationActionCleanup:
		if kkm.DeletionTimestamp.IsZero() {
			return b
		}
		switch {
		case verified:
			b.CleanupEvidence = &capkkinfrav1beta1.HostCleanupEvidence{
				BindingID: b.BindingID, OperationID: op.OperationID, Attempt: op.Attempt,
				PlaybookName: op.PlaybookName, PlaybookUID: op.PlaybookUID, VerifiedAt: *op.LastVerifiedAt,
			}
			state = capkkinfrav1beta1.InventoryHostBindingReclaiming
		case op.FailureReason != "":
			return quarantineBinding(b, "CleanupFailed", "KKMachine reported an unverified cleanup attempt.")
		case b.State != capkkinfrav1beta1.InventoryHostBindingQuarantined:
			state = capkkinfrav1beta1.InventoryHostBindingCleaning
		}
	case capkkinfrav1beta1.KKMachineOperationActionProvision:
		if b.State == capkkinfrav1beta1.InventoryHostBindingReserved && !kkm.DeletionTimestamp.IsZero() && op.FailureReason == "" {
			// The operation record exists, so the reservation must remain held.
			state = capkkinfrav1beta1.InventoryHostBindingProvisioning
		} else if verified && b.State != capkkinfrav1beta1.InventoryHostBindingCleaning && b.State != capkkinfrav1beta1.InventoryHostBindingQuarantined {
			b.ProvisionedAt = op.LastVerifiedAt.DeepCopy()
			state = capkkinfrav1beta1.InventoryHostBindingReady
		} else if b.State == capkkinfrav1beta1.InventoryHostBindingReserved {
			state = capkkinfrav1beta1.InventoryHostBindingProvisioning
		}
	}
	if state == capkkinfrav1beta1.InventoryHostBindingReclaiming && machine != nil && machine.Status.NodeRef != nil && b.ObservedNodeName == "" {
		b.ObservedNodeName = machine.Status.NodeRef.Name
	}
	if state != "" && state != b.State {
		now := metav1.Now()
		b.State, b.UpdatedAt, b.Quarantine = state, &now, nil
	}
	return b
}

func ambiguousLegacyBinding(b capkkinfrav1beta1.InventoryHostBinding) bool {
	if b.Quarantine == nil {
		return false
	}
	switch b.Quarantine.Reason {
	case "DuplicateHostClaim", "ConflictingBinding", "MissingHostAddress", "DuplicateTarget", "DuplicateHostName", "InvalidProviderID":
		return true
	default:
		return false
	}
}

func cleanupVerified(b capkkinfrav1beta1.InventoryHostBinding) bool {
	e := b.CleanupEvidence
	if ambiguousLegacyBinding(b) || e == nil || b.BindingID == "" || e.BindingID != b.BindingID || e.OperationID == "" || e.VerifiedAt.IsZero() {
		return false
	}
	if e.OperationID == neverProvisionedOperation {
		return e.Attempt == 0 && b.ProvisionedAt == nil && b.ObservedNodeName == "" && b.ObservedNodeUID == ""
	}
	return e.Attempt > 0
}

func handoverVerified(b capkkinfrav1beta1.InventoryHostBinding) bool {
	audit := b.HandoverAudit
	return audit != nil && strings.TrimSpace(audit.AuditRef) != "" && audit.Actor != "" &&
		audit.Reason != "" && !audit.HandedOverAt.IsZero()
}

func quarantineBinding(b capkkinfrav1beta1.InventoryHostBinding, reason, message string) capkkinfrav1beta1.InventoryHostBinding {
	if b.State == capkkinfrav1beta1.InventoryHostBindingQuarantined && b.Quarantine != nil &&
		b.Quarantine.Reason == reason && b.Quarantine.Message == message {
		return b
	}
	now := metav1.Now()
	b.State, b.UpdatedAt = capkkinfrav1beta1.InventoryHostBindingQuarantined, &now
	b.Quarantine = &capkkinfrav1beta1.HostQuarantineRecord{
		Reason: reason, Message: message, QuarantinedAt: now, VerificationPending: true,
	}
	return b
}

func (r *InventoryReconciler) oldMachinesExited(ctx context.Context, scope *clusterScope, b capkkinfrav1beta1.InventoryHostBinding) bool {
	if b.MachineName == "" || b.MachineUID == "" || b.KKMachineName == "" || b.KKMachineUID == "" {
		return false
	}
	for _, old := range []struct {
		name string
		uid  types.UID
		obj  ctrlclient.Object
	}{
		{b.MachineName, b.MachineUID, &clusterv1beta1.Machine{}},
		{b.KKMachineName, b.KKMachineUID, &capkkinfrav1beta1.KKMachine{}},
	} {
		exists, err := getInventoryObject(ctx, r.reader(), ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: old.name}, old.obj)
		if err != nil || exists && old.obj.GetUID() == old.uid {
			return false
		}
	}
	return true
}

func workloadNodeExited(ctx context.Context, reader WorkloadNodeReader, b capkkinfrav1beta1.InventoryHostBinding) (bool, string) {
	names := []string{b.HostName}
	if b.ObservedNodeName != "" && b.ObservedNodeName != b.HostName {
		names = append(names, b.ObservedNodeName)
	}
	var present bool
	inspect := func(node *corev1.Node) string {
		if slices.Contains(names, node.Name) {
			present = true
			differentUID := b.ObservedNodeUID != "" && b.ObservedNodeUID != node.UID
			differentProvider := node.Spec.ProviderID != "" && node.Spec.ProviderID != b.ProviderID
			newerNode := b.ObservedNodeUID == "" && b.CleanupEvidence != nil &&
				!node.CreationTimestamp.IsZero() && node.CreationTimestamp.After(b.CleanupEvidence.VerifiedAt.Time)
			if differentUID || differentProvider || newerNode {
				return fmt.Sprintf("Node %s conflicts with the retired host's identity.", node.Name)
			}
		} else if b.ProviderID != "" && node.Spec.ProviderID == b.ProviderID {
			return fmt.Sprintf("Node %s owns the retired binding's providerID.", node.Name)
		}
		return ""
	}

	for _, name := range names {
		node, err := reader.GetNode(ctx, name)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil || node == nil {
			return false, ""
		}
		if conflict := inspect(node); conflict != "" {
			return false, conflict
		}
	}
	nodes, err := reader.ListNodes(ctx)
	if err != nil {
		return false, ""
	}
	for i := range nodes {
		if conflict := inspect(&nodes[i]); conflict != "" {
			return false, conflict
		}
	}
	return !present, ""
}

func (r *InventoryReconciler) reconcileDelete(ctx context.Context, scope *clusterScope, machines inventoryMachines, playbooks []kkcorev1.Playbook) (bool, error) {
	inv := scope.Inventory
	fullTeardown := !inv.DeletionTimestamp.IsZero() && !scope.Cluster.DeletionTimestamp.IsZero() &&
		scope.inventorySpec != nil && scope.inventorySpec.ClusterUID == scope.Cluster.UID
	reason, message := "", ""
	if len(machines.machines) != 0 || len(machines.infra) != 0 || machines.unverified {
		reason, message = "MachinesRemaining", "Waiting for this Cluster's Machine and KKMachine objects to exit."
	}
	for _, name := range slices.Sorted(maps.Keys(scope.inventorySpec.Bindings)) {
		b := scope.inventorySpec.Bindings[name]
		if !bindingOccupies(b) {
			continue
		}
		if !fullTeardown {
			reason, message = "InventoryInUse", "Inventory still holds one or more host bindings."
			break
		}
		if !r.oldMachinesExited(ctx, scope, b) {
			reason, message = "MachinesRemaining", "Waiting to verify that all recorded Machine and KKMachine objects have exited."
			continue
		}
		if !cleanupVerified(b) && !handoverVerified(b) {
			if b.State != capkkinfrav1beta1.InventoryHostBindingQuarantined {
				scope.inventorySpec.Bindings[name] = quarantineBinding(b, "CleanupUnconfirmed", "The old machines exited without verified local cleanup.")
			}
			reason, message = "CleanupUnconfirmed", "Waiting for verified cleanup or independent handover evidence."
		} else if len(b.PendingRevocations) != 0 {
			reason, message = "RevocationsPending", "Waiting for temporary access to be revoked."
		}
	}
	waiting := false
	for i := range playbooks {
		pb := &playbooks[i]
		if ownedInventoryCheck(pb, inv) {
			if controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer) {
				waiting = true
				continue
			}
		} else if kkcorev1.SourceOf(pb) == "" {
			busy, err := r.retireLegacyHostCheck(ctx, pb)
			if err != nil {
				return true, err
			}
			if busy {
				waiting = true
				continue
			}
		} else {
			waiting = true
			continue
		}
		waiting = true
		if err := r.deleteOwnedObject(ctx, inv, pb); err != nil {
			return true, err
		}
	}
	if waiting && reason == "" {
		reason, message = "HostChecksRemaining", "Waiting for Inventory host check resources to exit."
	}
	setInventoryBlocked(scope, reason, message)
	if reason == "" {
		controllerutil.RemoveFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer)
	}
	return waiting || reason != "", nil
}

// LegacyBindingClaim is a precheck result for one existing provider ID.
type LegacyBindingClaim struct {
	MachineName   string
	KKMachineName string
	ProviderID    string
	HostName      string
	Reason        string
}

// PrecheckAndBackfillBindings reports existing providerID mappings. With apply
// set, it persists verified mappings and holds ambiguous targets in quarantine.
func (r *InventoryReconciler) PrecheckAndBackfillBindings(ctx context.Context, key ctrlclient.ObjectKey, apply bool) ([]LegacyBindingClaim, error) {
	var claims []LegacyBindingClaim
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		inv := &kkcorev1.Inventory{}
		if err := r.reader().Get(ctx, key, inv); err != nil {
			return err
		}
		original := inv.DeepCopy()
		scope, err := r.inventoryScope(ctx, inv)
		if err != nil || scope == nil {
			return err
		}
		machines, err := r.listInventoryMachines(ctx, scope)
		if err != nil {
			return err
		}
		hosts, err := r.inventoryHostChecks(ctx, scope)
		if err != nil {
			return err
		}
		write := apply && !scope.isPaused() && inv.DeletionTimestamp.IsZero() &&
			scope.Cluster.DeletionTimestamp.IsZero() && scope.KKCluster.DeletionTimestamp.IsZero()
		claims = backfillBindings(scope, machines, hosts, write)
		if !write || len(claims) == 0 {
			return nil
		}
		syncInventoryGroups(inv, scope.inventorySpec, hosts)
		if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(inv, scope.inventorySpec); err != nil {
			return err
		}
		if reflect.DeepEqual(original.Spec, inv.Spec) && reflect.DeepEqual(original.Annotations, inv.Annotations) && controllerutil.ContainsFinalizer(original, capkkinfrav1beta1.InventoryCAPKKFinalizer) {
			return nil
		}
		controllerutil.AddFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer)
		return r.Update(ctx, inv)
	})
	return claims, err
}

func backfillBindings(scope *clusterScope, machines inventoryMachines, hosts map[string]*inventoryHost, apply bool) []LegacyBindingClaim {
	var bindings map[string]capkkinfrav1beta1.InventoryHostBinding
	if scope.inventorySpec != nil {
		bindings = scope.inventorySpec.Bindings
	}
	var claims []LegacyBindingClaim
	var requests []inventoryMachine
	names := make(map[string]int)
	prefix := "kk://" + scope.Name + "/"
	for _, req := range machines.requests {
		if req.infra.Spec.ProviderID == nil {
			continue
		}
		id := *req.infra.Spec.ProviderID
		host, valid := strings.CutPrefix(id, prefix)
		claim := LegacyBindingClaim{MachineName: req.machine.Name, KKMachineName: req.infra.Name, ProviderID: id, HostName: host}
		h := hosts[host]
		switch {
		case !valid || host == "" || strings.Contains(host, "/"):
			claim.HostName, claim.Reason = "", "InvalidProviderID"
		case h == nil || h.target.address == "" || h.status.IdentityMismatch:
			claim.Reason = "MissingHostAddress"
		case h.status.FailureReason == "DuplicateTarget" || h.status.FailureReason == "DuplicateHostName":
			claim.Reason = h.status.FailureReason
		}
		if claim.HostName != "" {
			names[claim.HostName]++
		}
		claims, requests = append(claims, claim), append(requests, req)
	}
	for i := range claims {
		claim, req := &claims[i], requests[i]
		name := claim.HostName
		if names[name] > 1 {
			claim.Reason = "DuplicateHostClaim"
		}
		if name == "" {
			name = "legacy-" + inventoryID(string(req.infra.UID))
		}
		recordedName := ""
		for _, key := range slices.Sorted(maps.Keys(bindings)) {
			b := bindings[key]
			if bindingOccupies(b) && (b.KKMachineUID == req.infra.UID || b.MachineUID == req.machine.UID) {
				recordedName = key
				if key != name || b.KKMachineUID != req.infra.UID || b.MachineUID != req.machine.UID || b.ProviderID != claim.ProviderID {
					claim.Reason = "ConflictingBinding"
				}
				break
			}
		}
		if b, exists := bindings[name]; exists && bindingOccupies(b) && name != recordedName && claim.Reason == "" {
			claim.Reason = "ConflictingBinding"
		}
		if !apply {
			continue
		}
		if scope.inventorySpec == nil {
			scope.inventorySpec = &capkkinfrav1beta1.InventoryCAPKKSpec{ClusterUID: scope.Cluster.UID}
		}
		if bindings == nil {
			bindings = make(map[string]capkkinfrav1beta1.InventoryHostBinding)
			scope.inventorySpec.Bindings = bindings
		}
		if recordedName != "" {
			b := bindings[recordedName]
			// Configuration drift is reported separately and must not destroy
			// retirement evidence or an already committed quarantine.
			if (claim.Reason == "DuplicateHostClaim" || claim.Reason == "ConflictingBinding") &&
				b.State != capkkinfrav1beta1.InventoryHostBindingQuarantined {
				bindings[recordedName] = quarantineBinding(b, claim.Reason, "Legacy provider ID conflicts with another Inventory claim.")
			}
			if name == recordedName || claim.Reason == "" {
				continue
			}
		}
		b, exists := bindings[name]
		if !exists || !bindingOccupies(b) {
			target := hostTarget{port: 22}
			if h := hosts[name]; h != nil {
				target = h.target
			}
			b = makeInventoryBinding(scope, req, name, target)
			b.ProviderID = claim.ProviderID
			b.State = capkkinfrav1beta1.InventoryHostBindingProvisioning
			if req.infra.Status.Ready || (req.infra.Status.Initialization != nil && req.infra.Status.Initialization.Provisioned) {
				b.State = capkkinfrav1beta1.InventoryHostBindingReady
			}
		}
		if claim.Reason != "" && b.State != capkkinfrav1beta1.InventoryHostBindingQuarantined {
			b = quarantineBinding(b, claim.Reason, "Legacy provider ID could not be mapped to a unique Inventory host.")
		}
		bindings[name] = b
	}

	return claims
}
