package infrastructure

import (
	"context"
	"encoding/json"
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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

var errPersistCancellation = errors.New("persist cancellation outcome before releasing Playbook")

const (
	phaseIntent       = "Intent"
	phaseActive       = "Active"
	phaseVerified     = "Verified"
	phaseCancelling   = "Cancelling"
	phaseNeverStarted = "NeverStarted"
	phaseConfig       = "ConfigurationBlocked"
	phaseTransient    = "TransientFailure"
	phaseRetryWait    = "RetryWaiting"
	phaseUnconfirmed  = "Unconfirmed"

	retryStartedAnnotation     = "infrastructure.cluster.x-k8s.io/capkk-retry-started"
	consumedRecoveryAnnotation = "infrastructure.cluster.x-k8s.io/capkk-retry-consumed"
	recoveryRequestAnnotation  = "infrastructure.cluster.x-k8s.io/capkk-recovery-request"
	neverStartedAnnotation     = "infrastructure.cluster.x-k8s.io/capkk-never-started"

	maxMachineRetries     = 3
	maxRetryElapsed       = 15 * time.Minute
	machineAttemptTimeout = 20 * time.Minute
	podCreateGrace        = 15 * time.Second
)

// Recovery requests on a KKMachine are untrusted. A matching grant provided
// through the manager's configuration attests the operator and authorizes
// exactly one request against the specified attempt.
type machineRecoveryGrant struct {
	Namespace   string    `json:"namespace"`
	MachineUID  types.UID `json:"machineUID"`
	BindingID   string    `json:"bindingID"`
	OperationID string    `json:"operationID"`
	Attempt     int32     `json:"attempt"`
	RequestID   string    `json:"requestID"`
	Action      string    `json:"action"`
	Actor       string    `json:"actor"`
	Reason      string    `json:"reason,omitempty"`
	AuditRef    string    `json:"auditRef,omitempty"`
}

func (r *KKMachineReconciler) operationPlaybook(ctx context.Context, kkm *capkkinfrav1beta1.KKMachine) (*kkcorev1.Playbook, error) {
	op := kkm.Spec.Operation
	if op == nil {
		return nil, nil
	}
	name := ManagedPlaybookName(kkm, string(op.Action), op.OperationID, op.Attempt)
	if op.PlaybookName != "" && op.PlaybookName != name {
		return nil, errAttemptIdentity
	}
	pb := &kkcorev1.Playbook{}
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: name}, pb); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if !ownedManagedPlaybook(pb, kkm) {
		return nil, errAttemptIdentity
	}
	m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if m.BindingID != op.BindingID || m.OperationID != op.OperationID || m.Action != string(op.Action) ||
		m.InputDigest != op.InputDigest || m.Attempt != op.Attempt || op.PlaybookUID != "" && pb.UID != op.PlaybookUID ||
		kkm.Spec.CleanupInfo == nil || m.TargetHost != kkm.Spec.CleanupInfo.HostName || !m.StrictSingleTarget {
		return nil, errAttemptIdentity
	}
	expected := _const.CAPKKPlaybookDeleteNode
	if op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision {
		expected = _const.CAPKKPlaybookAddNode
	}
	if pb.Spec.Playbook != expected {
		return nil, errAttemptIdentity
	}
	return pb, nil
}

func verifiedMachineResult(pb *kkcorev1.Playbook, providerID string) bool {
	m, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if err != nil || pb.Status.Phase != kkcorev1.PlaybookPhaseSucceeded || m == nil ||
		m.TargetHost == "" || m.TargetHost == _const.VariableLocalHost || providerID == "" {
		return false
	}
	var result struct {
		BindingID   string `json:"bindingID"`
		OperationID string `json:"operationID"`
		TargetHost  string `json:"targetHost"`
		ProviderID  string `json:"providerID"`
		Verified    bool   `json:"verified"`
		Cleaned     bool   `json:"cleaned"`
	}
	if err := json.Unmarshal(pb.Status.Result.Raw, &result); err != nil {
		return false
	}
	if result.BindingID != m.BindingID || result.OperationID != m.OperationID || result.TargetHost != m.TargetHost {
		return false
	}
	if pb.Spec.Playbook == _const.CAPKKPlaybookDeleteNode {
		return result.Cleaned || (result.Verified && result.ProviderID == providerID)
	}
	return result.Verified && result.ProviderID == providerID
}

func (r *KKMachineReconciler) handleAttemptError(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, err error) (reconcile.Result, error) {
	switch {
	case errors.Is(err, errAttemptIdentity), errors.Is(err, errMachineIdentity):
		return r.unconfirmed(ctx, s, kkm, "The persisted identity does not match the execution resources")
	case errors.Is(err, errBootstrapInput):
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineInvalidBootstrapDataReason, err.Error())
	case errors.Is(err, errManagedConfig):
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineInvalidConfigurationReason, err.Error())
	case errors.Is(err, errDispatchBlocked):
		return reconcile.Result{RequeueAfter: machinePoll}, nil
	default:
		return reconcile.Result{}, err
	}
	return reconcile.Result{}, nil
}

