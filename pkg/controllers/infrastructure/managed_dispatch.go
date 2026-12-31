package infrastructure

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

const (
	dispatchCancelledAnnotation = core.PlaybookCancelledAnnotation
	attemptResourceLabel        = "infrastructure.cluster.x-k8s.io/capkk-attempt"
	managementCluster           = "management"
)

var (
	errDispatchBlocked = errors.New("managed dispatch blocked")
	errAttemptIdentity = errors.New("managed attempt identity does not match")
	errBootstrapInput  = errors.New("InvalidBootstrapData")
	errManagedConfig   = errors.New("InvalidConfiguration")
)

// ManagedDispatcher prepares and revokes management-cluster authorization for an attempt.
type ManagedDispatcher struct {
	Client        client.Client
	APIReader     client.Reader
	Scheme        *runtime.Scheme
	Config        executorpod.ExecutorPodConfig
	VerifyWebhook func(context.Context, client.Reader) error
}

// ManagedPlaybookName is stable across restarts. A replacement owner has a different UID.
func ManagedPlaybookName(owner client.Object, action, operationID string, attempt int32) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s\x00%s\x00%d",
		owner.GetNamespace(), owner.GetName(), owner.GetUID(), action, operationID, attempt))
	return fmt.Sprintf("capkk-%x", sum[:20])
}

func managedPodName(pb *kkcorev1.Playbook) string { return pb.Name + "-pod" }

func setManagedMetadata(pb *kkcorev1.Playbook, m *capkkinfrav1beta1.PlaybookCAPKKMetadata) error {
	kkcorev1.SetSource(pb, kkcorev1.SourceCapkk)
	controllerutil.AddFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer)
	if pb.Labels == nil {
		pb.Labels = make(map[string]string)
	}
	pb.Labels[capkkinfrav1beta1.LabelCAPKKOwnerKind] = m.OwnerKind
	pb.Labels[capkkinfrav1beta1.LabelCAPKKOwnerName] = labelValue(m.OwnerName)
	pb.Labels[capkkinfrav1beta1.LabelCAPKKAction] = m.Action
	pb.Labels[capkkinfrav1beta1.LabelCAPKKTargetHost] = labelValue(m.TargetHost)
	return capkkinfrav1beta1.SetPlaybookCAPKKMetadata(pb, m)
}

func labelValue(name string) string {
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%x", sum[:20])
}

func (d *ManagedDispatcher) prepare(ctx context.Context, pb *kkcorev1.Playbook) error {
	if err := executorpod.ValidateExecutorPodConfig(d.Config); err != nil {
		return errors.Mark(err, errManagedConfig)
	}
	if d.VerifyWebhook != nil {
		if err := d.VerifyWebhook(ctx, d.APIReader); err != nil {
			return errors.Mark(err, errManagedConfig)
		}
	}
	if err := validateAttemptMounts(pb); err != nil {
		return errors.Mark(err, errManagedConfig)
	}
	for _, obj := range attemptResources(pb) {
		if err := d.ensureAttemptResource(ctx, pb, obj); err != nil {
			return err
		}
	}
	return nil
}

// revokePrepared removes a grant when the owner check fails before publication.
func (d *ManagedDispatcher) revokePrepared(ctx context.Context, pb *kkcorev1.Playbook) error {
	var err error
	var refs []capkkinfrav1beta1.PendingRevocationRef
	for _, obj := range attemptResources(pb) {
		if getErr := d.APIReader.Get(ctx, client.ObjectKeyFromObject(obj), obj); getErr == nil {
			if ownedAttemptResource(obj, pb) {
				refs = append(refs, attemptResourceRef(pb, obj))
			}
		} else {
			err = errors.Join(err, client.IgnoreNotFound(getErr))
		}
	}
	_, revokeErr := d.RevokeAttemptResources(ctx, pb, refs)
	return errors.Join(err, revokeErr)
}

