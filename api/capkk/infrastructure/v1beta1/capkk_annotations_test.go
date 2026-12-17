package v1beta1

import (
	"encoding/json"
	"testing"
	"time"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestCAPKKAnnotationsRoundTrip(t *testing.T) {
	now := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local))
	inv := &kkcorev1.Inventory{}
	spec := &InventoryCAPKKSpec{
		ClusterUID: "cluster-uid",
		Migration:  &InventoryMigrationRecord{MigrationID: "move-1", SourceInventoryUID: "old-inventory-uid"},
		Bindings: map[string]InventoryHostBinding{
			"worker": {
				HostName: "worker", BindingID: "binding-1", State: InventoryHostBindingQuarantined,
				TargetAddress: "node.example", EffectivePort: 2222, Roles: []string{"worker"}, UpdatedAt: &now,
				CleanupEvidence:    &HostCleanupEvidence{BindingID: "binding-1", OperationID: "cleanup-1", VerifiedAt: now},
				Quarantine:         &HostQuarantineRecord{Reason: "IdentityConflict", QuarantinedAt: now},
				HandoverAudit:      &HostHandoverAudit{Actor: "operator", AuditRef: "audit-1", HandedOverAt: now},
				PendingRevocations: []PendingRevocationRef{{OperationID: "cleanup-1", Name: "attempt-1", UID: "account-uid"}},
			},
		},
	}
	status := &InventoryCAPKKStatus{
		ObservedGeneration: 4,
		Hosts: map[string]InventoryHostCheckStatus{
			"worker": {ConfigDigest: "sha256:connection", CheckedAt: &now, IdentityMismatch: true},
		},
		CapacityShortage: []string{"pending-machine"},
	}
	require.NoError(t, SetInventoryCAPKKSpec(inv, spec))
	require.NoError(t, SetInventoryCAPKKStatus(inv, status))

	data, err := json.Marshal(inv)
	require.NoError(t, err)
	var loadedInv kkcorev1.Inventory
	require.NoError(t, json.Unmarshal(data, &loadedInv))
	gotSpec, err := GetInventoryCAPKKSpec(&loadedInv)
	require.NoError(t, err)
	require.Equal(t, spec, gotSpec)
	gotStatus, err := GetInventoryCAPKKStatus(&loadedInv)
	require.NoError(t, err)
	require.Equal(t, status, gotStatus)

	pb := &kkcorev1.Playbook{}
	meta := &PlaybookCAPKKMetadata{
		OwnerKind: "KKMachine", OwnerName: "machine", OwnerUID: "machine-uid",
		BindingID: "binding-1", OperationID: "cleanup-1", Action: "cleanup", Attempt: 2,
		InputDigest: "sha256:input", TargetHost: "worker", StrictSingleTarget: true, PlaybookUID: "attempt-uid",
	}
	require.NoError(t, SetPlaybookCAPKKMetadata(pb, meta))
	require.JSONEq(t, `{
		"ownerKind":"KKMachine","ownerName":"machine","ownerUID":"machine-uid",
		"bindingID":"binding-1","operationID":"cleanup-1","action":"cleanup","attempt":2,
		"inputDigest":"sha256:input","targetHost":"worker","strictSingleTarget":true,"playbookUID":"attempt-uid"
	}`, pb.Annotations[PlaybookCAPKKMetadataAnnotation])
	data, err = json.Marshal(pb)
	require.NoError(t, err)
	var loadedPB kkcorev1.Playbook
	require.NoError(t, json.Unmarshal(data, &loadedPB))
	gotMeta, err := GetPlaybookCAPKKMetadata(&loadedPB)
	require.NoError(t, err)
	require.Equal(t, meta, gotMeta)
}

func TestCAPKKAnnotationEmptyBehavior(t *testing.T) {
	t.Run("inventory spec", func(t *testing.T) {
		checkEmptyCAPKKAnnotation(t, InventoryCAPKKSpecAnnotation, GetInventoryCAPKKSpec, SetInventoryCAPKKSpec)
	})
	t.Run("inventory status", func(t *testing.T) {
		checkEmptyCAPKKAnnotation(t, InventoryCAPKKStatusAnnotation, GetInventoryCAPKKStatus, SetInventoryCAPKKStatus)
	})
	t.Run("playbook metadata", func(t *testing.T) {
		checkEmptyCAPKKAnnotation(t, PlaybookCAPKKMetadataAnnotation, GetPlaybookCAPKKMetadata, SetPlaybookCAPKKMetadata)
	})
}

func TestRemoveCAPKKAnnotationFromUnstructuredObject(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetAnnotations(map[string]string{"example.com/unrelated": "keep"})
	require.NoError(t, SetInventoryCAPKKSpec(obj, &InventoryCAPKKSpec{ClusterUID: "cluster-uid"}))
	require.NoError(t, SetInventoryCAPKKSpec(obj, nil))
	require.Equal(t, map[string]string{"example.com/unrelated": "keep"}, obj.GetAnnotations())
}

func checkEmptyCAPKKAnnotation[T any](t *testing.T, key string, get func(metav1.Object) (*T, error), set func(metav1.Object, *T) error) {
	t.Helper()
	obj := &metav1.ObjectMeta{}
	require.NoError(t, set(obj, nil))
	require.Nil(t, obj.Annotations)
	got, err := get(obj)
	require.NoError(t, err)
	require.Nil(t, got)

	const otherKey = "example.com/unrelated"
	for _, raw := range []string{"", "null"} {
		obj.Annotations = map[string]string{key: raw, otherKey: "keep"}
		got, err := get(obj)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	obj.Annotations[key] = "{}"
	got, err = get(obj)
	require.NoError(t, err)
	require.Equal(t, new(T), got)
	obj.Annotations[key] = "{"
	got, err = get(obj)
	require.ErrorContains(t, err, key)
	require.Nil(t, got)

	require.NoError(t, set(obj, new(T)))
	got, err = get(obj)
	require.NoError(t, err)
	require.Equal(t, new(T), got)
	require.NoError(t, set(obj, nil))
	require.Equal(t, map[string]string{otherKey: "keep"}, obj.Annotations)
}
