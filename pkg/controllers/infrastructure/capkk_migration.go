package infrastructure

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

const (
	blockMoveAnnotation = "clusterctl.cluster.x-k8s.io/block-move"
	moveReadyCondition  = "MoveReady"
	moveBlockedReason   = "MoveBlockedByActiveOperations"
	migrationCheckpoint = "infrastructure.cluster.x-k8s.io/migration-checkpoint"
)

type kkConversionWebhook struct{}

func (*kkConversionWebhook) Name() string { return "kkconversion-webhook" }

func (*kkConversionWebhook) SetupWithManager(mgr ctrl.Manager, _ options.ControllerManagerServerOptions) error {
	return errors.Join(
		ctrl.NewWebhookManagedBy(mgr, &capkkinfrav1beta1.KKCluster{}).Complete(),
		ctrl.NewWebhookManagedBy(mgr, &capkkinfrav1beta1.KKMachine{}).Complete(),
		ctrl.NewWebhookManagedBy(mgr, &capkkinfrav1beta1.KKMachineTemplate{}).Complete(),
	)
}

// The source must be paused before exporting the Inventory digest and terminal
// component status. Stage the paused target Cluster and KKCluster first, then
// configure the grant with their new UIDs and the migration principal on the
// destination manager. Copy the approved Inventory with its migration record.
// For retries, use the live Inventory and supply the approved source bindings
// in the grant when the original digest no longer describes the live evidence.
// Stage referenced SSH Secrets independently. After unpausing, only fresh
// reachability checks can run until the controller completes the handover.
type migrationGrant struct {
	inventoryMigrationScope
	TargetClusterName string                                                `json:"targetClusterName"`
	ExpiresAt         *metav1.Time                                          `json:"expiresAt,omitempty"`
	Revoked           bool                                                  `json:"revoked,omitempty"`
	Bindings          map[string]capkkinfrav1beta1.InventoryHostBinding     `json:"bindings,omitempty"`
	Components        map[string]capkkinfrav1beta1.ComponentOperationStatus `json:"components,omitempty"`
}

func migrationGrants() ([]migrationGrant, error) {
	var grants []migrationGrant
	if config := os.Getenv("CAPKK_INVENTORY_MIGRATION_SCOPES"); config != "" {
		if err := json.Unmarshal([]byte(config), &grants); err != nil {
			return nil, errors.Wrap(err, "invalid CAPKK_INVENTORY_MIGRATION_SCOPES")
		}
	}
	return grants, nil
}

func (g migrationGrant) active() bool {
	return !g.Revoked && (g.ExpiresAt == nil || time.Now().Before(g.ExpiresAt.Time))
}

func (g migrationGrant) matchesInventory(inv *kkcorev1.Inventory) bool {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil || spec == nil || spec.Migration == nil {
		return false
	}
	// Admission permits the original cluster UID until the controller commits
	// the mapping. Use the same principal and record checks as the existing webhook.
	next := inv.DeepCopy()
	uid := spec.ClusterUID
	spec.ClusterUID = g.TargetClusterUID
	if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(next, spec); err != nil {
		return false
	}
	return g.active() && g.TargetClusterName != "" && g.TargetKKClusterUID != "" &&
		g.TargetClusterUID != g.Record.SourceClusterUID && g.TargetKKClusterUID != g.Record.SourceKKClusterUID &&
		(uid == g.TargetClusterUID || uid == g.Record.SourceClusterUID) &&
		g.matches(authv1.UserInfo{Username: g.Username, UID: g.UID, Groups: []string{g.Group}}, next) &&
		migrationOwner(inv, g.inventoryMigrationScope, g.TargetKKClusterUID)
}

func (g migrationGrant) target(ctx context.Context, reader client.Reader) (*clusterv1.Cluster, *capkkinfrav1beta1.KKCluster, error) {
	cluster := &clusterv1.Cluster{}
	kk := &capkkinfrav1beta1.KKCluster{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: g.Record.TargetNamespace, Name: g.TargetClusterName}, cluster); err != nil {
		return nil, nil, errors.Wrap(err, "read migration target Cluster")
	}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: g.Record.TargetNamespace, Name: g.TargetKKCluster}, kk); err != nil {
		return nil, nil, errors.Wrap(err, "read migration target KKCluster")
	}
	if cluster.UID != g.TargetClusterUID || kk.UID != g.TargetKKClusterUID || !clusterOwnsKKCluster(cluster, kk) ||
		!ownerref.HasControllerOwner(kk, cluster) || !cluster.DeletionTimestamp.IsZero() || !kk.DeletionTimestamp.IsZero() {
		return nil, nil, errors.New("migration target ownership chain changed")
	}
	return cluster, kk, nil
}

// The receipt survives Inventory deletion and binds completion to the exact
// destination UID. It contains only the Inventory UID and is written by CAPKK.
func (g migrationGrant) receipt() *corev1.Secret {
	digest, _ := operationDigest(g.Record)
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Namespace: g.Record.TargetNamespace, Name: "capkk-move-" + digest[:40],
	}}
}

