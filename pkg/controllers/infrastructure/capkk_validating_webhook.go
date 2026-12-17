package infrastructure

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
)

// +kubebuilder:webhookconfiguration:mutating=false,name=validate-capkk
// +kubebuilder:webhook:mutating=false,name=status.playbook.capkk.kubesphere.io,serviceName=capkk-webhook-service,serviceNamespace=capkk-system,path=/validate-kubekey-kubesphere-io-v1-playbook-status,failurePolicy=fail,sideEffects=None,groups=kubekey.kubesphere.io,resources=playbooks/status,verbs=update,versions=v1,admissionReviewVersions=v1
// +kubebuilder:webhook:mutating=false,name=validate.playbook.capkk.kubesphere.io,serviceName=capkk-webhook-service,serviceNamespace=capkk-system,path=/validate-kubekey-kubesphere-io-v1-playbook,failurePolicy=fail,sideEffects=None,groups=kubekey.kubesphere.io,resources=playbooks,verbs=create;update,versions=v1,admissionReviewVersions=v1
// +kubebuilder:webhook:mutating=false,name=validate.inventory.capkk.kubesphere.io,serviceName=capkk-webhook-service,serviceNamespace=capkk-system,path=/validate-kubekey-kubesphere-io-v1-inventory,failurePolicy=fail,sideEffects=None,groups=kubekey.kubesphere.io,resources=inventories,verbs=create;update,versions=v1,admissionReviewVersions=v1

// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts;secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations,verbs=get;list;watch

// CAPKKValidatingWebhook guards managed execution and Inventory allocation records.
type CAPKKValidatingWebhook struct {
	ControllerUsername string
	migrationScopes    []inventoryMigrationScope
	reader             client.Reader
}

var _ options.Controller = &CAPKKValidatingWebhook{}

// inventoryMigrationScope is loaded from trusted manager configuration on the destination.
type inventoryMigrationScope struct {
	Username           string                                     `json:"username"`
	UID                string                                     `json:"uid,omitempty"`
	Group              string                                     `json:"group,omitempty"`
	InventoryName      string                                     `json:"inventoryName"`
	TargetKKCluster    string                                     `json:"targetKKCluster"`
	TargetKKClusterUID types.UID                                  `json:"targetKKClusterUID"`
	TargetClusterUID   types.UID                                  `json:"targetClusterUID"`
	Record             capkkinfrav1beta1.InventoryMigrationRecord `json:"record"`
}

func (w *CAPKKValidatingWebhook) Name() string {
	return "capkk-validating-webhook"
}

func (w *CAPKKValidatingWebhook) SetupWithManager(mgr ctrl.Manager, _ options.ControllerManagerServerOptions) error {
	if w.ControllerUsername == "" {
		w.ControllerUsername = os.Getenv("CAPKK_CONTROLLER_USERNAME")
	}
	if config := os.Getenv("CAPKK_INVENTORY_MIGRATION_SCOPES"); config != "" {
		if err := json.Unmarshal([]byte(config), &w.migrationScopes); err != nil {
			return errors.Wrap(err, "invalid CAPKK_INVENTORY_MIGRATION_SCOPES")
		}
	}
	w.reader = mgr.GetAPIReader()

	playbook := admission.WithValidator(mgr.GetScheme(), w)
	inventory := admission.WithValidator(mgr.GetScheme(), inventoryValidator{w})
	server := mgr.GetWebhookServer()
	server.Register("/validate-kubekey-kubesphere-io-v1-playbook-status", playbook)
	server.Register("/validate-kubekey-kubesphere-io-v1-playbook", playbook)
	server.Register("/validate-kubekey-kubesphere-io-v1-inventory", inventory)
	return nil
}

func (w *CAPKKValidatingWebhook) isController(user authv1.UserInfo) bool {
	username := w.ControllerUsername
	if username == "" {
		username = "system:serviceaccount:capkk-system:capkk-controller-manager"
	}
	return user.Username == username
}