func (d *ManagedDispatcher) publish(ctx context.Context, owner client.Object, desired *kkcorev1.Playbook) (*kkcorev1.Playbook, error) {
	pb := &kkcorev1.Playbook{}
	key := client.ObjectKeyFromObject(desired)
	if err := d.Client.Create(ctx, desired); err == nil {
		return desired, nil
	} else if !apierrors.IsAlreadyExists(err) {
		return nil, err
	}
	if err := d.APIReader.Get(ctx, key, pb); err != nil {
		return nil, err
	}
	if !ownedManagedPlaybook(pb, owner) || !sameAttemptSpec(pb, desired) {
		return nil, errAttemptIdentity
	}
	return pb, nil
}

func setMachinePlaybookIdentity(pb *kkcorev1.Playbook, owner client.Object, scheme *runtime.Scheme, m *capkkinfrav1beta1.PlaybookCAPKKMetadata) error {
	if owner.GetUID() == "" || m.OperationID == "" || m.InputDigest == "" || m.Action == "" || m.Attempt < 1 {
		return errAttemptIdentity
	}
	gvk, err := apiutil.GVKForObject(owner, scheme)
	if err != nil {
		return err
	}
	pb.Name = ManagedPlaybookName(owner, m.Action, m.OperationID, m.Attempt)
	pb.Namespace = owner.GetNamespace()
	pb.Spec.ServiceAccountName = pb.Name
	m.OwnerKind, m.OwnerName, m.OwnerUID = gvk.Kind, owner.GetName(), owner.GetUID()
	if err := controllerutil.SetControllerReference(owner, pb, scheme); err != nil {
		return err
	}
	return setManagedMetadata(pb, m)
}

func ownedManagedPlaybook(pb *kkcorev1.Playbook, owner client.Object) bool {
	m, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	ref := metav1.GetControllerOfNoCopy(pb)
	return err == nil && pb.UID != "" && kkcorev1.SourceOf(pb) == kkcorev1.SourceCapkk && m != nil &&
		ref != nil && m.OwnerKind == ref.Kind && m.OwnerName == ref.Name && m.OwnerUID == ref.UID &&
		ownerref.HasControllerOwner(pb, owner) && (m.OwnerKind == "Inventory" && ownedInventoryCheck(pb, owner) ||
		m.OwnerKind == "KKMachine" && pb.Name == ManagedPlaybookName(owner, m.Action, m.OperationID, m.Attempt))
}

func sameAttemptSpec(a, b *kkcorev1.Playbook) bool {
	am, aerr := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(a)
	bm, berr := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(b)
	if aerr != nil || berr != nil || am == nil || bm == nil || *am != *bm {
		return false
	}
	as, bs := a.Spec.DeepCopy(), b.Spec.DeepCopy()
	if !reflect.DeepEqual(as.Config.Value(), bs.Config.Value()) {
		return false
	}
	as.Config, bs.Config = kkcorev1.Config{}, kkcorev1.Config{}
	return reflect.DeepEqual(as, bs)
}

// VerifyManagedStatusWebhook checks the fail-closed status admission rule.
func VerifyManagedStatusWebhook(ctx context.Context, reader client.Reader) error {
	cfg := &admissionv1.ValidatingWebhookConfiguration{}
	if err := reader.Get(ctx, client.ObjectKey{Name: "validate-capkk"}, cfg); err != nil {
		return errors.Wrap(err, "get CAPKK status admission configuration")
	}
	for _, hook := range cfg.Webhooks {
		service := hook.ClientConfig.Service
		if ptr.Deref(hook.FailurePolicy, admissionv1.Ignore) != admissionv1.Fail ||
			hook.Name != "status.playbook.capkk.kubesphere.io" ||
			service == nil || service.Name != "capkk-webhook-service" || service.Namespace == "" ||
			ptr.Deref(service.Path, "") != "/validate-kubekey-kubesphere-io-v1-playbook-status" ||
			hook.ClientConfig.URL != nil || len(hook.MatchConditions) != 0 ||
			!emptyLabelSelector(hook.ObjectSelector) || !emptyLabelSelector(hook.NamespaceSelector) {
			continue
		}
		for _, rule := range hook.Rules {
			if (slices.Contains(rule.Operations, admissionv1.Update) || slices.Contains(rule.Operations, admissionv1.OperationAll)) &&
				coversRuleValue(rule.APIGroups, kkcorev1.SchemeGroupVersion.Group) &&
				coversRuleValue(rule.APIVersions, kkcorev1.SchemeGroupVersion.Version) &&
				(slices.Contains(rule.Resources, "playbooks/status") || slices.Contains(rule.Resources, "playbooks/*") ||
					slices.Contains(rule.Resources, "*/status") || slices.Contains(rule.Resources, "*/*")) &&
				ptr.Deref(rule.Scope, admissionv1.AllScopes) != admissionv1.ClusterScope {
				return nil
			}
		}
	}
	return errors.New("validate-capkk does not enforce admission on managed playbooks/status updates")
}