func (g migrationGrant) consumed(ctx context.Context, reader client.Reader) (string, error) {
	receipt := g.receipt()
	if err := reader.Get(ctx, client.ObjectKeyFromObject(receipt), receipt); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	if len(receipt.Data["inventoryUID"]) == 0 {
		return "", errors.New("invalid CAPKK migration receipt")
	}
	return string(receipt.Data["inventoryUID"]), nil
}

// The existing webhook paths also serve the migration-aware validation, so
// managed Playbook dispatch and Inventory writes keep the same admission rules.
type capkkMigrationWebhook struct {
	CAPKKValidatingWebhook
	grants []migrationGrant
}

func (w *capkkMigrationWebhook) SetupWithManager(mgr ctrl.Manager, _ options.ControllerManagerServerOptions) error {
	var err error
	w.grants, err = migrationGrants()
	if err != nil {
		return err
	}
	w.reader = mgr.GetAPIReader()
	w.ControllerUsername = os.Getenv("CAPKK_CONTROLLER_USERNAME")
	server := mgr.GetWebhookServer()
	playbooks := admission.WithValidator(mgr.GetScheme(), w)
	inventories := admission.WithValidator(mgr.GetScheme(), migrationInventoryValidator{w})
	server.Register("/validate-kubekey-kubesphere-io-v1-playbook-status", playbooks)
	server.Register("/validate-kubekey-kubesphere-io-v1-playbook", playbooks)
	server.Register("/validate-kubekey-kubesphere-io-v1-inventory", inventories)
	return nil
}

type migrationInventoryValidator struct{ w *capkkMigrationWebhook }

func (v migrationInventoryValidator) ValidateCreate(ctx context.Context, inv *kkcorev1.Inventory) (admission.Warnings, error) {
	return nil, v.validate(ctx, nil, inv)
}

func (v migrationInventoryValidator) ValidateUpdate(ctx context.Context, old, next *kkcorev1.Inventory) (admission.Warnings, error) {
	return nil, v.validate(ctx, old, next)
}

func (migrationInventoryValidator) ValidateDelete(context.Context, *kkcorev1.Inventory) (admission.Warnings, error) {
	return nil, nil
}

func (v migrationInventoryValidator) validate(ctx context.Context, old, next *kkcorev1.Inventory) error {
	_, spec := next.Annotations[capkkinfrav1beta1.InventoryCAPKKSpecAnnotation]
	_, status := next.Annotations[capkkinfrav1beta1.InventoryCAPKKStatusAnnotation]
	if !spec && !status && next.Annotations[migrationCheckpoint] == "" && (old == nil ||
		sameAnnotation(old, next, capkkinfrav1beta1.InventoryCAPKKSpecAnnotation) &&
			sameAnnotation(old, next, capkkinfrav1beta1.InventoryCAPKKStatusAnnotation) &&
			sameAnnotation(old, next, migrationCheckpoint)) {
		return nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return err
	}
	if v.w.isController(req.UserInfo) {
		return nil
	}
	if old != nil && !sameAnnotation(old, next, capkkinfrav1beta1.InventoryCAPKKStatusAnnotation) {
		return errors.New("only CAPKK may write Inventory observations")
	}
	for _, grant := range v.w.grants {
		if !grant.matchesInventory(next) || !grant.matchesPrincipal(req.UserInfo) {
			continue
		}
		if _, _, err := grant.target(ctx, v.w.reader); err != nil {
			return err
		}
		receipt, err := grant.consumed(ctx, v.w.reader)
		if err != nil {
			return err
		}
		if receipt != "" || migrationMapped(next) && (old == nil || migrationComplete(old)) {
			return errors.New("migration grant is already consumed")
		}
		return grant.validateBindings(old, next)
	}
	return errors.New("Inventory CAPKK annotation requires the CAPKK controller or a matching migration grant")
}

func (g migrationGrant) matchesPrincipal(user authv1.UserInfo) bool {
	return g.Username == user.Username && (g.UID == "" || g.UID == user.UID) &&
		(g.Group == "" || slices.Contains(user.Groups, g.Group))
}

func (g migrationGrant) approvedBindings(inv *kkcorev1.Inventory) (map[string]capkkinfrav1beta1.InventoryHostBinding, error) {
	bindings := g.Bindings
	if bindings == nil {
		spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
		if err != nil {
			return nil, err
		}
		if spec == nil {
			return nil, errAttemptIdentity
		}
		bindings = spec.Bindings
	}
	digest, err := operationDigest(bindings)
	if err != nil {
		return nil, errors.Wrap(err, "encode Inventory migration bindings")
	}
	if digest != g.Record.BindingDigest {
		return nil, errors.New("Inventory bindings do not match the approved migration digest")
	}
	return bindings, nil
}