func (r *KKMachineReconciler) unconfirmed(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, message string) (reconcile.Result, error) {
	return r.quarantine(ctx, s, kkm, capkkinfrav1beta1.KKMachineOperationUnconfirmedReason, message)
}

func (r *KKMachineReconciler) quarantine(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, reason, message string) (reconcile.Result, error) {
	machineNotReady(kkm, reason, message)
	op := kkm.Spec.Operation
	if op != nil {
		op.Phase, op.FailureReason, op.FailureMessage = phaseUnconfirmed, reason, message
	}
	if s.inventory == nil {
		return reconcile.Result{}, nil
	}
	return reconcile.Result{}, r.persistQuarantine(ctx, s, kkm, reason, message)
}

func (r *KKMachineReconciler) persistQuarantine(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, reason, message string) error {
	return r.changeBinding(ctx, s, kkm, func(b *capkkinfrav1beta1.InventoryHostBinding) {
		// Preserve an independently recorded retirement decision.
		if b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming || b.HandoverAudit != nil {
			return
		}
		q := &capkkinfrav1beta1.HostQuarantineRecord{Reason: reason, Message: message, VerificationPending: true, QuarantinedAt: metav1.NewTime(r.now())}
		if op := kkm.Spec.Operation; op != nil {
			q.OperationID, q.Action, q.Attempt = op.OperationID, string(op.Action), op.Attempt
		}
		if previous := b.Quarantine; previous != nil && previous.OperationID == q.OperationID && previous.Attempt == q.Attempt {
			q.QuarantinedAt = previous.QuarantinedAt
		}
		b.State, b.Quarantine = capkkinfrav1beta1.InventoryHostBindingQuarantined, q
	})
}

// changeBinding merges attempt bookkeeping into the current exclusive binding.
// It cannot update a recycled host or overwrite a competing Inventory write.
func (r *KKMachineReconciler) changeBinding(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine,
	change func(*capkkinfrav1beta1.InventoryHostBinding),
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		inv := &kkcorev1.Inventory{}
		if err := r.reader().Get(ctx, client.ObjectKeyFromObject(s.inventory), inv); err != nil {
			return err
		}
		spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
		if err != nil {
			return err
		}
		if inv.UID != s.inventory.UID || spec == nil || spec.ClusterUID != s.inventorySpec.ClusterUID ||
			!reflect.DeepEqual(metav1.GetControllerOfNoCopy(inv), metav1.GetControllerOfNoCopy(s.inventory)) {
			return errMachineIdentity
		}
		old, ok := spec.Bindings[s.binding.HostName]
		if !ok || !sameBinding(old, s.binding, kkm.UID) {
			return errMachineIdentity
		}
		b := old
		b.PendingRevocations = slices.Clone(old.PendingRevocations)
		change(&b)
		if reflect.DeepEqual(old, b) {
			return nil
		}
		spec.Bindings[b.HostName] = b
		if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(inv, spec); err != nil {
			return err
		}
		return r.Update(ctx, inv)
	})
}

func sameBinding(current, saved capkkinfrav1beta1.InventoryHostBinding, uid types.UID) bool {
	return current.BindingID != "" && current.BindingID == saved.BindingID && current.HostName == saved.HostName &&
		current.KKMachineUID == uid && current.KKMachineName == saved.KKMachineName &&
		current.MachineUID == saved.MachineUID && current.MachineName == saved.MachineName &&
		current.TargetAddress == saved.TargetAddress && current.EffectivePort == saved.EffectivePort
}

func attemptRefs(binding capkkinfrav1beta1.InventoryHostBinding, pb *kkcorev1.Playbook) []capkkinfrav1beta1.PendingRevocationRef {
	var refs []capkkinfrav1beta1.PendingRevocationRef
	m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if m == nil {
		return nil
	}
	for _, ref := range binding.PendingRevocations {
		if ref.PlaybookUID == pb.UID && ref.OperationID == m.OperationID && ref.Attempt == m.Attempt {
			refs = append(refs, ref)
		}
	}
	return refs
}

