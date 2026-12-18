package infrastructure

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

var (
	capkkUser = authv1.UserInfo{Username: "system:serviceaccount:capkk-system:capkk-controller-manager"}
	kkUser    = authv1.UserInfo{Username: "system:serviceaccount:capkk-system:kk-controller-manager"}
	execUser  = authv1.UserInfo{
		Username: "system:serviceaccount:work:attempt-2",
		UID:      "attempt-2-uid",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:work", "system:authenticated"},
	}
	ordinaryUser = authv1.UserInfo{Username: "ordinary", Groups: []string{"system:authenticated"}}
)

func admissionScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(kkcorev1.AddToScheme(scheme))
	utilruntime.Must(capkkinfrav1beta1.AddToScheme(scheme))
	utilruntime.Must(clusterv1.AddToScheme(scheme))
	return scheme
}

func admit(t *testing.T, validator admission.Handler, user authv1.UserInfo, subresource string, old, next runtime.Object, allowed bool) {
	t.Helper()
	raw := func(obj runtime.Object) runtime.RawExtension {
		if obj == nil {
			return runtime.RawExtension{}
		}
		data, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		return runtime.RawExtension{Raw: data}
	}
	operation := admissionv1.Update
	if old == nil {
		operation = admissionv1.Create
	}
	req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: operation, UserInfo: user, SubResource: subresource, OldObject: raw(old), Object: raw(next),
	}}
	resp := validator.Handle(t.Context(), req)
	if resp.Allowed != allowed {
		t.Fatalf("allowed=%v, want %v (response: %+v)", resp.Allowed, allowed, resp.Result)
	}
}

func TestCAPKKValidatingWebhookStatus(t *testing.T) {
	scheme := admissionScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	pb := &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Namespace: "work", Name: "task", UID: "playbook"},
		Spec: kkcorev1.PlaybookSpec{ServiceAccountName: "executor"}}
	kkcorev1.SetSource(pb, kkcorev1.SourceCapkk)
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: pb.Namespace, Name: "executor", UID: "executor-uid",
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(pb, kkcorev1.SchemeGroupVersion.WithKind("Playbook"))}}}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(account).Build()
	webhook := admission.WithValidator(scheme, &CAPKKValidatingWebhook{reader: reader}).Handler
	executor := authv1.UserInfo{Username: "system:serviceaccount:work:executor", UID: string(account.UID)}
	running := changePlaybook(pb, func(p *kkcorev1.Playbook) { p.Status.Phase = kkcorev1.PlaybookPhaseRunning })
	succeeded := changePlaybook(running, func(p *kkcorev1.Playbook) {
		p.Status.Phase = kkcorev1.PlaybookPhaseSucceeded
		p.Status.Statistics.Success = 1
	})
	stopped := changePlaybook(running, func(p *kkcorev1.Playbook) { setAnnotation(p, dispatchCancelledAnnotation, "cancelled") })
	replaced := executor
	replaced.UID = "another-uid"

	admit(t, webhook, kkUser, "status", pb, running, true)
	admit(t, webhook, capkkUser, "status", pb, running, true)
	admit(t, webhook, executor, "status", running, succeeded, true)
	admit(t, webhook, executor, "status", pb, succeeded, true)
	admit(t, webhook, kkUser, "status", running, succeeded, false)
	admit(t, webhook, replaced, "status", running, succeeded, false)
	admit(t, webhook, ordinaryUser, "status", running, succeeded, false)
	admit(t, webhook, executor, "status", stopped, succeeded, false)
	admit(t, webhook, executor, "status", succeeded, running, false)
	admit(t, webhook, kkUser, "status", succeeded, running, false)
}

func changePlaybook(pb *kkcorev1.Playbook, change func(*kkcorev1.Playbook)) *kkcorev1.Playbook {
	result := pb.DeepCopy()
	change(result)
	return result
}