func (g migrationGrant) validateBindings(old, next *kkcorev1.Inventory) error {
	nextSpec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(next)
	if err != nil {
		return err
	}
	if nextSpec == nil {
		return errAttemptIdentity
	}
	approved, err := g.approvedBindings(next)
	if err != nil {
		return err
	}
	if old == nil {
		digest, err := operationDigest(nextSpec.Bindings)
		if err != nil {
			return errors.Wrap(err, "encode staged migration bindings")
		}
		if next.Annotations[migrationCheckpoint] != "" || digest != g.Record.BindingDigest {
			return errors.New("new Inventory must contain the exact approved migration snapshot")
		}
		return nil
	}
	oldSpec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(old)
	if err != nil {
		return err
	}
	if !migrationOwner(old, g.inventoryMigrationScope, g.TargetKKClusterUID) ||
		oldSpec == nil ||
		(oldSpec.ClusterUID != g.TargetClusterUID && oldSpec.ClusterUID != g.Record.SourceClusterUID) ||
		(oldSpec.Migration != nil && *oldSpec.Migration != g.Record) {
		return errors.New("existing Inventory has a different owner or migration identity")
	}
	if next.Annotations[migrationCheckpoint] != old.Annotations[migrationCheckpoint] {
		return errors.New("only CAPKK may advance the migration checkpoint")
	}
	if !apiequality.Semantic.DeepEqual(old.OwnerReferences, next.OwnerReferences) ||
		!apiequality.Semantic.DeepEqual(old.Finalizers, next.Finalizers) || kkcorev1.SourceOf(old) != kkcorev1.SourceOf(next) {
		return errors.New("migration retry cannot change Inventory ownership, source or finalizers")
	}
	before, after := old.Spec, next.Spec
	if !apiequality.Semantic.DeepEqual(before, after) || len(oldSpec.Bindings) != len(nextSpec.Bindings) ||
		len(approved) != len(nextSpec.Bindings) {
		return errors.New("migration cannot change existing host configuration or add or remove host claims")
	}
	if nextSpec.ClusterUID != oldSpec.ClusterUID && nextSpec.ClusterUID != g.TargetClusterUID {
		return errors.New("migration cannot revert the target cluster UID")
	}
	for host, existing := range oldSpec.Bindings {
		binding, ok := nextSpec.Bindings[host]
		source, authorized := approved[host]
		merged, err := mergeMigrationBinding(existing, source)
		if !ok || !authorized || err != nil || !apiequality.Semantic.DeepEqual(binding, merged) &&
			!apiequality.Semantic.DeepEqual(binding, existing) {
			return errors.Errorf("migration cannot replace binding or retirement evidence for host %q", host)
		}
	}
	return nil
}

// Only missing identity fields can be supplied by a retry. Operation state,
// timestamps and all retirement evidence remain the live controller's data.
func mergeMigrationBinding(live, source capkkinfrav1beta1.InventoryHostBinding) (capkkinfrav1beta1.InventoryHostBinding, error) {
	for _, field := range []struct {
		live   *string
		source string
	}{
		{&live.BindingID, source.BindingID}, {&live.HostName, source.HostName}, {&live.TargetAddress, source.TargetAddress},
		{&live.MachineName, source.MachineName}, {&live.KKMachineName, source.KKMachineName}, {&live.ProviderID, source.ProviderID},
	} {
		if *field.live == "" {
			*field.live = field.source
		} else if *field.live != field.source {
			return live, errors.New("migration binding identity differs from the approved snapshot")
		}
	}
	if live.EffectivePort == 0 {
		live.EffectivePort = source.EffectivePort
	}
	if live.EffectivePort != source.EffectivePort || !slices.Equal(live.Roles, source.Roles) {
		return live, errors.New("migration binding port or roles differ from the approved snapshot")
	}
	return live, nil
}

func migrationState(inv *kkcorev1.Inventory, state string) string {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil || spec == nil || spec.Migration == nil {
		return ""
	}
	return state + ":" + spec.Migration.MigrationID + ":" + string(inv.UID)
}

func migrationComplete(inv *kkcorev1.Inventory) bool {
	state := migrationState(inv, "complete")
	return state != "" && inv.Annotations[migrationCheckpoint] == state
}

func migrationMapped(inv *kkcorev1.Inventory) bool {
	state := migrationState(inv, "mapped")
	return state != "" && inv.Annotations[migrationCheckpoint] == state
}

func migrationPending(inv *kkcorev1.Inventory) bool {
	return migrationState(inv, "complete") != "" && !migrationComplete(inv)
}

func setMoveBlock(obj client.Object, blocked bool) {
	if blocked {
		setAnnotation(obj, blockMoveAnnotation, "")
		return
	}
	delete(obj.GetAnnotations(), blockMoveAnnotation)
}

func bindingBlocksMove(b capkkinfrav1beta1.InventoryHostBinding) bool {
	if len(b.PendingRevocations) != 0 {
		return true
	}
	switch b.State {
	case capkkinfrav1beta1.InventoryHostBindingReserved, capkkinfrav1beta1.InventoryHostBindingProvisioning,
		capkkinfrav1beta1.InventoryHostBindingCleaning, capkkinfrav1beta1.InventoryHostBindingReclaiming, "Deleting":
		return true
	case capkkinfrav1beta1.InventoryHostBindingQuarantined:
		return b.Quarantine == nil || b.Quarantine.VerificationPending
	case capkkinfrav1beta1.InventoryHostBindingAvailable, capkkinfrav1beta1.InventoryHostBindingReady:
		return false
	default:
		return true
	}
}

func machineBlocksMove(op *capkkinfrav1beta1.KKMachineOperationRecord) bool {
	if op == nil {
		return false
	}
	switch op.Phase {
	case phaseVerified:
		return op.LastVerifiedAt.IsZero()
	case phaseNeverStarted, phaseConfig, phaseTransient, phaseRetryWait:
		return false
	default:
		return true
	}
}