func protectedPlaybook(pb *kkcorev1.Playbook) bool {
	_, annotated := pb.Annotations[capkkinfrav1beta1.PlaybookCAPKKMetadataAnnotation]
	return annotated || kkcorev1.SourceOf(pb) == kkcorev1.SourceCapkk
}

func (w *CAPKKValidatingWebhook) ValidateCreate(ctx context.Context, pb *kkcorev1.Playbook) (admission.Warnings, error) {
	if !protectedPlaybook(pb) {
		return nil, nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if !w.isController(req.UserInfo) {
		return nil, errors.New("only the CAPKK controller may create a CAPKK Playbook")
	}
	_, err = capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	return nil, err
}

func (w *CAPKKValidatingWebhook) ValidateUpdate(ctx context.Context, old, next *kkcorev1.Playbook) (admission.Warnings, error) {
	if !protectedPlaybook(old) && !protectedPlaybook(next) {
		return nil, nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, err
	}

	if req.SubResource == "status" {
		return nil, w.validatePlaybookStatus(ctx, req.UserInfo, old, next)
	}
	if _, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(next); err != nil {
		return nil, err
	}
	if !w.isController(req.UserInfo) && (!sameAnnotation(old, next, capkkinfrav1beta1.PlaybookCAPKKMetadataAnnotation) ||
		!sameAnnotation(old, next, kkcorev1.SourceAnnotation) || !sameAnnotation(old, next, dispatchCancelledAnnotation) ||
		!sameCAPKKLabels(old, next) ||
		!apiequality.Semantic.DeepEqual(old.Spec, next.Spec) ||
		!apiequality.Semantic.DeepEqual(old.OwnerReferences, next.OwnerReferences) ||
		controllerutil.ContainsFinalizer(old, kkcorev1.PlaybookCompletedFinalizer) != controllerutil.ContainsFinalizer(next, kkcorev1.PlaybookCompletedFinalizer)) {
		return nil, errors.New("only the CAPKK controller may change CAPKK Playbook execution or ownership")
	}
	if !sameAnnotation(old, next, core.PlaybookPodCreatingAnnotation) && !w.isController(req.UserInfo) &&
		!w.isPlaybookController(req.UserInfo) {
		return nil, errors.New("only the Playbook controller may record Pod creation")
	}
	return nil, nil
}

func sameCAPKKLabels(old, next *kkcorev1.Playbook) bool {
	for _, label := range []string{capkkinfrav1beta1.LabelCAPKKOwnerKind, capkkinfrav1beta1.LabelCAPKKOwnerName,
		capkkinfrav1beta1.LabelCAPKKAction, capkkinfrav1beta1.LabelCAPKKTargetHost} {
		if old.Labels[label] != next.Labels[label] {
			return false
		}
	}
	return true
}

func sameAnnotation(old, next metav1.Object, key string) bool {
	a, aok := old.GetAnnotations()[key]
	b, bok := next.GetAnnotations()[key]
	return aok == bok && a == b
}

func (*CAPKKValidatingWebhook) ValidateDelete(context.Context, *kkcorev1.Playbook) (admission.Warnings, error) {
	return nil, nil
}

func (w *CAPKKValidatingWebhook) isPlaybookController(user authv1.UserInfo) bool {
	namespace := "capkk-system"
	if parts := strings.Split(w.ControllerUsername, ":"); len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" {
		namespace = parts[2]
	}
	return user.Username == "system:serviceaccount:"+namespace+":kk-controller-manager"
}