func (r *KKMachineReconciler) reconcileAttempt(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, cancel bool) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	d := r.dispatcher()
	pb, err := r.operationPlaybook(ctx, kkm)
	if err != nil {
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	if pb == nil {
		switch op.Phase {
		case phaseVerified:
			if op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision {
				setDeliveredHealth(kkm, s)
			}
			return r.revokeMissingPlaybook(ctx, s, kkm)
		case phaseNeverStarted, phaseConfig, phaseTransient, phaseRetryWait:
			// The conclusion was already persisted before the Playbook was removed.
			if refs := s.binding.PendingRevocations; len(refs) != 0 {
				return r.revokeMissingPlaybook(ctx, s, kkm)
			}
			return r.advanceStoppedAttempt(ctx, s, kkm, cancel)
		case phaseIntent:
			if cancel {
				if result, err := r.revokeMissingPlaybook(ctx, s, kkm); err != nil || result.RequeueAfter > 0 {
					return result, err
				}
				op.Phase = phaseNeverStarted
				return reconcile.Result{RequeueAfter: time.Millisecond}, nil
			}
			return reconcile.Result{}, nil
		default:
			if op.Phase != phaseUnconfirmed {
				return r.unconfirmed(ctx, s, kkm, "The recorded Playbook disappeared before its result was confirmed")
			}
			if result, err := r.revokeMissingPlaybook(ctx, s, kkm); err != nil || result.RequeueAfter > 0 {
				return result, err
			}
			return r.tryRecovery(ctx, s, kkm, nil)
		}
	}
	if op.PlaybookUID == "" {
		recordPlaybook(op, pb)
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}

	pod, err := d.readPod(ctx, pb)
	if err != nil {
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	if op.Phase == phaseActive || op.Phase == phaseCancelling || op.Phase == phaseUnconfirmed {
		switch {
		case terminalPlaybook(pb):
			if op.Phase != phaseUnconfirmed || verifiedMachineResult(pb, ptr.Deref(kkm.Spec.ProviderID, "")) {
				return r.recordTerminal(ctx, s, kkm, pb, pod)
			}
		case op.Phase == phaseCancelling || op.Phase == phaseUnconfirmed:
		case cancel || !pb.DeletionTimestamp.IsZero():
			op.Phase = phaseCancelling
			if !cancel {
				op.FailureReason, op.FailureMessage = "Cancelled", "The Playbook was deleted before the operation completed"
			}
			return reconcile.Result{RequeueAfter: time.Millisecond}, nil
		case pb.Annotations[dispatchCancelledAnnotation] != "":
			return r.unconfirmed(ctx, s, kkm, "Attempt closed without a verified result")
		case dispatchTimedOut(pb, r.now(), machineAttemptTimeout):
			return r.unconfirmed(ctx, s, kkm, "The executor exceeded the attempt deadline")
		case pod == nil && (executionStarted(pb, pod) || dispatchTimedOut(pb, r.now(), podCreateGrace)) || pod != nil && podExited(pod):
			return r.unconfirmed(ctx, s, kkm, "The executor exited or disappeared without a result")
		default:
			return reconcile.Result{RequeueAfter: machinePoll}, nil
		}
	}

	if op.Phase == phaseVerified && op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision && !cancel {
		setDeliveredHealth(kkm, s)
	}
	if op.Phase == phaseUnconfirmed {
		machineNotReady(kkm, op.FailureReason, op.FailureMessage)
	}
	closeAttempt := cancel || !pb.DeletionTimestamp.IsZero() || op.Phase == phaseUnconfirmed ||
		op.Phase == phaseCancelling || op.Phase == phaseNeverStarted || pb.Annotations[dispatchCancelledAnnotation] != ""
	if !closeAttempt && terminalPlaybook(pb) && pod != nil && !podExited(pod) && !dispatchTimedOut(pb, r.now(), machineAttemptTimeout) {
		return reconcile.Result{RequeueAfter: machinePoll}, nil
	}
	var revocationsPending bool
	durable := func(ctx context.Context, current *kkcorev1.Playbook, pending []capkkinfrav1beta1.PendingRevocationRef) error {
		revocationsPending = len(pending) != 0
		if err := r.changeBinding(ctx, s, kkm, func(b *capkkinfrav1beta1.InventoryHostBinding) {
			b.PendingRevocations = slices.DeleteFunc(b.PendingRevocations, func(ref capkkinfrav1beta1.PendingRevocationRef) bool {
				return ref.PlaybookUID == pb.UID && ref.OperationID == op.OperationID && ref.Attempt == op.Attempt
			})
			b.PendingRevocations = append(b.PendingRevocations, pending...)
		}); err != nil {
			return err
		}
		if op.Phase == phaseCancelling {
			latest, err := d.readPod(ctx, current)
			if err != nil {
				return err
			}
			if executionStarted(current, latest) {
				_, err := r.unconfirmed(ctx, s, kkm, "Cancelled execution may have mutated the host")
				if err != nil {
					return err
				}
			} else {
				op.Phase = phaseNeverStarted
			}
			return errPersistCancellation
		}
		return nil
	}
	done, err := d.ReconcileManagedPlaybookCleanup(ctx, kkm, pb, op.Phase, closeAttempt ||
		terminalPlaybook(pb) && dispatchTimedOut(pb, r.now(), machineAttemptTimeout), attemptRefs(s.binding, pb), durable)
	if errors.Is(err, errPersistCancellation) {
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	if !done || revocationsPending {
		return reconcile.Result{RequeueAfter: machinePoll}, nil
	}
	return r.advanceStoppedAttempt(ctx, s, kkm, cancel)
}

func (r *KKMachineReconciler) checkMachineDispatch(ctx context.Context, reader client.Reader,
	expected *machineScope, kkm *capkkinfrav1beta1.KKMachine, pb *kkcorev1.Playbook,
) error {
	current := &capkkinfrav1beta1.KKMachine{}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(kkm), current); err != nil {
		return err
	}
	if current.UID != kkm.UID || !reflect.DeepEqual(current.Spec.Operation, kkm.Spec.Operation) ||
		!controllerutil.ContainsFinalizer(current, capkkinfrav1beta1.KKMachineFinalizer) {
		return errDispatchBlocked
	}
	cleanup := current.Spec.Operation.Action == capkkinfrav1beta1.KKMachineOperationActionCleanup
	if cleanup == current.DeletionTimestamp.IsZero() {
		return errDispatchBlocked
	}
	s, err := getMachineScope(ctx, reader, current)
	if err != nil {
		return err
	}
	if s.inventory == nil || s.inventory.UID != expected.inventory.UID || !sameBinding(s.binding, expected.binding, kkm.UID) ||
		checkProviderIdentity(s, current) != nil || s.binding.HandoverAudit != nil {
		return errMachineIdentity
	}
	if s.paused(current) || (!cleanup && (!r.canProvision(s.binding, current.Spec.Operation, current) ||
		!s.cluster.DeletionTimestamp.IsZero() || !s.kkcluster.DeletionTimestamp.IsZero() ||
		!s.machine.DeletionTimestamp.IsZero() || !s.inventory.DeletionTimestamp.IsZero())) ||
		(cleanup && s.binding.State == capkkinfrav1beta1.InventoryHostBindingReclaiming) {
		return errDispatchBlocked
	}
	in, err := machineAttemptInputs(ctx, reader, s, current, current.Spec.Operation.Action)
	if err != nil {
		return err
	}
	if in.digest != current.Spec.Operation.InputDigest {
		return errDispatchBlocked
	}
	expectedConfig := &kkcorev1.Config{}
	data, err := marshalMachineAttemptConfig(in.config, current.Spec.Operation.BindingID, current.Spec.Operation.OperationID)
	if err != nil {
		return err
	}
	expectedConfig.Spec.Raw = data
	actualConfig := pb.Spec.Config.DeepCopy()
	if !reflect.DeepEqual(expectedConfig.Value(), actualConfig.Value()) {
		return errAttemptIdentity
	}
	scope := &clusterScope{Request: reconcile.Request{NamespacedName: client.ObjectKey{Namespace: kkm.Namespace, Name: s.clusterName}}}
	vols, mounts := scope.getVolumeMounts(ctx, in.mounts)
	ref := pb.Spec.InventoryRef
	if !slices.EqualFunc(vols, pb.Spec.Volumes, func(a, b corev1.Volume) bool { return reflect.DeepEqual(a, b) }) ||
		!slices.EqualFunc(mounts, pb.Spec.VolumeMounts, func(a, b corev1.VolumeMount) bool { return reflect.DeepEqual(a, b) }) ||
		ref == nil || ref.UID != s.inventory.UID || ref.Name != s.inventory.Name || ref.Namespace != s.inventory.Namespace ||
		pb.Spec.Project != (kkcorev1.PlaybookProject{Addr: _const.LoadCAPKKRuntimeConfig().ProjectDir}) ||
		len(pb.Spec.Tags) != 0 || len(pb.Spec.SkipTags) != 0 {
		return errAttemptIdentity
	}
	return nil
}

func dispatchTimedOut(pb *kkcorev1.Playbook, now time.Time, limit time.Duration) bool {
	return !pb.CreationTimestamp.IsZero() && !now.Before(pb.CreationTimestamp.Add(limit))
}

func (r *KKMachineReconciler) recordTerminal(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, pb *kkcorev1.Playbook, pod *corev1.Pod) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	if verifiedMachineResult(pb, ptr.Deref(kkm.Spec.ProviderID, "")) {
		now := metav1.NewTime(r.now())
		op.Phase, op.LastVerifiedAt, op.FailureReason, op.FailureMessage = phaseVerified, &now, "", ""
		if op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision {
			setDeliveredHealth(kkm, s)
		}
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	if executableFailure := pb.Status.Phase == kkcorev1.PlaybookPhaseFailed; executableFailure && !executionStarted(pb, pod) {
		if reason := configurationFailure(pb); reason != "" {
			op.Phase, op.FailureReason, op.FailureMessage = phaseConfig, reason, "Executor preflight rejected the operation inputs"
			machineNotReady(kkm, op.FailureReason, op.FailureMessage)
			return reconcile.Result{RequeueAfter: time.Millisecond}, nil
		}
	}
	if op.Action == capkkinfrav1beta1.KKMachineOperationActionCleanup && pb.Status.Phase == kkcorev1.PlaybookPhaseFailed &&
		(executionStarted(pb, pod) || pb.Status.FailureReason != "TransientFailure") {
		result, err := r.quarantine(ctx, s, kkm, capkkinfrav1beta1.KKMachineCleanupFailedReason, "Executor did not verify host cleanup")
		result.RequeueAfter = time.Millisecond
		return result, err
	}
	if pb.Status.Phase == kkcorev1.PlaybookPhaseFailed && !executionStarted(pb, pod) &&
		pb.Status.FailureReason == "TransientFailure" {
		op.Phase = phaseTransient
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	result, err := r.unconfirmed(ctx, s, kkm, "The executor did not return a verified result for this binding and operation")
	result.RequeueAfter = time.Millisecond
	return result, err
}

func configurationFailure(pb *kkcorev1.Playbook) string {
	for _, reason := range []string{
		capkkinfrav1beta1.KKMachineInvalidConfigurationReason,
		capkkinfrav1beta1.KKMachineInvalidBootstrapDataReason,
		capkkinfrav1beta1.KKMachineInvalidTargetReason,
	} {
		if string(pb.Status.FailureReason) == reason || strings.Contains(pb.Status.FailureMessage, reason+":") {
			return reason
		}
	}
	return ""
}

func (r *KKMachineReconciler) advanceStoppedAttempt(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine,
	cancel bool,
) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	if s.paused(kkm) {
		return reconcile.Result{}, nil
	}
	if op.Phase == phaseUnconfirmed {
		pb, err := r.operationPlaybook(ctx, kkm)
		if err != nil {
			return reconcile.Result{}, err
		}
		return r.tryRecovery(ctx, s, kkm, pb)
	}
	if op.Phase == phaseVerified || cancel {
		return reconcile.Result{}, nil
	}
	if request, ok := r.authorizedRecovery(kkm); ok && request.Action == "retry" {
		pb, err := r.operationPlaybook(ctx, kkm)
		if err != nil {
			return reconcile.Result{}, err
		}
		return r.tryRecovery(ctx, s, kkm, pb)
	}
	switch op.Phase {
	case phaseConfig:
		in, err := machineAttemptInputs(ctx, r.reader(), s, kkm, op.Action)
		if err != nil {
			return r.handleAttemptError(ctx, s, kkm, err)
		}
		if op.InputDigest == in.digest {
			machineNotReady(kkm, op.FailureReason, op.FailureMessage)
			return reconcile.Result{}, nil
		}
		nextAttempt(op)
		op.InputDigest = in.digest
		if op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision {
			saveCleanupConfig(kkm, s, in)
		}
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	case phaseNeverStarted:
		if op.FailureReason == "Cancelled" {
			machineNotReady(kkm, op.FailureReason, op.FailureMessage)
			return reconcile.Result{}, nil
		}
		nextAttempt(op)
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	case phaseTransient, phaseRetryWait:
		return r.retryTransient(kkm)
	default:
		return reconcile.Result{}, nil
	}
}

func (r *KKMachineReconciler) retryTransient(kkm *capkkinfrav1beta1.KKMachine) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	now := r.now()
	first := now
	if raw := kkm.Annotations[retryStartedAnnotation]; raw != "" {
		var err error
		first, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return reconcile.Result{}, errors.Wrap(err, "decode persisted retry start")
		}
	}
	deadline := first.Add(maxRetryElapsed)
	exhausted := func() (reconcile.Result, error) {
		op.NextRetryAt = nil
		op.FailureReason, op.FailureMessage = "RetryBudgetExhausted", "The pre-mutation retry budget is exhausted"
		machineNotReady(kkm, op.FailureReason, op.FailureMessage)
		return reconcile.Result{}, nil
	}
	if op.RetryRequestID != "" || !now.Before(deadline) || op.FailureReason == "RetryBudgetExhausted" {
		return exhausted()
	}
	if op.NextRetryAt == nil {
		if op.RetryCount >= maxMachineRetries {
			return exhausted()
		}
		delay := machinePoll << op.RetryCount
		if !now.Add(delay).Before(deadline) {
			return exhausted()
		}
		setAnnotation(kkm, retryStartedAnnotation, first.UTC().Format(time.RFC3339Nano))
		op.RetryCount++
		op.NextRetryAt = ptr.To(metav1.NewTime(now.Add(delay)))
		op.Phase = phaseRetryWait
		machineNotReady(kkm, "RetryScheduled", "A pre-mutation failure will be retried")
		return reconcile.Result{RequeueAfter: delay}, nil
	}
	if wait := op.NextRetryAt.Sub(now); wait > 0 {
		return reconcile.Result{RequeueAfter: wait}, nil
	}
	nextAttempt(op)
	return reconcile.Result{RequeueAfter: time.Millisecond}, nil
}