func coversRuleValue(values []string, value string) bool {
	return slices.Contains(values, value) || slices.Contains(values, "*")
}

func emptyLabelSelector(selector *metav1.LabelSelector) bool {
	return selector == nil || len(selector.MatchLabels) == 0 && len(selector.MatchExpressions) == 0
}

func validateAttemptMounts(pb *kkcorev1.Playbook) error {
	if pb.Spec.ServiceAccountName != pb.Name || path.Clean(pb.Spec.Project.Addr) != path.Clean(_const.LoadCAPKKRuntimeConfig().ProjectDir) {
		return errors.New("invalid managed project or ServiceAccount")
	}
	if ref := pb.Spec.InventoryRef; ref != nil && (ref.Name == "" || ref.Namespace != pb.Namespace ||
		ref.Kind != "Inventory" || !inAPIGroup(ref.APIVersion, kkcorev1.SchemeGroupVersion.Group)) {
		return errors.New("invalid managed Inventory reference")
	}
	add := pb.Spec.Playbook == _const.CAPKKPlaybookAddNode
	secrets := make(map[string]string)
	for _, v := range pb.Spec.Volumes {
		switch {
		case v.Secret != nil:
			switch v.Name {
			case "ssh":
				if pb.Spec.Playbook == _const.CAPKKPlaybookClusterComponents || len(v.Secret.Items) == 0 {
					return errors.New("managed SSH mounts must project selected credential keys")
				}
			case "cloud-config":
				if !add {
					return errors.New("bootstrap mounts require an add_node attempt")
				}
			case "kubeconfig", "workload-kubeconfig":
				if pb.Spec.Playbook != _const.CAPKKPlaybookClusterComponents {
					return errors.New("workload kubeconfig mounts require a component attempt")
				}
			default:
				return errors.New("unexpected managed Secret volume")
			}
			if cluster := pb.Labels["cluster.x-k8s.io/cluster-name"]; cluster != "" && v.Secret.SecretName == cluster+"-kubeconfig" {
				return errors.New("managed attempts cannot mount the admin kubeconfig")
			}
			secrets[v.Name] = v.Secret.SecretName
		case v.PersistentVolumeClaim != nil, v.EmptyDir != nil:
		default:
			return errors.New("unsupported managed volume source")
		}
	}
	if add && (pb.Spec.Playbook == _const.CAPKKPlaybookAddNode && secrets["cloud-config"] == "") {
		return errors.New("managed bootstrap Secret volumes do not match the operation")
	}
	for _, vm := range pb.Spec.VolumeMounts {
		if secrets[vm.Name] != "" && !vm.ReadOnly {
			return errors.New("managed Secret volumes must be read-only")
		}
	}
	return nil
}