func componentBlocksMove(op capkkinfrav1beta1.ComponentOperationStatus) bool {
	if len(op.PendingRevocations) != 0 || op.PlaybookName != "" {
		return true
	}
	switch op.Phase {
	case "":
		return op.OperationID != "" || op.PlaybookUID != ""
	case "Failed", "Cancelled":
		return false
	case "Succeeded":
		return op.LastVerifiedAt.IsZero()
	default:
		return true
	}
}

func inventoryMoveBlockers(inv *kkcorev1.Inventory, playbooks []kkcorev1.Playbook) []string {
	var blocked []string
	if migrationPending(inv) {
		blocked = append(blocked, "Inventory/"+inv.Name+" handover")
	}
	if spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv); err != nil {
		blocked = append(blocked, "Inventory/"+inv.Name+" invalid CAPKK annotation")
	} else if spec != nil {
		for name, b := range spec.Bindings {
			if bindingBlocksMove(b) {
				blocked = append(blocked, "Inventory/"+inv.Name+" host "+name+" ("+string(b.State)+")")
			}
		}
	}
	for _, pb := range playbooks {
		m, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(&pb)
		if m != nil && m.OwnerUID != inv.UID {
			continue
		}
		if err != nil || controllerutil.ContainsFinalizer(&pb, kkcorev1.PlaybookCompletedFinalizer) ||
			pb.Status.Phase == kkcorev1.PlaybookPhaseRunning && pb.Annotations[dispatchCancelledAnnotation] == "" {
			blocked = append(blocked, "Playbook/"+pb.Name)
		}
	}
	slices.Sort(blocked)
	return blocked
}

func reportMoveBlock(kk *capkkinfrav1beta1.KKCluster, blockers ...string) {
	setMoveBlock(kk, len(blockers) > 0)
	if len(blockers) == 0 {
		conditions.MarkTrue(kk, moveReadyCondition)
		return
	}
	slices.Sort(blockers)
	conditions.MarkFalse(kk, moveReadyCondition, moveBlockedReason, clusterv1.ConditionSeverityWarning, "%s", strings.Join(blockers, "; "))
}

func (r *KKClusterReconciler) syncClusterMove(ctx context.Context, scope *clusterScope) error {
	kk, inv := scope.KKCluster, scope.Inventory
	var blocked []string
	for name, op := range kk.Status.Components {
		if componentBlocksMove(op) {
			blocked = append(blocked, "KKCluster/"+kk.Name+" component "+name)
		}
	}
	machines, err := r.clusterMachines(ctx, scope)
	if err != nil {
		blocked = append(blocked, "Machine operation state could not be verified")
	}
	for _, pair := range machines {
		if pair.infra == nil {
			blocked = append(blocked, "Machine/"+pair.machine.Name+" infrastructure could not be verified")
		} else if machineBlocksMove(pair.infra.Spec.Operation) {
			blocked = append(blocked, "KKMachine/"+pair.infra.Name)
		}
	}
	if inv.Name != "" {
		inventory := InventoryReconciler{Client: r.Client, APIReader: r.reader()}
		pbs, listErr := inventory.listHostCheckPlaybooks(ctx, inv)
		if listErr != nil {
			blocked = append(blocked, "Inventory/"+inv.Name+" host checks could not be verified")
			err = errors.Join(err, listErr)
		}
		blocked = append(blocked, inventoryMoveBlockers(inv, pbs)...)
	}
	if len(blocked) == 0 && (!kk.Status.ControlPlaneInitialized || inv.Name == "") {
		setMoveBlock(kk, true)
		conditions.MarkFalse(kk, moveReadyCondition, "MovePrerequisitesUnmet", clusterv1.ConditionSeverityInfo,
			"%s", "Waiting for infrastructure initialization and a verified Inventory")
		return err
	}
	reportMoveBlock(kk, blocked...)
	return err
}

func syncMachineMove(s *machineScope, kk *capkkinfrav1beta1.KKMachine) {
	blocked := machineBlocksMove(kk.Spec.Operation)
	if s != nil && s.inventory != nil {
		blocked = blocked || migrationPending(s.inventory) || bindingBlocksMove(s.binding)
	}
	setMoveBlock(kk, blocked)
}

func (r *InventoryReconciler) migrateInventory(ctx context.Context, inv *kkcorev1.Inventory) error {
	for _, g := range r.migrations {
		if g.matchesInventory(inv) && inv.UID != "" && inv.UID != g.Record.SourceInventoryUID {
			return r.rebuildMigration(ctx, g, inv)
		}
	}
	if err := r.markInventoryMove(ctx, inv, true); err != nil {
		return err
	}
	return errors.New("Inventory UID changed without a verified migration grant")
}