func nextAttempt(op *capkkinfrav1beta1.KKMachineOperationRecord) {
	op.Attempt++
	op.PlaybookName, op.PlaybookUID, op.Phase = "", "", phaseIntent
	op.NextRetryAt, op.LastVerifiedAt = nil, nil
	op.FailureReason, op.FailureMessage = "", ""
}

func (r *KKMachineReconciler) reconcileDelete(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	if s.inventory == nil {
		if !s.paused(kkm) && (kkm.Annotations[neverStartedAnnotation] == string(kkm.UID) ||
			(op == nil && kkm.Spec.ProviderID == nil && kkm.Spec.CleanupInfo == nil && !hasLegacyPlaybook(kkm))) {
			controllerutil.RemoveFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer)
			return reconcile.Result{}, nil
		}
		return r.unconfirmed(ctx, s, kkm, "No verified binding is available for retirement")
	}
	if err := checkProviderIdentity(s, kkm); err != nil {
		machineNotReady(kkm, capkkinfrav1beta1.KKMachineIdentityConflictReason, err.Error())
		return reconcile.Result{}, nil
	}
	if s.binding.HandoverAudit != nil {
		if !s.paused(kkm) && s.binding.State == capkkinfrav1beta1.InventoryHostBindingQuarantined &&
			len(s.binding.PendingRevocations) == 0 && s.binding.HandoverAudit.OperationID != "" &&
			op != nil && op.OperationID == s.binding.HandoverAudit.OperationID {
			controllerutil.RemoveFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer)
		}
		return reconcile.Result{}, nil
	}
	if op == nil {
		if hasLegacyPlaybook(kkm) || delivered(kkm) || kkm.Status.Ready || s.binding.ProvisionedAt != nil ||
			s.binding.State != capkkinfrav1beta1.InventoryHostBindingReserved {
			return r.unconfirmed(ctx, s, kkm, "Historical host changes cannot be verified")
		}
		var history kkcorev1.PlaybookList
		if err := r.reader().List(ctx, &history, client.InNamespace(kkm.Namespace)); err != nil {
			return reconcile.Result{}, err
		}
		for i := range history.Items {
			if hasOwner(&history.Items[i], kkm) {
				return r.unconfirmed(ctx, s, kkm, "A Playbook exists without a persisted operation")
			}
		}
		return r.releaseUnstarted(ctx, s, kkm)
	}
	if op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision {
		result, err := r.reconcileAttempt(ctx, s, kkm, true)
		if err != nil || result.RequeueAfter > 0 || s.paused(kkm) {
			return result, err
		}
		switch op.Phase {
		case phaseVerified:
			return r.ensureMachineAttempt(ctx, s, kkm, capkkinfrav1beta1.KKMachineOperationActionCleanup)
		case phaseNeverStarted, phaseConfig, phaseTransient, phaseRetryWait:
			if !delivered(kkm) && s.binding.ProvisionedAt == nil && s.binding.Quarantine == nil && !hasLegacyPlaybook(kkm) {
				return r.releaseUnstarted(ctx, s, kkm)
			}
		}
		return reconcile.Result{}, nil
	}
	if op.Action != capkkinfrav1beta1.KKMachineOperationActionCleanup {
		return r.unconfirmed(ctx, s, kkm, "Unknown retirement operation")
	}
	if op.Phase == phaseIntent {
		pb, err := r.operationPlaybook(ctx, kkm)
		if err != nil {
			return r.handleAttemptError(ctx, s, kkm, err)
		}
		if pb != nil {
			recordPlaybook(op, pb)
			return reconcile.Result{RequeueAfter: time.Millisecond}, nil
		}
		if s.paused(kkm) {
			return reconcile.Result{}, nil
		}
		return r.ensureMachineAttempt(ctx, s, kkm, op.Action)
	}
	result, err := r.reconcileAttempt(ctx, s, kkm, false)
	if err != nil || result.RequeueAfter > 0 || s.paused(kkm) {
		return result, err
	}
	if op.Phase == phaseVerified {
		e := s.binding.CleanupEvidence
		if s.binding.State == capkkinfrav1beta1.InventoryHostBindingReclaiming && e != nil &&
			e.BindingID == op.BindingID && e.OperationID == op.OperationID && e.Attempt == op.Attempt &&
			e.PlaybookUID == op.PlaybookUID && !e.VerifiedAt.IsZero() && len(s.binding.PendingRevocations) == 0 {
			controllerutil.RemoveFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer)
		} else {
			machineNotReady(kkm, "WaitingForReclaiming", "Waiting for Inventory to persist the verified cleanup evidence")
		}
	}
	return reconcile.Result{}, nil
}