func TestCAPKKValidatingWebhookPlaybookMetadata(t *testing.T) {
	webhook := admission.WithValidator(admissionScheme(), &CAPKKValidatingWebhook{}).Handler
	ordinary := &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Name: "task", Namespace: "work"}}
	managed := ordinary.DeepCopy()
	require.NoError(t, capkkinfrav1beta1.SetPlaybookCAPKKMetadata(managed, &capkkinfrav1beta1.PlaybookCAPKKMetadata{OperationID: "current"}))
	managed.Finalizers = []string{kkcorev1.PlaybookCompletedFinalizer}
	managed.OwnerReferences = []metav1.OwnerReference{{APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1", Kind: "KKMachine", Name: "machine", UID: "machine"}}
	kkcorev1.SetSource(managed, kkcorev1.SourceCapkk)

	admit(t, webhook, ordinaryUser, "", nil, ordinary, true)
	admit(t, webhook, ordinaryUser, "", nil, managed, false)
	admit(t, webhook, capkkUser, "", nil, managed, true)
	admit(t, webhook, execUser, "", ordinary, managed, false)
	admit(t, webhook, kkUser, "", managed, ordinary, false)

	for _, tc := range []struct {
		name   string
		change func(*kkcorev1.Playbook)
	}{
		{"source", func(p *kkcorev1.Playbook) { kkcorev1.SetSource(p, kkcorev1.SourceKubesphereNexus) }},
		{"operation", func(p *kkcorev1.Playbook) {
			m := testPlaybookMetadata(p)
			m.OperationID = "another"
			require.NoError(t, capkkinfrav1beta1.SetPlaybookCAPKKMetadata(p, m))
		}},
		{"owner", func(p *kkcorev1.Playbook) { p.OwnerReferences = nil }},
		{"finalizer", func(p *kkcorev1.Playbook) { p.Finalizers = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := changePlaybook(managed, tc.change)
			admit(t, webhook, ordinaryUser, "", managed, next, false)
			admit(t, webhook, capkkUser, "", managed, next, true)
		})
	}
	labeled := changePlaybook(managed, func(p *kkcorev1.Playbook) { p.Labels = map[string]string{"example.com/note": "ok"} })
	admit(t, webhook, ordinaryUser, "", managed, labeled, true)
}

func TestCAPKKValidatingWebhookInventory(t *testing.T) {
	migrationUser := authv1.UserInfo{Username: "migration-user", UID: "migration-uid", Groups: []string{"inventory-migrations"}}
	ordinary := &kkcorev1.Inventory{ObjectMeta: metav1.ObjectMeta{Name: "hosts", Namespace: "target"}}
	protected := ordinary.DeepCopy()
	protected.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(), Kind: "KKCluster", Name: "infra", UID: "target-infra", Controller: ptr.To(true),
	}}
	setTestInventorySpec(protected, &capkkinfrav1beta1.InventoryCAPKKSpec{
		ClusterUID: "target-cluster",
		Bindings: map[string]capkkinfrav1beta1.InventoryHostBinding{
			"node-1": {
				BindingID: "binding-1", HostName: "node-1", TargetAddress: "node1.example.com", EffectivePort: 22,
				State: capkkinfrav1beta1.InventoryHostBindingQuarantined, ProviderID: "kk://cluster/node-1",
				CleanupEvidence: &capkkinfrav1beta1.HostCleanupEvidence{BindingID: "binding-1"},
				Quarantine:      &capkkinfrav1beta1.HostQuarantineRecord{Reason: "unknown"},
				HandoverAudit:   &capkkinfrav1beta1.HostHandoverAudit{AuditRef: "audit-1"},
			},
			"node-2": {BindingID: "binding-2", HostName: "node-2", State: capkkinfrav1beta1.InventoryHostBindingReclaiming},
		},
	})
	data, err := json.Marshal(testInventorySpec(protected).Bindings)
	if err != nil {
		t.Fatal(err)
	}
	record := capkkinfrav1beta1.InventoryMigrationRecord{
		MigrationID: "move-1", SourceClusterUID: "source-cluster", SourceKKClusterUID: "source-infra", SourceInventoryUID: "source-hosts",
		SourceNamespace: "source", TargetManagementCluster: "target-cluster-name", TargetNamespace: "target",
		BindingDigest: fmt.Sprintf("%x", sha256.Sum256(data)),
	}
	{
		state := testInventorySpec(protected)
		state.Migration = &record
		setTestInventorySpec(protected, state)
	}
	scope := inventoryMigrationScope{
		Username: migrationUser.Username, UID: migrationUser.UID, Group: migrationUser.Groups[0], InventoryName: "hosts",
		TargetKKCluster: "infra", TargetKKClusterUID: "target-infra", TargetClusterUID: "target-cluster", Record: record,
	}
	infra := &capkkinfrav1beta1.KKCluster{ObjectMeta: metav1.ObjectMeta{
		Name: "infra", Namespace: "target", UID: "target-infra",
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: "cluster", UID: "target-cluster", Controller: ptr.To(true),
		}},
	}}
	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "target", UID: "target-cluster"},
		Spec: clusterv1.ClusterSpec{InfrastructureRef: &corev1.ObjectReference{
			APIVersion: capkkinfrav1beta1.SchemeGroupVersion.String(), Kind: "KKCluster", Name: "infra", Namespace: "target",
		}},
	}
	scheme := admissionScheme()
	validator := &CAPKKValidatingWebhook{
		migrationScopes: []inventoryMigrationScope{scope},
		reader:          fake.NewClientBuilder().WithScheme(scheme).WithObjects(infra, cluster).Build(),
	}
	webhook := admission.WithValidator(scheme, inventoryValidator{validator}).Handler

	admit(t, webhook, ordinaryUser, "", nil, ordinary, true)
	admit(t, webhook, ordinaryUser, "", ordinary, ordinary, true)
	admit(t, webhook, ordinaryUser, "", nil, protected, false)
	admit(t, webhook, ordinaryUser, "", ordinary, protected, false)
	admit(t, webhook, ordinaryUser, "", protected, ordinary, false)
	admit(t, webhook, capkkUser, "", nil, protected, true)
	admit(t, webhook, capkkUser, "", ordinary, protected, true)
	admit(t, webhook, migrationUser, "", nil, protected, true)
	admit(t, webhook, migrationUser, "", protected, protected, true)

	t.Run("authorized backfill and UID remapping", func(t *testing.T) {
		old := protected.DeepCopy()
		setTestInventorySpec(old, nil)
		admit(t, webhook, migrationUser, "", old, protected, true)
		old = protected.DeepCopy()
		{
			state := testInventorySpec(old)
			state.ClusterUID = record.SourceClusterUID
			setTestInventorySpec(old, state)
		}
		old.OwnerReferences[0].UID = record.SourceKKClusterUID
		spec := testInventorySpec(old)
		delete(spec.Bindings, "node-2")
		setTestInventorySpec(old, spec)
		admit(t, webhook, migrationUser, "", old, protected, true)
	})

	for _, tc := range []struct {
		name   string
		change func(*kkcorev1.Inventory)
	}{
		{"wrong target namespace", func(inv *kkcorev1.Inventory) { inv.Namespace = "other" }},
		{"wrong target name", func(inv *kkcorev1.Inventory) { inv.Name = "other" }},
		{"wrong target owner", func(inv *kkcorev1.Inventory) { inv.OwnerReferences[0].UID = "other" }},
		{"wrong target cluster", func(inv *kkcorev1.Inventory) {
			spec := testInventorySpec(inv)
			spec.ClusterUID = "other"
			setTestInventorySpec(inv, spec)
		}},
		{"forged migration ID", func(inv *kkcorev1.Inventory) {
			spec := testInventorySpec(inv)
			spec.Migration.MigrationID = "forged"
			setTestInventorySpec(inv, spec)
		}},
		{"binding removed", func(inv *kkcorev1.Inventory) {
			spec := testInventorySpec(inv)
			delete(spec.Bindings, "node-2")
			setTestInventorySpec(inv, spec)
		}},
		{"quarantine or handover removed", func(inv *kkcorev1.Inventory) {
			binding := testInventorySpec(inv).Bindings["node-1"]
			binding.Quarantine, binding.HandoverAudit = nil, nil
			{
				state := testInventorySpec(inv)
				state.Bindings["node-1"] = binding
				setTestInventorySpec(inv, state)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := protected.DeepCopy()
			tc.change(next)
			admit(t, webhook, migrationUser, "", nil, next, false)
			admit(t, webhook, migrationUser, "", protected, next, false)
			admit(t, webhook, ordinaryUser, "", protected, next, false)
		})
	}

	t.Run("grant cannot overwrite newer target evidence", func(t *testing.T) {
		old := protected.DeepCopy()
		binding := testInventorySpec(old).Bindings["node-1"]
		binding.Quarantine.Reason = "more recent result"
		{
			state := testInventorySpec(old)
			state.Bindings["node-1"] = binding
			setTestInventorySpec(old, state)
		}
		admit(t, webhook, migrationUser, "", old, protected, false)
	})
	t.Run("same name with different existing owner", func(t *testing.T) {
		old := protected.DeepCopy()
		old.OwnerReferences[0].UID = "unrelated"
		admit(t, webhook, migrationUser, "", old, protected, false)
	})
	t.Run("missing group or mismatched UID", func(t *testing.T) {
		user := migrationUser
		user.Groups = nil
		admit(t, webhook, user, "", nil, protected, false)
		user = migrationUser
		user.UID = "other"
		admit(t, webhook, user, "", nil, protected, false)
	})
	t.Run("changed live ownership", func(t *testing.T) {
		replacement := infra.DeepCopy()
		replacement.UID = "replacement"
		changed := *validator
		changed.reader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(replacement, cluster).Build()
		handler := admission.WithValidator(scheme, inventoryValidator{&changed}).Handler
		admit(t, handler, migrationUser, "", nil, protected, false)
	})
}