func (r *InventoryReconciler) markInventoryMove(ctx context.Context, inv *kkcorev1.Inventory, blocked bool) error {
	before := inv.DeepCopy()
	setMoveBlock(inv, blocked)
	if !apiequality.Semantic.DeepEqual(before.Annotations, inv.Annotations) {
		return r.Patch(ctx, inv, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	}
	return nil
}

func (r *InventoryReconciler) rebuildMigration(ctx context.Context, g migrationGrant, inv *kkcorev1.Inventory) error {
	if err := r.markInventoryMove(ctx, inv, true); err != nil {
		return err
	}
	cluster, kk, err := g.target(ctx, r.reader())
	if err != nil {
		return err
	}
	if !inv.DeletionTimestamp.IsZero() {
		return errors.New("migration Inventory is being deleted")
	}
	used, err := g.consumed(ctx, r.reader())
	if err != nil {
		return err
	}
	if used != "" && (used != string(inv.UID) || !migrationMapped(inv)) {
		return errors.New("migration grant is already consumed")
	}
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil {
		return err
	}
	if spec == nil {
		return errAttemptIdentity
	}
	status, err := capkkinfrav1beta1.GetInventoryCAPKKStatus(inv)
	if err != nil {
		return err
	}
	scope := &clusterScope{Request: ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cluster)}, Cluster: cluster, KKCluster: kk, Inventory: inv, inventorySpec: spec, inventoryStatus: status, client: r.Client}
	mapped := migrationMapped(inv)
	if !mapped {
		if err := g.validateBindings(inv, inv); err != nil {
			return err
		}
		// Status can never carry a reachability result across management clusters.
		if inv.Status.Ready {
			inv.Status.Ready = false
			if err := r.Status().Update(ctx, inv); err != nil {
				return err
			}
		}
		scope.inventoryStatus = nil
	}

	before := inv.DeepCopy()
	if !mapped {
		approved, err := g.approvedBindings(inv)
		if err != nil {
			return err
		}
		for name, binding := range spec.Bindings {
			merged, err := mergeMigrationBinding(binding, approved[name])
			if err != nil {
				return err
			}
			spec.Bindings[name] = merged
		}
	}
	hosts, err := r.inventoryHostChecks(ctx, scope)
	if err != nil {
		return err
	}
	bindings := spec.Bindings
	machines := make(map[string]migrationMachine)
	machineClaims, infraClaims := map[string]int{}, map[string]int{}
	for _, b := range bindings {
		machineClaims[b.MachineName]++
		infraClaims[b.KKMachineName]++
	}
	waiting := false
	for name, b := range bindings {
		if len(b.PendingRevocations) != 0 {
			return errors.Errorf("Inventory host %q has pending authorization revocations", name)
		}
		if b.State == capkkinfrav1beta1.InventoryHostBindingAvailable || b.State == capkkinfrav1beta1.InventoryHostBindingQuarantined ||
			b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming {
			continue
		}
		if bindingBlocksMove(b) {
			return errors.Errorf("Inventory host %q has an outstanding operation or revocation", name)
		}
		if b.BindingID == "" || b.HostName != name || b.ProviderID != *_const.Host2ProviderID(cluster.Name, name) ||
			b.MachineName == "" || b.KKMachineName == "" || machineClaims[b.MachineName] > 1 || infraClaims[b.KKMachineName] > 1 ||
			hosts[name] == nil || hosts[name].status.IdentityMismatch || hosts[name].status.FailureReason == "DuplicateTarget" ||
			hosts[name].status.FailureReason == "DuplicateHostName" {
			bindings[name] = quarantineBinding(b, "MigrationIdentityConflict", "The approved host target or machine claim has conflicting identities.")
			continue
		}
		pair, err := r.migrationMachine(ctx, g, scope, b)
		if errors.Is(err, errMachineIdentity) {
			bindings[name] = quarantineBinding(b, "MigrationIdentityConflict", err.Error())
			continue
		}
		if apierrors.IsNotFound(err) {
			waiting = true
			continue
		}
		if err != nil {
			return err
		}
		b.MachineUID, b.KKMachineUID = pair.machine.UID, pair.infra.UID
		bindings[name], machines[name] = b, pair
	}
	if waiting {
		return nil
	}

	spec.ClusterUID = cluster.UID
	syncInventoryGroups(inv, spec, hosts)
	if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(inv, spec); err != nil {
		return err
	}
	if !mapped {
		if err := capkkinfrav1beta1.SetInventoryCAPKKStatus(inv, nil); err != nil {
			return err
		}
	}
	controllerutil.AddFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer)
	setAnnotation(inv, migrationCheckpoint, migrationState(inv, "mapped"))
	if !apiequality.Semantic.DeepEqual(before.Spec, inv.Spec) || !apiequality.Semantic.DeepEqual(before.ObjectMeta, inv.ObjectMeta) {
		// Persist the UID mapping before projecting machine identities or dispatching target checks.
		return r.Update(ctx, inv)
	}

	pbs, err := r.listHostCheckPlaybooks(ctx, inv)
	if err != nil {
		return err
	}
	// A normal recheck can retire a binding. Migration checks only observe and
	// verify the target connection, leaving failed or held bindings in place.
	checks, pending, err := r.reconcileHostChecks(ctx, scope, hosts, pbs, scope.isPaused())
	if err != nil {
		return err
	}
	next := inv.DeepCopy()
	nextSpec := spec.DeepCopy()
	var blocked []string
	for name, pair := range machines {
		b, h := bindings[name], hosts[name]
		if err := verifyMigratedSSH(ctx, r.reader(), scope, pair.infra, b, h); err != nil {
			return err
		}
		ready := h.status.Reachable && h.status.CheckedAt != nil
		if ready {
			nodeErr := r.verifyMigratedNode(ctx, scope, b)
			if errors.Is(nodeErr, errMachineIdentity) {
				nextSpec.Bindings[name] = quarantineBinding(b, "MigrationIdentityConflict", nodeErr.Error())
				continue
			}
			if nodeErr != nil {
				return nodeErr
			}
		} else {
			blocked = append(blocked, name)
		}
		if err := r.projectMigratedMachine(ctx, g, scope, pair, b, h.status, ready); err != nil {
			return err
		}
	}
	if !apiequality.Semantic.DeepEqual(nextSpec, spec) {
		syncInventoryGroups(next, nextSpec, hosts)
		if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(next, nextSpec); err != nil {
			return err
		}
		return r.Update(ctx, next)
	}
	slices.Sort(blocked)
	scope.inventoryStatus.BlockedReason = ""
	if len(blocked) > 0 {
		scope.inventoryStatus.BlockedReason = "Waiting for target SSH verification: " + strings.Join(blocked, ", ")
	}
	scope.inventoryStatus.ObservedGeneration = inv.Generation
	if err := capkkinfrav1beta1.SetInventoryCAPKKStatus(inv, scope.inventoryStatus); err != nil {
		return err
	}
	if !apiequality.Semantic.DeepEqual(before.Annotations, inv.Annotations) {
		if err := r.Patch(ctx, inv, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
	}
	for _, check := range checks {
		if h := hosts[check.host]; h != nil && checkAllowed(spec, check.host, h) {
			if err := r.dispatchHostCheck(ctx, scope, check); err != nil {
				return err
			}
		}
	}
	if len(blocked) != 0 || len(checks) != 0 || pending || scope.isPaused() {
		return nil
	}

	if err := r.restoreMigrationComponents(ctx, g, kk); err != nil {
		return err
	}
	if used == "" {
		receipt := g.receipt()
		receipt.Immutable = ptr.To(true)
		receipt.Data = map[string][]byte{"inventoryUID": []byte(inv.UID)}
		if err := r.Create(ctx, receipt); err != nil {
			return errors.Wrap(err, "consume migration grant")
		}
	}
	before = inv.DeepCopy()
	setAnnotation(inv, migrationCheckpoint, migrationState(inv, "complete"))
	setMoveBlock(inv, len(inventoryMoveBlockers(inv, pbs)) != 0)
	return r.Patch(ctx, inv, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

type migrationMachine struct {
	machine *clusterv1.Machine
	infra   *capkkinfrav1beta1.KKMachine
}

func (r *InventoryReconciler) migrationMachine(ctx context.Context, g migrationGrant, s *clusterScope, b capkkinfrav1beta1.InventoryHostBinding) (migrationMachine, error) {
	pair := migrationMachine{machine: &clusterv1.Machine{}, infra: &capkkinfrav1beta1.KKMachine{}}
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: b.MachineName}, pair.machine); err != nil {
		return pair, err
	}
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: b.KKMachineName}, pair.infra); err != nil {
		return pair, err
	}
	m, kk := pair.machine, pair.infra
	id := func(annotation, source, target string) bool {
		return annotation == "" || annotation == source || annotation == target
	}
	belongs, err := r.machineInCluster(ctx, s, m)
	if err != nil {
		return pair, err
	}
	if !belongs || !machineInCluster(m, s.Cluster) || !machineOwnsKKMachine(m, kk) || m.UID == "" ||
		!m.DeletionTimestamp.IsZero() || !kk.DeletionTimestamp.IsZero() ||
		!id(kk.Annotations[kkclusterIdentityAnnotation], string(g.Record.SourceKKClusterUID), string(s.KKCluster.UID)) ||
		!id(kk.Annotations[inventoryIdentityAnnotation], string(g.Record.SourceInventoryUID), string(s.Inventory.UID)) ||
		m.Spec.ProviderID != nil && *m.Spec.ProviderID != b.ProviderID ||
		kk.Spec.ProviderID != nil && *kk.Spec.ProviderID != b.ProviderID {
		return pair, errors.Wrap(errMachineIdentity, "migration Machine ownership or providerID does not match the approved host")
	}
	if source, ok := g.Bindings[b.HostName]; ok &&
		(!id(string(b.MachineUID), string(source.MachineUID), string(m.UID)) ||
			!id(string(b.KKMachineUID), string(source.KKMachineUID), string(kk.UID))) ||
		migrationMapped(s.Inventory) && (b.MachineUID != m.UID || b.KKMachineUID != kk.UID) {
		return pair, errors.Wrap(errMachineIdentity, "mapped Machine or KKMachine UID changed")
	}
	if info := kk.Spec.CleanupInfo; info != nil && (info.ClusterName != s.Name || info.HostName != b.HostName ||
		info.ProviderID != b.ProviderID || info.ClusterUID != s.Cluster.UID && info.ClusterUID != g.Record.SourceClusterUID) {
		return pair, errors.Wrap(errMachineIdentity, "cleanup identity does not match the approved host")
	}
	if op := kk.Spec.Operation; op != nil && (op.BindingID != b.BindingID ||
		op.Action != capkkinfrav1beta1.KKMachineOperationActionProvision || op.Phase != phaseVerified || machineBlocksMove(op)) {
		return pair, errors.Wrap(errMachineIdentity, "operation does not prove a verified delivery for the approved host")
	}
	return pair, nil
}

