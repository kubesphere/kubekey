package infrastructure

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

const (
	nodeRolesCondition clusterv1.ConditionType = "NodeRolesAndTaintsReady"
	nodeRolePrefix     string                  = "node-role.kubernetes.io/"
)

func nodeBindingName(binding capkkinfrav1beta1.InventoryHostBinding) string {
	if binding.ObservedNodeName != "" {
		return binding.ObservedNodeName
	}
	return binding.HostName
}

// ReconcileNodeRolesAndTaints uses a node-scoped client and only patches
// registered nodes that match the current CAPKK binding.
func ReconcileNodeRolesAndTaints(ctx context.Context, workload ctrlclient.Client, scope *clusterScope, bindings map[string]capkkinfrav1beta1.InventoryHostBinding) error {
	var errs []error
	components := scope.KKCluster.Spec.Components
	remove := components != nil && components.NodeLabelPolicy != nil && components.NodeLabelPolicy.RemoveControlPlaneTaintForWorkers
	for _, host := range slices.Sorted(maps.Keys(bindings)) {
		binding := bindings[host]
		if binding.State != capkkinfrav1beta1.InventoryHostBindingReady {
			continue
		}
		if err := patchNodeRoles(ctx, workload, binding, remove); err != nil {
			errs = append(errs, errors.Wrapf(err, "reconcile node roles for %q", host))
		}
	}
	return errors.Join(errs...)
}

func patchNodeRoles(ctx context.Context, workload ctrlclient.Client, binding capkkinfrav1beta1.InventoryHostBinding, remove bool) error {
	name := nodeBindingName(binding)
	if name == "" || binding.ProviderID == "" {
		return errors.New("Ready host binding has no Node name or providerID")
	}
	node := &corev1.Node{}
	if err := workload.Get(ctx, ctrlclient.ObjectKey{Name: name}, node); err != nil {
		return err
	}
	if node.UID == "" || !node.DeletionTimestamp.IsZero() || node.Spec.ProviderID != binding.ProviderID ||
		binding.ObservedNodeUID != "" && node.UID != binding.ObservedNodeUID {
		return apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, name, errors.New("Node identity does not match the Ready host binding"))
	}
	before := node.DeepCopy()
	for _, role := range binding.Roles {
		label := nodeRolePrefix + role
		if role == "" || len(validation.IsQualifiedName(label)) != 0 {
			return errors.Errorf("invalid managed node role %q", role)
		}
		if _, exists := node.Labels[label]; !exists {
			if node.Labels == nil {
				node.Labels = make(map[string]string)
			}
			node.Labels[label] = ""
		}
	}
	if remove && slices.Contains(binding.Roles, "control-plane") && slices.Contains(binding.Roles, "worker") {
		node.Spec.Taints = slices.DeleteFunc(node.Spec.Taints, func(taint corev1.Taint) bool {
			return taint.Effect == corev1.TaintEffectNoSchedule &&
				(taint.Key == nodeRolePrefix+"control-plane" || taint.Key == nodeRolePrefix+"master")
		})
	}
	if maps.Equal(before.Labels, node.Labels) && slices.Equal(before.Spec.Taints, node.Spec.Taints) {
		return nil
	}
	return workload.Patch(ctx, node, ctrlclient.MergeFromWithOptions(before, ctrlclient.MergeFromWithOptimisticLock{}))
}