func attemptResources(pb *kkcorev1.Playbook) []client.Object {
	meta := metav1.ObjectMeta{Name: pb.Name, Namespace: pb.Namespace,
		OwnerReferences: pb.OwnerReferences, Labels: map[string]string{attemptResourceLabel: pb.Name}}
	rules := []rbacv1.PolicyRule{
		{APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, Resources: []string{"playbooks"}, ResourceNames: []string{pb.Name}, Verbs: []string{"get"}},
		{APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, Resources: []string{"playbooks/status"}, ResourceNames: []string{pb.Name}, Verbs: []string{"update", "patch"}},
	}
	if ref := pb.Spec.InventoryRef; ref != nil {
		rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, Resources: []string{"inventories"}, ResourceNames: []string{ref.Name}, Verbs: []string{"get"}})
	}
	objs := []client.Object{
		&corev1.ServiceAccount{ObjectMeta: *meta.DeepCopy(), AutomountServiceAccountToken: ptr.To(true)},
		&rbacv1.Role{ObjectMeta: *meta.DeepCopy(), Rules: rules},
		&rbacv1.RoleBinding{ObjectMeta: *meta.DeepCopy(),
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: pb.Name},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: pb.Namespace, Name: pb.Name}}},
	}
	return objs
}

func (d *ManagedDispatcher) ensureAttemptResource(ctx context.Context, pb *kkcorev1.Playbook, want client.Object) error {
	got := want.DeepCopyObject().(client.Object)
	key := client.ObjectKeyFromObject(want)
	if err := d.APIReader.Get(ctx, key, got); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		if err := d.Client.Create(ctx, want); err == nil {
			if want.GetUID() == "" {
				return errAttemptIdentity
			}
			return nil
		} else if !apierrors.IsAlreadyExists(err) {
			return err
		}
		if err := d.APIReader.Get(ctx, key, got); err != nil {
			return err
		}
	}
	if !validAttemptResource(pb, want, got) {
		return errAttemptIdentity
	}
	want.SetUID(got.GetUID())
	return nil
}

func validAttemptResource(pb *kkcorev1.Playbook, want, got client.Object) bool {
	if !ownedAttemptResource(got, pb) || !got.GetDeletionTimestamp().IsZero() {
		return false
	}
	switch v := got.(type) {
	case *corev1.ServiceAccount:
		if !ptr.Deref(v.AutomountServiceAccountToken, false) || len(v.Secrets) != 0 || len(v.ImagePullSecrets) != 0 {
			return false
		}
	case *rbacv1.Role:
		if !reflect.DeepEqual(v.Rules, want.(*rbacv1.Role).Rules) {
			return false
		}
	case *rbacv1.RoleBinding:
		w := want.(*rbacv1.RoleBinding)
		if v.RoleRef != w.RoleRef || !reflect.DeepEqual(v.Subjects, w.Subjects) {
			return false
		}

	}
	return true
}

func ownedAttemptResource(obj client.Object, pb *kkcorev1.Playbook) bool {
	if obj.GetUID() == "" || obj.GetNamespace() != pb.Namespace {
		return false
	}
	if pb.UID != "" && ownerref.HasControllerOwner(obj, pb) {
		return true // Older attempts attached resources after Playbook creation.
	}
	ref, owner := metav1.GetControllerOfNoCopy(obj), metav1.GetControllerOfNoCopy(pb)
	return obj.GetLabels()[attemptResourceLabel] == pb.Name && ref != nil && owner != nil && ref.UID != "" && ref.UID == owner.UID &&
		ref.Name == owner.Name && ref.Kind == owner.Kind && inAPIGroup(ref.APIVersion, ownerGroup(owner.APIVersion))
}

func ownerGroup(apiVersion string) string {
	group, _, found := strings.Cut(apiVersion, "/")
	if found {
		return group
	}
	return ""
}