func hasLegacyPlaybook(kkm *capkkinfrav1beta1.KKMachine) bool {
	return kkm.Annotations[capkkinfrav1beta1.AddNodePlaybookAnnotation] != "" ||
		kkm.Annotations[capkkinfrav1beta1.DeleteNodePlaybookAnnotation] != ""
}

func (r *KKMachineReconciler) releaseUnstarted(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine) (reconcile.Result, error) {
	if s.paused(kkm) || len(s.binding.PendingRevocations) != 0 {
		return reconcile.Result{}, nil
	}
	if kkm.Annotations[neverStartedAnnotation] != string(kkm.UID) {
		setAnnotation(kkm, neverStartedAnnotation, string(kkm.UID))
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	// Check the current pause and binding again before releasing the reservation.
	current := &capkkinfrav1beta1.KKMachine{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(kkm), current); err != nil {
		return reconcile.Result{}, err
	}
	if current.UID != kkm.UID || current.ResourceVersion != kkm.ResourceVersion || current.DeletionTimestamp.IsZero() {
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	fresh, err := getMachineScope(ctx, r.reader(), current)
	if err != nil {
		return r.handleAttemptError(ctx, s, kkm, err)
	}
	if fresh.paused(current) {
		return reconcile.Result{}, nil
	}
	inv := fresh.inventory
	if inv == nil || inv.UID != s.inventory.UID || !sameBinding(fresh.binding, s.binding, kkm.UID) {
		return r.unconfirmed(ctx, s, kkm, "The reservation changed before it could be revoked")
	}
	if fresh.binding.Quarantine != nil || fresh.binding.HandoverAudit != nil || fresh.binding.ProvisionedAt != nil ||
		len(fresh.binding.PendingRevocations) != 0 ||
		(fresh.binding.State != capkkinfrav1beta1.InventoryHostBindingReserved && fresh.binding.State != capkkinfrav1beta1.InventoryHostBindingProvisioning) {
		return r.unconfirmed(ctx, s, kkm, "The reservation is no longer eligible for direct revocation")
	}
	delete(fresh.inventorySpec.Bindings, fresh.binding.HostName)
	if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(inv, fresh.inventorySpec); err != nil {
		return reconcile.Result{}, err
	}
	for _, name := range []string{getControlPlaneGroupName(), getWorkerGroupName(), defaultClusterGroup} {
		if group, ok := inv.Spec.Groups[name]; ok {
			group.Hosts = slices.DeleteFunc(group.Hosts, func(host string) bool { return host == fresh.binding.HostName })
			inv.Spec.Groups[name] = group
		}
	}
	if err := r.Update(ctx, inv); err != nil {
		return reconcile.Result{}, err
	}
	controllerutil.RemoveFinalizer(kkm, capkkinfrav1beta1.KKMachineFinalizer)
	return reconcile.Result{}, nil
}

func (r *KKMachineReconciler) revokeMissingPlaybook(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine) (reconcile.Result, error) {
	op := kkm.Spec.Operation
	name := ManagedPlaybookName(kkm, string(op.Action), op.OperationID, op.Attempt)
	pb := &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Namespace: kkm.Namespace, Name: name, UID: op.PlaybookUID}}
	if err := setMachinePlaybookIdentity(pb, kkm, r.Scheme(), &capkkinfrav1beta1.PlaybookCAPKKMetadata{
		OperationID: op.OperationID, Action: string(op.Action), InputDigest: op.InputDigest, Attempt: op.Attempt,
	}); err != nil {
		return reconcile.Result{}, err
	}
	podKey := client.ObjectKey{Namespace: kkm.Namespace, Name: managedPodName(pb)}
	pod := &corev1.Pod{}
	podErr := r.reader().Get(ctx, podKey, pod)
	if podErr == nil {
		if pb.UID == "" || pod.UID == "" || !ownerref.HasControllerOwner(pod, pb) ||
			pod.Labels[executorpod.ExecutorPlaybookUIDLabel] != string(pb.UID) ||
			pod.Spec.ServiceAccountName != name {
			podErr = errAttemptIdentity
		} else if pod.DeletionTimestamp.IsZero() {
			podErr = client.IgnoreNotFound(r.Delete(ctx, pod, client.Preconditions{UID: &pod.UID}))
		}
	} else if apierrors.IsNotFound(podErr) {
		podErr = nil
	}
	var completed []capkkinfrav1beta1.PendingRevocationRef
	var revokeErr error
	refs := slices.Clone(s.binding.PendingRevocations)
	for _, obj := range attemptResources(pb) {
		if err := r.reader().Get(ctx, client.ObjectKeyFromObject(obj), obj); err == nil && ownedAttemptResource(obj, pb) {
			ref := attemptResourceRef(pb, obj)
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		} else if err != nil && !apierrors.IsNotFound(err) {
			revokeErr = errors.Join(revokeErr, err)
		}
	}
	for _, ref := range refs {
		if ref.PlaybookUID != op.PlaybookUID || ref.OperationID != op.OperationID || ref.Attempt != op.Attempt {
			continue
		}
		pending, err := r.dispatcher().RevokeAttemptResources(ctx, pb, []capkkinfrav1beta1.PendingRevocationRef{ref})
		if len(pending) == 0 {
			completed = append(completed, ref)
		}
		revokeErr = errors.Join(revokeErr, err)
	}
	if len(completed) != 0 {
		revokeErr = errors.Join(revokeErr, r.changeBinding(ctx, s, kkm, func(b *capkkinfrav1beta1.InventoryHostBinding) {
			b.PendingRevocations = slices.DeleteFunc(b.PendingRevocations, func(ref capkkinfrav1beta1.PendingRevocationRef) bool {
				return slices.Contains(completed, ref)
			})
		}))
	}
	if podErr == nil && pod.UID == "" && len(refs) == 0 && revokeErr == nil {
		return reconcile.Result{}, nil
	}
	return reconcile.Result{RequeueAfter: machinePoll}, errors.Join(revokeErr, podErr)
}