func verifyMigratedSSH(ctx context.Context, reader client.Reader, s *clusterScope, kk *capkkinfrav1beta1.KKMachine,
	b capkkinfrav1beta1.InventoryHostBinding, h *inventoryHost) error {
	if h.status.FailureReason != "" && h.status.CheckedAt == nil {
		return nil
	}
	ms := &machineScope{clusterName: s.Name, cluster: s.Cluster, kkcluster: s.KKCluster, inventory: s.Inventory, binding: b}
	_, _, _, err := readBoundSSH(ctx, reader, ms, kk)
	switch {
	case errors.Is(err, errManagedConfig), errors.Is(err, errMachineIdentity):
		h.fail("CredentialsUnavailable", err.Error(), false)
		s.inventoryStatus.Hosts[b.HostName] = h.status
		return nil
	default:
		return err
	}
}

func (r *InventoryReconciler) verifyMigratedNode(ctx context.Context, s *clusterScope, b capkkinfrav1beta1.InventoryHostBinding) error {
	if b.ObservedNodeUID == "" && b.ObservedNodeName == "" {
		// Verified delivery can precede Node registration.
		return nil
	}
	reader, err := r.workloadNodeReader(ctx, s)
	if err != nil {
		return err
	}
	nodes, err := reader.ListNodes(ctx)
	if err != nil {
		return errors.Wrap(err, "verify migrated workload Node identity")
	}
	found := false
	for _, node := range nodes {
		if node.Name != b.ObservedNodeName && node.Spec.ProviderID != b.ProviderID && node.UID != b.ObservedNodeUID {
			continue
		}
		if found || node.Spec.ProviderID != b.ProviderID ||
			b.ObservedNodeName != "" && node.Name != b.ObservedNodeName ||
			b.ObservedNodeUID != "" && node.UID != b.ObservedNodeUID {
			return errors.Wrap(errMachineIdentity, "workload Node identity conflicts with the approved host binding")
		}
		found = true
	}
	if !found {
		return errors.Wrap(errMachineIdentity, "the previously observed workload Node was not found")
	}
	return nil
}