func attemptResourceRef(pb *kkcorev1.Playbook, obj client.Object) capkkinfrav1beta1.PendingRevocationRef {
	version, kind := "v1", "Secret"
	switch obj.(type) {
	case *corev1.ServiceAccount:
		kind = "ServiceAccount"
	case *rbacv1.Role:
		version, kind = rbacv1.SchemeGroupVersion.String(), "Role"
	case *rbacv1.RoleBinding:
		version, kind = rbacv1.SchemeGroupVersion.String(), "RoleBinding"
	}
	m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	return capkkinfrav1beta1.PendingRevocationRef{
		OperationID: m.OperationID, Attempt: m.Attempt, PlaybookUID: pb.UID,
		Cluster: managementCluster, APIVersion: version, Kind: kind, Namespace: obj.GetNamespace(), Name: obj.GetName(), UID: obj.GetUID(),
	}
}

func terminalPlaybook(pb *kkcorev1.Playbook) bool {
	return pb.Status.Phase == kkcorev1.PlaybookPhaseSucceeded || pb.Status.Phase == kkcorev1.PlaybookPhaseFailed
}

// A running Playbook or a started executor may already have acted on its target.
func executionStarted(pb *kkcorev1.Playbook, pod *corev1.Pod) bool {
	if pb.Status.Statistics.Total > 0 || len(pb.Status.Result.Raw) > 0 || pb.Status.Phase == kkcorev1.PlaybookPhaseRunning && pod == nil {
		return true
	}
	if pod != nil {
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.State.Running != nil || cs.State.Terminated != nil || cs.LastTerminationState.Terminated != nil {
				return true
			}
		}
		return pod.Status.Phase == corev1.PodRunning || pod.Status.Phase == corev1.PodSucceeded
	}
	return false
}

func (d *ManagedDispatcher) readPod(ctx context.Context, pb *kkcorev1.Playbook) (*corev1.Pod, error) {
	return readAttemptPod(ctx, d.APIReader, pb)
}

func readAttemptPod(ctx context.Context, reader client.Reader, pb *kkcorev1.Playbook) (*corev1.Pod, error) {
	for _, name := range []string{managedPodName(pb), pb.Name} {
		pod := &corev1.Pod{}
		err := reader.Get(ctx, client.ObjectKey{Namespace: pb.Namespace, Name: name}, pod)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if name == pb.Name && !ownerref.HasControllerOwner(pod, pb) {
			continue
		}
		if !ownerref.HasControllerOwner(pod, pb) || pod.UID == "" ||
			pod.Labels[executorpod.ExecutorPlaybookUIDLabel] != string(pb.UID) || pod.Spec.ServiceAccountName != pb.Spec.ServiceAccountName {
			return nil, errAttemptIdentity
		}
		return pod, nil
	}
	return nil, nil
}

