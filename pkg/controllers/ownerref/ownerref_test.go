package ownerref

import (
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func playbookOwner() *kkcorev1.Playbook {
	return &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "ns", UID: "demo-uid"}}
}

func podWithOwner(name, namespace string, ref metav1.OwnerReference) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: namespace, OwnerReferences: []metav1.OwnerReference{ref},
	}}
}

func ownerClient(t *testing.T, objects ...ctrlclient.Object) ctrlclient.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, kkcorev1.AddToScheme(scheme))

	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func TestGetOwnerFromObject(t *testing.T) {
	owner := playbookOwner()
	ref := *metav1.NewControllerRef(owner, kkcorev1.SchemeGroupVersion.WithKind("Playbook"))
	ref.APIVersion = "kubekey.kubesphere.io/v1beta2"
	other := owner.DeepCopy()
	other.Namespace, other.UID = "other", "other-uid"
	client := ownerClient(t, owner, other)

	found := &kkcorev1.Playbook{}
	require.NoError(t, GetOwnerFromObject(t.Context(), client, podWithOwner("pod", owner.Namespace, ref), found))
	require.Equal(t, owner.UID, found.UID)
	require.Equal(t, owner.Name, found.Name)

	stale := ref
	stale.UID = "previous-uid"
	found = &kkcorev1.Playbook{}
	require.ErrorContains(t, GetOwnerFromObject(t.Context(), client, podWithOwner("pod", owner.Namespace, stale), found), "UID")
	require.Empty(t, found.UID, "a failed identity check must leave the output unpopulated")

	found = &kkcorev1.Playbook{}
	require.ErrorContains(t, GetOwnerFromObject(t.Context(), client, podWithOwner("pod", other.Namespace, ref), found), "UID")
	require.Empty(t, found.UID)
	err := GetOwnerFromObject(t.Context(), client, podWithOwner("pod", "absent", ref), found)
	require.True(t, apierrors.IsNotFound(err), "expected Kubernetes NotFound, got %v", err)

	ref.Kind = "Inventory"
	require.ErrorContains(t, GetOwnerFromObject(t.Context(), client, podWithOwner("pod", owner.Namespace, ref), found), "not found")
}

func TestOwnerReferenceMatching(t *testing.T) {
	owner := playbookOwner()
	ref := *metav1.NewControllerRef(owner, kkcorev1.SchemeGroupVersion.WithKind("Playbook"))
	ref.APIVersion = "kubekey.kubesphere.io/v1beta2"
	pod := podWithOwner("pod", owner.Namespace, ref)
	require.True(t, MatchesOwnerRef(ref, owner))
	require.True(t, HasControllerOwner(pod, owner))
	pod.Namespace = "wrong"
	require.False(t, HasControllerOwner(pod, owner))
	pod.Namespace = owner.Namespace
	pod.OwnerReferences[0].Controller = ptr.To(false)
	require.False(t, HasControllerOwner(pod, owner))
	require.True(t, MatchesOwnerRef(pod.OwnerReferences[0], owner))

	for _, tt := range []struct {
		name string
		edit func(*metav1.OwnerReference)
	}{
		{"group", func(ref *metav1.OwnerReference) { ref.APIVersion = "another.example/v1" }},
		{"malformed group version", func(ref *metav1.OwnerReference) { ref.APIVersion = "kubekey.kubesphere.io/v1/extra" }},
		{"missing version", func(ref *metav1.OwnerReference) { ref.APIVersion = "kubekey.kubesphere.io/" }},
		{"kind", func(ref *metav1.OwnerReference) { ref.Kind = "Inventory" }},
		{"name", func(ref *metav1.OwnerReference) { ref.Name = "other" }},
		{"UID", func(ref *metav1.OwnerReference) { ref.UID = "other-uid" }},
		{"missing UID", func(ref *metav1.OwnerReference) { ref.UID = "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changed := ref
			tt.edit(&changed)
			require.False(t, MatchesOwnerRef(changed, owner))
		})
	}
	owner.UID, ref.UID = "", ""
	require.False(t, MatchesOwnerRef(ref, owner))
}

func TestGetObjectListFromOwner(t *testing.T) {
	owner := playbookOwner()
	ref := *metav1.NewControllerRef(owner, kkcorev1.SchemeGroupVersion.WithKind("Playbook"))
	ref.APIVersion = "kubekey.kubesphere.io/v1beta2"
	stale := ref
	stale.UID = types.UID("stale")
	badGroup := ref
	badGroup.APIVersion = "other.group/v1"
	badName := ref
	badName.Name = "other"
	match := podWithOwner("match", owner.Namespace, ref)
	labelOnly := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "label-only", Namespace: owner.Namespace,
		Labels: map[string]string{"kubekey.kubesphere.io/playbook": owner.Name},
	}}

	client := ownerClient(t, owner, match, labelOnly,
		podWithOwner("cross-namespace", "elsewhere", ref),
		podWithOwner("stale", owner.Namespace, stale),
		podWithOwner("wrong-group", owner.Namespace, badGroup),
		podWithOwner("wrong-name", owner.Namespace, badName))
	pods := &corev1.PodList{}
	require.NoError(t, GetObjectListFromOwner(t.Context(), client, owner, pods, ctrlclient.InNamespace("elsewhere")))
	require.Len(t, pods.Items, 1)
	require.Equal(t, match.Name, pods.Items[0].Name)
	require.Equal(t, owner.Namespace, pods.Items[0].Namespace)
}

func TestObjectRef(t *testing.T) {
	owner := playbookOwner()
	client := ownerClient(t, owner)
	require.Equal(t, &corev1.ObjectReference{
		Kind: "Playbook", APIVersion: kkcorev1.SchemeGroupVersion.String(),
		Name: owner.Name, Namespace: owner.Namespace,
	}, ObjectRef(client, owner))
}

func TestPatchHelper(t *testing.T) {
	owner := playbookOwner()
	client := ownerClient(t, owner)
	ctx := t.Context()
	require.NoError(t, client.Get(ctx, ctrlclient.ObjectKeyFromObject(owner), owner))
	helper, err := NewPatchHelper(client, owner)
	require.NoError(t, err)

	owner.Annotations = map[string]string{"example.com/attempt": "pending"}
	require.NoError(t, helper.Patch(ctx, owner))
	var updated kkcorev1.Playbook
	require.NoError(t, client.Get(ctx, ctrlclient.ObjectKeyFromObject(owner), &updated))
	require.Equal(t, owner.Annotations, updated.Annotations)
}