func (w *CAPKKValidatingWebhook) validatePlaybookStatus(ctx context.Context, user authv1.UserInfo, old, next *kkcorev1.Playbook) error {
	if old.UID != next.UID || old.Namespace != next.Namespace || old.Name != next.Name {
		return errAttemptIdentity
	}
	if apiequality.Semantic.DeepEqual(old.Status, next.Status) {
		return nil
	}
	if terminalPlaybook(old) || old.Annotations[dispatchCancelledAnnotation] != "" || !old.DeletionTimestamp.IsZero() {
		return errors.New("the Playbook is stopped or its result is already terminal")
	}
	if w.isController(user) || w.isPlaybookController(user) {
		expected := old.Status
		expected.Phase, expected.FailureReason, expected.FailureMessage = next.Status.Phase, next.Status.FailureReason, next.Status.FailureMessage
		if !apiequality.Semantic.DeepEqual(expected, next.Status) {
			return errors.New("the controller may only update phase and Pod failure details")
		}
		if terminalPlaybook(next) || next.Status.Phase == kkcorev1.PlaybookPhaseRunning {
			return nil
		}
	}
	if !terminalPlaybook(next) || old.Spec.ServiceAccountName == "" ||
		user.Username != "system:serviceaccount:"+old.Namespace+":"+old.Spec.ServiceAccountName || w.reader == nil {
		return errors.New("only the current executor may report Playbook results")
	}
	account := &corev1.ServiceAccount{}
	if err := w.reader.Get(ctx, client.ObjectKey{Namespace: old.Namespace, Name: old.Spec.ServiceAccountName}, account); err != nil {
		return err
	}
	if user.UID != string(account.UID) || !ownedAttemptResource(account, old) || !account.DeletionTimestamp.IsZero() {
		return errAttemptIdentity
	}
	return nil
}

type inventoryValidator struct {
	*CAPKKValidatingWebhook
}

func (w inventoryValidator) ValidateCreate(ctx context.Context, inv *kkcorev1.Inventory) (admission.Warnings, error) {
	return nil, w.validateInventory(ctx, nil, inv)
}

func (w inventoryValidator) ValidateUpdate(ctx context.Context, old, next *kkcorev1.Inventory) (admission.Warnings, error) {
	return nil, w.validateInventory(ctx, old, next)
}

func (inventoryValidator) ValidateDelete(context.Context, *kkcorev1.Inventory) (admission.Warnings, error) {
	return nil, nil
}

func (w inventoryValidator) validateInventory(ctx context.Context, old, next *kkcorev1.Inventory) error {
	capkk, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(next)
	if err != nil {
		return err
	}
	_, status := next.Annotations[capkkinfrav1beta1.InventoryCAPKKStatusAnnotation]
	_, spec := next.Annotations[capkkinfrav1beta1.InventoryCAPKKSpecAnnotation]
	if !spec && !status && (old == nil || sameAnnotation(old, next, capkkinfrav1beta1.InventoryCAPKKSpecAnnotation) &&
		sameAnnotation(old, next, capkkinfrav1beta1.InventoryCAPKKStatusAnnotation)) {
		return nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return err
	}
	if w.isController(req.UserInfo) {
		return nil
	}
	if capkk != nil && capkk.Migration != nil && !status && (old == nil || sameAnnotation(old, next, capkkinfrav1beta1.InventoryCAPKKStatusAnnotation)) {
		for _, scope := range w.migrationScopes {
			if scope.matches(req.UserInfo, next) {
				return w.validateMigration(ctx, scope, old, next)
			}
		}
	}
	return errors.New("Inventory CAPKK annotation requires the CAPKK controller or a matching migration grant")
}

func (s inventoryMigrationScope) matches(user authv1.UserInfo, inv *kkcorev1.Inventory) bool {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil || spec == nil || spec.Migration == nil {
		return false
	}
	return s.Username != "" && s.Username == user.Username &&
		(s.UID == "" || s.UID == user.UID) &&
		(s.Group == "" || slices.Contains(user.Groups, s.Group)) &&
		s.InventoryName == inv.Name && s.Record.TargetNamespace == inv.Namespace &&
		s.Record.MigrationID != "" && s.Record.SourceClusterUID != "" && s.Record.SourceKKClusterUID != "" &&
		s.Record.SourceInventoryUID != "" && s.Record.SourceNamespace != "" && s.Record.TargetManagementCluster != "" &&
		s.TargetClusterUID != "" && s.TargetClusterUID == spec.ClusterUID &&
		s.Record == *spec.Migration
}