func (r *InventoryReconciler) projectMigratedMachine(ctx context.Context, g migrationGrant, s *clusterScope, pair migrationMachine,
	b capkkinfrav1beta1.InventoryHostBinding, check capkkinfrav1beta1.InventoryHostCheckStatus, ready bool) error {
	kk := pair.infra
	before := kk.DeepCopy()
	if kk.Spec.CleanupInfo == nil {
		projectMachineIdentity(&machineScope{
			cluster: s.Cluster, clusterName: s.Name, kkcluster: s.KKCluster, inventory: s.Inventory,
			machine: pair.machine, binding: b,
		}, kk)
	}
	kk.Spec.ProviderID = ptr.To(b.ProviderID)
	if kk.Spec.CleanupInfo != nil {
		kk.Spec.CleanupInfo.ClusterUID = s.Cluster.UID
	}
	setAnnotation(kk, inventoryIdentityAnnotation, string(s.Inventory.UID))
	setAnnotation(kk, kkclusterIdentityAnnotation, string(s.KKCluster.UID))

	if ready && kk.Spec.Operation == nil {
		verifiedAt := b.ProvisionedAt
		if verifiedAt.IsZero() {
			verifiedAt = check.CheckedAt
		}
		kk.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{
			BindingID: b.BindingID, OperationID: inventoryID(g.Record.MigrationID, b.BindingID), Attempt: 1, InputDigest: check.ConfigDigest,
			Action: capkkinfrav1beta1.KKMachineOperationActionProvision, Phase: phaseVerified, LastVerifiedAt: verifiedAt,
		}
	}
	if !ready {
		reason, message := check.FailureReason, check.FailureMessage
		if reason == "" {
			reason, message = "MigrationHostVerificationPending", "Waiting for a successful target-side SSH check"
		}
		machineNotReady(kk, reason, message)
	} else {
		setDeliveredHealth(kk, &machineScope{binding: b, machine: pair.machine})
	}
	kk.Status.Initialization = &capkkinfrav1beta1.KKMachineInitializationStatus{Provisioned: true}
	machine := &KKMachineReconciler{Client: r.Client}
	return machine.persistMachine(ctx, before, kk)
}