func (r *KKMachineReconciler) authorizedRecovery(kkm *capkkinfrav1beta1.KKMachine) (machineRecoveryGrant, bool) {
	var request machineRecoveryGrant
	op := kkm.Spec.Operation
	if op == nil || json.Unmarshal([]byte(kkm.Annotations[recoveryRequestAnnotation]), &request) != nil ||
		request.Namespace != kkm.Namespace || request.MachineUID != kkm.UID || request.BindingID != op.BindingID ||
		request.OperationID != op.OperationID || request.Attempt != op.Attempt || strings.TrimSpace(request.Actor) == "" ||
		strings.TrimSpace(request.RequestID) == "" || request.RequestID == kkm.Annotations[consumedRecoveryAnnotation] ||
		request.Action != "retry" && request.Action != "handover" {
		return request, false
	}
	if request.Action == "handover" && (strings.TrimSpace(request.Reason) == "" || strings.TrimSpace(request.AuditRef) == "") {
		return request, false
	}
	return request, slices.Contains(r.recoveryGrants, request)
}

func (r *KKMachineReconciler) tryRecovery(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, pb *kkcorev1.Playbook) (reconcile.Result, error) {
	if s.paused(kkm) || len(s.binding.PendingRevocations) != 0 || s.binding.HandoverAudit != nil {
		return reconcile.Result{}, nil
	}
	request, ok := r.authorizedRecovery(kkm)
	if !ok {
		if kkm.Annotations[recoveryRequestAnnotation] != "" && request.RequestID != kkm.Annotations[consumedRecoveryAnnotation] {
			machineNotReady(kkm, "RecoveryNotAuthorized", "The request does not match an approved operator, binding, operation and attempt")
		}
		return reconcile.Result{}, nil
	}
	op := kkm.Spec.Operation
	pod := &corev1.Pod{}
	name := ManagedPlaybookName(kkm, string(op.Action), op.OperationID, op.Attempt)
	err := r.reader().Get(ctx, client.ObjectKey{Namespace: kkm.Namespace, Name: name + "-pod"}, pod)
	if !apierrors.IsNotFound(err) {
		return reconcile.Result{RequeueAfter: machinePoll}, err
	}
	if pb != nil && (controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer) ||
		!terminalPlaybook(pb) && pb.Annotations[dispatchCancelledAnnotation] == "") {
		return reconcile.Result{RequeueAfter: machinePoll}, nil
	}
	if request.Action == "retry" {
		if !kkm.DeletionTimestamp.IsZero() && op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision || delivered(kkm) && op.Action == capkkinfrav1beta1.KKMachineOperationActionProvision {
			return reconcile.Result{}, nil
		}
		nextAttempt(op)
		op.RetryRequestID = request.RequestID
		// A manually granted attempt does not reset the automatic budget.
		setAnnotation(kkm, consumedRecoveryAnnotation, request.RequestID)
		return reconcile.Result{RequeueAfter: time.Millisecond}, nil
	}
	if kkm.DeletionTimestamp.IsZero() || op.Phase != phaseUnconfirmed ||
		s.binding.State != capkkinfrav1beta1.InventoryHostBindingQuarantined {
		return reconcile.Result{}, nil
	}
	if err := r.persistHandover(ctx, s, kkm, request); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{RequeueAfter: time.Millisecond}, nil
}