func migrationOwner(inv *kkcorev1.Inventory, scope inventoryMigrationScope, uid types.UID) bool {
	owner := metav1.GetControllerOfNoCopy(inv)
	return owner != nil && owner.Kind == "KKCluster" &&
		owner.Name == scope.TargetKKCluster && owner.UID == uid &&
		inAPIGroup(owner.APIVersion, capkkinfrav1beta1.SchemeGroupVersion.Group)
}

func inAPIGroup(apiVersion, group string) bool {
	gv, err := schema.ParseGroupVersion(apiVersion)
	return err == nil && gv.Group == group && gv.Version != ""
}

func (w inventoryValidator) validateMigration(ctx context.Context, s inventoryMigrationScope, old, next *kkcorev1.Inventory) error {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(next)
	if err != nil {
		return err
	}
	if spec == nil {
		return errAttemptIdentity
	}
	data, err := json.Marshal(spec.Bindings)
	if err != nil {
		return errors.Wrap(err, "failed to encode Inventory bindings")
	}
	if s.Record.BindingDigest != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return errors.New("Inventory bindings do not match the approved migration digest")
	}
	if s.TargetKKClusterUID == "" || !migrationOwner(next, s, s.TargetKKClusterUID) {
		return errors.New("Inventory owner does not match the approved target KKCluster")
	}

	if old != nil {
		if !migrationOwner(old, s, s.TargetKKClusterUID) && !migrationOwner(old, s, s.Record.SourceKKClusterUID) {
			return errors.New("the existing Inventory has a different owner")
		}
		before, after := old.Spec, next.Spec
		if !apiequality.Semantic.DeepEqual(before, after) {
			return errors.New("migration cannot change the existing Inventory host configuration")
		}
		capkk, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(old)
		if err != nil {
			return err
		}
		if capkk != nil {
			if (capkk.ClusterUID != s.TargetClusterUID && capkk.ClusterUID != s.Record.SourceClusterUID) ||
				(capkk.Migration != nil && *capkk.Migration != s.Record) {
				return errors.New("the existing Inventory has a different cluster or migration identity")
			}
			for host, binding := range capkk.Bindings {
				if nextBinding, ok := spec.Bindings[host]; !ok || !apiequality.Semantic.DeepEqual(binding, nextBinding) {
					return errors.New("migration cannot replace or remove existing Inventory bindings or retirement evidence")
				}
			}
		}
	}

	var kkcluster capkkinfrav1beta1.KKCluster
	if err := w.reader.Get(ctx, client.ObjectKey{Namespace: next.Namespace, Name: s.TargetKKCluster}, &kkcluster); err != nil {
		return errors.Wrap(err, "failed to verify the target KKCluster")
	}
	owner := metav1.GetControllerOfNoCopy(&kkcluster)
	if kkcluster.UID != s.TargetKKClusterUID || owner == nil || owner.Kind != "Cluster" ||
		owner.UID != s.TargetClusterUID || owner.Name == "" ||
		!inAPIGroup(owner.APIVersion, clusterv1.GroupVersion.Group) {
		return errors.New("the target KKCluster does not belong to the approved Cluster")
	}
	var cluster clusterv1.Cluster
	if err := w.reader.Get(ctx, client.ObjectKey{Namespace: next.Namespace, Name: owner.Name}, &cluster); err != nil {
		return errors.Wrap(err, "failed to verify the target Cluster")
	}
	ref := cluster.Spec.InfrastructureRef
	if cluster.UID != s.TargetClusterUID || ref == nil || ref.Kind != "KKCluster" || ref.Name != kkcluster.Name ||
		(ref.Namespace != "" && ref.Namespace != next.Namespace) ||
		!inAPIGroup(ref.APIVersion, capkkinfrav1beta1.SchemeGroupVersion.Group) ||
		(ref.UID != "" && ref.UID != kkcluster.UID) {
		return errors.New("the approved Cluster does not reference the target KKCluster")
	}
	return nil
}