func (r *InventoryReconciler) restoreMigrationComponents(ctx context.Context, g migrationGrant, kk *capkkinfrav1beta1.KKCluster) error {
	for name, op := range g.Components {
		if componentBlocksMove(op) {
			return errors.Errorf("component %q has unconfirmed migration evidence", name)
		}
	}
	var history kkcorev1.PlaybookList
	if err := r.reader().List(ctx, &history, client.InNamespace(kk.Namespace)); err != nil {
		return errors.Wrap(err, "read historical component Playbooks")
	}
	for i := range history.Items {
		pb := &history.Items[i]
		m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
		if !ownerref.HasControllerOwner(pb, kk) || m == nil || m.OwnerKind != "KKCluster" || m.OwnerUID != g.Record.SourceKKClusterUID {
			continue
		}
		if _, exists := g.Components[m.Action]; !exists {
			return errors.Errorf("historical component Playbook %q requires approved terminal evidence", pb.Name)
		}
	}
	before := kk.DeepCopy()
	if kk.Status.Components == nil {
		kk.Status.Components = maps.Clone(g.Components)
	} else {
		for name, op := range g.Components {
			if _, exists := kk.Status.Components[name]; !exists {
				kk.Status.Components[name] = op
			}
		}
	}
	if apiequality.Semantic.DeepEqual(before.Status, kk.Status) {
		return nil
	}
	return r.Status().Patch(ctx, kk, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

// Legacy backfill may only reconstruct local claims. An existing UID recorded
// in machine cleanup or ownership metadata takes precedence over matching names.
func rejectStaleMigrationClaims(s *clusterScope, machines *inventoryMachines) {
	machines.requests = slices.DeleteFunc(machines.requests, func(req inventoryMachine) bool {
		info := req.infra.Spec.CleanupInfo
		annotations := req.infra.Annotations
		conflict := info != nil && info.ClusterUID != "" && info.ClusterUID != s.Cluster.UID ||
			annotations[kkclusterIdentityAnnotation] != "" && annotations[kkclusterIdentityAnnotation] != string(s.KKCluster.UID) ||
			annotations[inventoryIdentityAnnotation] != "" && annotations[inventoryIdentityAnnotation] != string(s.Inventory.UID)
		machines.unverified = machines.unverified || conflict
		return conflict
	})
}

func (r *KKClusterReconciler) waitingForMigration(scope *clusterScope) bool {
	if scope.Inventory.Name != "" {
		return false
	}
	for _, g := range r.migrations {
		if g.Record.TargetNamespace == scope.Namespace && g.TargetClusterUID == scope.Cluster.UID &&
			g.TargetKKClusterUID == scope.KKCluster.UID {
			return true
		}
	}
	return false
}

func historicalDelivery(s *machineScope, kk *capkkinfrav1beta1.KKMachine) bool {
	op := kk.Spec.Operation
	return s.inventory != nil && migrationComplete(s.inventory) && s.binding.State == capkkinfrav1beta1.InventoryHostBindingReady &&
		s.binding.HandoverAudit == nil && len(s.binding.PendingRevocations) == 0 && op != nil && op.BindingID == s.binding.BindingID &&
		op.Phase == phaseVerified && op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision && !op.LastVerifiedAt.IsZero() &&
		op.PlaybookName != "" && op.PlaybookName != ManagedPlaybookName(kk, string(op.Action), op.OperationID, op.Attempt)
}

// ValidateCreate admits old managed Playbooks only as inert history. The
// authoritative Managed.OwnerUID must remain the source UID even though
// clusterctl updates the Kubernetes owner reference to the target object.
func (w *capkkMigrationWebhook) ValidateCreate(ctx context.Context, pb *kkcorev1.Playbook) (admission.Warnings, error) {
	warnings, denied := w.CAPKKValidatingWebhook.ValidateCreate(ctx, pb)
	if denied == nil {
		return warnings, nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, err
	}
	managed, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	owner := metav1.GetControllerOfNoCopy(pb)
	if err != nil || managed == nil || owner == nil || managed.OwnerUID == "" || owner.UID == "" || managed.OwnerUID == owner.UID ||
		managed.OwnerKind != owner.Kind || managed.OwnerName != owner.Name || kkcorev1.SourceOf(pb) != kkcorev1.SourceCapkk {
		return nil, denied
	}
	for _, g := range w.grants {
		if !g.active() || !g.matchesPrincipal(req.UserInfo) || pb.Namespace != g.Record.TargetNamespace {
			continue
		}
		cluster, kk, err := g.target(ctx, w.reader)
		if err != nil {
			continue
		}
		receipt, err := g.consumed(ctx, w.reader)
		if err != nil || receipt != "" {
			continue
		}
		switch owner.Kind {
		case "KKCluster":
			if ownerref.MatchesOwnerRef(*owner, kk) && managed.OwnerUID == g.Record.SourceKKClusterUID {
				return nil, nil
			}
		case "Inventory":
			inv := &kkcorev1.Inventory{}
			if owner.Name != g.InventoryName || managed.OwnerUID != g.Record.SourceInventoryUID {
				continue
			}
			if err := w.reader.Get(ctx, client.ObjectKey{Namespace: pb.Namespace, Name: owner.Name}, inv); err == nil &&
				ownerref.MatchesOwnerRef(*owner, inv) && g.matchesInventory(inv) {
				return nil, nil
			}
		case "KKMachine":
			for _, b := range g.Bindings {
				if b.KKMachineName != owner.Name || b.KKMachineUID != managed.OwnerUID {
					continue
				}
				infra := &capkkinfrav1beta1.KKMachine{}
				machine := &clusterv1.Machine{}
				if w.reader.Get(ctx, client.ObjectKey{Namespace: pb.Namespace, Name: owner.Name}, infra) == nil &&
					w.reader.Get(ctx, client.ObjectKey{Namespace: pb.Namespace, Name: b.MachineName}, machine) == nil &&
					ownerref.MatchesOwnerRef(*owner, infra) && machineInCluster(machine, cluster) && machineOwnsKKMachine(machine, infra) {
					return nil, nil
				}
			}
		}
	}
	return nil, denied
}