func (r *KKMachineReconciler) persistHandover(ctx context.Context, s *machineScope, kkm *capkkinfrav1beta1.KKMachine, request machineRecoveryGrant) error {
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	id, err := operationDigest(request)
	if err != nil {
		return err
	}
	// Retain the non-reuse audit independently of both the machine and the Inventory.
	// A Secret is used because CAPKK's existing management role can create it.
	record := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: kkm.Namespace, Name: "capkk-handover-" + id[:32]},
		Immutable:  ptr.To(true), Type: "kubekey.kubesphere.io/handover-audit",
		Data: map[string][]byte{"audit": data},
	}
	if err := r.Create(ctx, record); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return err
		}
		existing := &corev1.Secret{}
		if err := r.reader().Get(ctx, client.ObjectKeyFromObject(record), existing); err != nil {
			return err
		}
		if !ptr.Deref(existing.Immutable, false) || existing.Type != record.Type ||
			len(existing.OwnerReferences) != 0 || !existing.DeletionTimestamp.IsZero() || !reflect.DeepEqual(record.Data, existing.Data) {
			return errAttemptIdentity
		}
	}
	return r.changeBinding(ctx, s, kkm, func(b *capkkinfrav1beta1.InventoryHostBinding) {
		b.State = capkkinfrav1beta1.InventoryHostBindingQuarantined
		b.HandoverAudit = &capkkinfrav1beta1.HostHandoverAudit{
			OperationID: request.OperationID, Actor: request.Actor, Reason: request.Reason,
			AuditRef: request.AuditRef, HandedOverAt: metav1.NewTime(r.now()),
		}
	})
}