func closeAttempt(ctx context.Context, c client.Client, pb *kkcorev1.Playbook, reason string) error {
	if pb.Annotations[dispatchCancelledAnnotation] != "" {
		return nil
	}
	before := pb.DeepCopy()
	setAnnotation(pb, dispatchCancelledAnnotation, reason)
	return c.Patch(ctx, pb, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

func setAnnotation(obj client.Object, key, value string) {
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[key] = value
	obj.SetAnnotations(annotations)
}

// RevokeAttemptResources removes only resources with the recorded UID and Playbook owner.
// The returned references are still pending and must remain on the durable owning record.
func (d *ManagedDispatcher) RevokeAttemptResources(ctx context.Context, pb *kkcorev1.Playbook, refs []capkkinfrav1beta1.PendingRevocationRef) ([]capkkinfrav1beta1.PendingRevocationRef, error) {
	var pending []capkkinfrav1beta1.PendingRevocationRef
	var allErr error
	for _, kind := range []string{"RoleBinding", "Role", "ServiceAccount", "Secret"} {
		for _, ref := range refs {
			if ref.Kind != kind {
				continue
			}
			done, err := d.revokeResource(ctx, pb, ref)
			if !done {
				pending = append(pending, ref)
			}
			allErr = errors.Join(allErr, err)
		}
	}
	for _, ref := range refs {
		switch ref.Kind {
		case "RoleBinding", "Role", "ServiceAccount", "Secret":
		default:
			pending = append(pending, ref)
			allErr = errors.Join(allErr, errors.Errorf("unsupported revocation kind %s", ref.Kind))
		}
	}
	return pending, allErr
}

func (d *ManagedDispatcher) revokeResource(ctx context.Context, pb *kkcorev1.Playbook, ref capkkinfrav1beta1.PendingRevocationRef) (bool, error) {
	var obj client.Object
	switch ref.Kind {
	case "RoleBinding":
		obj = &rbacv1.RoleBinding{}
	case "Role":
		obj = &rbacv1.Role{}
	case "ServiceAccount":
		obj = &corev1.ServiceAccount{}
	case "Secret":
		obj = &corev1.Secret{}
	}
	m, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if err != nil || m == nil || ref.UID == "" || ref.Cluster != managementCluster || ref.PlaybookUID != pb.UID ||
		ref.OperationID != m.OperationID || ref.Attempt != m.Attempt || ref.Namespace != pb.Namespace {
		return false, errAttemptIdentity
	}
	key := client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}
	if err := d.APIReader.Get(ctx, key, obj); err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	// A replacement cannot be the old resource. Never delete it.
	if obj.GetUID() != ref.UID {
		return true, nil
	}
	if !ownedAttemptResource(obj, pb) || attemptResourceRef(pb, obj) != ref {
		return false, errAttemptIdentity
	}
	if err := d.Client.Delete(ctx, obj, client.Preconditions{UID: &ref.UID}); err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	err = d.APIReader.Get(ctx, key, obj)
	return apierrors.IsNotFound(err) || err == nil && obj.GetUID() != ref.UID, client.IgnoreNotFound(err)
}

// ReconcileManagedPlaybookCleanup drains an attempt and retains its Playbook history.
func (d *ManagedDispatcher) ReconcileManagedPlaybookCleanup(ctx context.Context, owner client.Object, pb *kkcorev1.Playbook,
	reason string, cancel bool, refs []capkkinfrav1beta1.PendingRevocationRef,
	handoff func(context.Context, *kkcorev1.Playbook, []capkkinfrav1beta1.PendingRevocationRef) error,
) (bool, error) {
	current := &kkcorev1.Playbook{}
	if err := d.APIReader.Get(ctx, client.ObjectKeyFromObject(pb), current); err != nil {
		return false, err
	}
	if current.UID != pb.UID || !ownedManagedPlaybook(current, owner) || !sameAttemptSpec(current, pb) {
		return false, errAttemptIdentity
	}
	pod, err := d.readPod(ctx, current)
	if err != nil {
		return false, err
	}
	if !cancel && (!terminalPlaybook(current) || pod != nil && !podExited(pod)) {
		return false, nil
	}
	if err := closeAttempt(ctx, d.Client, current, reason); err != nil {
		return false, err
	}
	for _, obj := range attemptResources(current) {
		if err := d.APIReader.Get(ctx, client.ObjectKeyFromObject(obj), obj); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return false, err
		}
		if ownedAttemptResource(obj, current) {
			ref := attemptResourceRef(current, obj)
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	pending, revokeErr := d.RevokeAttemptResources(ctx, current, refs)
	if _, creating := current.Annotations[core.PlaybookPodCreatingAnnotation]; creating {
		return false, revokeErr
	}
	if handoff != nil {
		if err := handoff(ctx, current, pending); err != nil {
			return false, errors.Join(revokeErr, err)
		}
	}
	if pod != nil {
		if pod.DeletionTimestamp.IsZero() {
			revokeErr = errors.Join(revokeErr, client.IgnoreNotFound(d.Client.Delete(ctx, pod, client.Preconditions{UID: &pod.UID})))
		}
		return false, revokeErr
	}
	if len(pending) > 0 {
		return false, revokeErr
	}
	before := current.DeepCopy()
	if controllerutil.RemoveFinalizer(current, kkcorev1.PlaybookCompletedFinalizer) {
		return false, d.Client.Patch(ctx, current, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	}
	return true, revokeErr
}

func podExited(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// operationDigest serializes the typed, non-sensitive inputs in key order.
func operationDigest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}