func (r *KKClusterReconciler) reconcileNodeLabels(ctx context.Context, scope *clusterScope, bindings map[string]capkkinfrav1beta1.InventoryHostBinding) bool {
	var names []string
	for _, binding := range bindings {
		if name := nodeBindingName(binding); binding.State == capkkinfrav1beta1.InventoryHostBindingReady && name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		conditions.MarkTrue(scope.KKCluster, nodeRolesCondition)
		return false
	}
	slices.Sort(names)
	names = slices.Compact(names)
	cluster := &clusterv1.Cluster{}
	kk := &capkkinfrav1beta1.KKCluster{}
	inv := &kkcorev1.Inventory{}
	if err := errors.Join(r.reader().Get(ctx, scope.NamespacedName, cluster),
		r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(scope.KKCluster), kk),
		r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(scope.Inventory), inv)); err != nil ||
		cluster.UID != scope.Cluster.UID || kk.UID != scope.KKCluster.UID || !clusterOwnsKKCluster(cluster, kk) ||
		clusterPaused(cluster, kk) || !cluster.DeletionTimestamp.IsZero() || !kk.DeletionTimestamp.IsZero() ||
		kk.Generation != scope.KKCluster.Generation || inv.UID != scope.Inventory.UID || !ownerref.HasControllerOwner(inv, kk) ||
		!inv.DeletionTimestamp.IsZero() || inv.ResourceVersion != scope.Inventory.ResourceVersion {
		conditions.MarkUnknown(scope.KKCluster, nodeRolesCondition, "NodeBindingChanged", "Current cluster and Inventory identity must be verified before applying node roles")
		return true
	}
	work, err := r.connectWorkload(ctx, scope.Cluster)
	if err != nil {
		logWorkloadError(ctx, err, "node role connection")
		conditions.MarkFalse(scope.KKCluster, nodeRolesCondition, "NodeAuthorizationUnavailable", clusterv1.ConditionSeverityWarning, "Could not connect to the workload API")
		return true
	}
	// This identity can get and patch only the bound Nodes. It remains
	// controller-side and is never available in an executor Pod.
	nodeClient, err := r.nodeRoleClient(ctx, work, scope.KKCluster, names)
	if err != nil {
		logWorkloadError(ctx, err, "node role authorization")
		conditions.MarkFalse(scope.KKCluster, nodeRolesCondition, "NodeAuthorizationUnavailable", clusterv1.ConditionSeverityWarning, "Could not prepare restricted node authorization")
		return true
	}
	if err := ReconcileNodeRolesAndTaints(ctx, nodeClient, scope, bindings); err != nil {
		// Workload request errors can include transport details. Only expose a
		// normalized reason and the affected host names in the management API.
		logWorkloadError(ctx, err, "node patch")
		reason := "NodeRolePatchFailed"
		if apierrors.IsConflict(err) {
			reason = "NodeIdentityConflict"
		}
		conditions.MarkFalse(scope.KKCluster, nodeRolesCondition, reason, clusterv1.ConditionSeverityWarning, "Could not apply roles and taints to the bound Nodes (%s)", strings.Join(names, ", "))
		return true
	}
	conditions.MarkTrue(scope.KKCluster, nodeRolesCondition)
	return false
}

func (r *KKClusterReconciler) nodeRoleClient(ctx context.Context, work *WorkloadClusterAccess, kk *capkkinfrav1beta1.KKCluster, names []string) (ctrlclient.Client, error) {
	name := componentAttemptName(kk, "node-roles", "", 0)
	meta := metav1.ObjectMeta{Name: name, Labels: map[string]string{componentIdentityLabel: string(kk.UID)}}
	rules := []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"nodes"}, ResourceNames: names, Verbs: []string{"get", "patch"}}}
	role := &rbacv1.ClusterRole{ObjectMeta: meta, Rules: rules}
	if err := work.Client.Get(ctx, ctrlclient.ObjectKey{Name: name}, role); apierrors.IsNotFound(err) {
		if err := work.Client.Create(ctx, role); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else {
		if role.Labels[componentIdentityLabel] != string(kk.UID) || role.AggregationRule != nil || !role.DeletionTimestamp.IsZero() {
			return nil, errors.New("node authorization role has unexpected ownership")
		}
		if len(role.Rules) != 1 || !slices.Equal(role.Rules[0].ResourceNames, names) ||
			!slices.Equal(role.Rules[0].Verbs, rules[0].Verbs) || !slices.Equal(role.Rules[0].Resources, rules[0].Resources) ||
			!slices.Equal(role.Rules[0].APIGroups, rules[0].APIGroups) || len(role.Rules[0].NonResourceURLs) != 0 {
			before := role.DeepCopy()
			role.Rules = rules
			if err := work.Client.Patch(ctx, role, ctrlclient.MergeFromWithOptions(before, ctrlclient.MergeFromWithOptimisticLock{})); err != nil {
				return nil, err
			}
		}
	}
	subject := rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: name}
	ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: meta, RoleRef: ref, Subjects: []rbacv1.Subject{subject}}
	if err := work.Client.Get(ctx, ctrlclient.ObjectKey{Name: name}, binding); apierrors.IsNotFound(err) {
		if err := work.Client.Create(ctx, binding); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if binding.Labels[componentIdentityLabel] != string(kk.UID) || !binding.DeletionTimestamp.IsZero() ||
		binding.RoleRef != ref || !slices.Equal(binding.Subjects, []rbacv1.Subject{subject}) {
		return nil, errors.New("node authorization binding has unexpected ownership or subjects")
	}
	cfg := rest.CopyConfig(work.Config)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: name}
	return ctrlclient.New(cfg, ctrlclient.Options{Scheme: r.Scheme})
}
