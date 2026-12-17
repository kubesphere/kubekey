package ownerref

import (
	"context"
	"reflect"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

// GetOwnerFromObject fetches the referenced owner of the requested type and
// populates owner only after its identity has been verified.
func GetOwnerFromObject(ctx context.Context, client ctrlclient.Client, obj ctrlclient.Object, owner ctrlclient.Object) error {
	gvk, err := apiutil.GVKForObject(owner, client.Scheme())
	if err != nil {
		return errors.Wrapf(err, "get GVK for owner %q", ctrlclient.ObjectKeyFromObject(owner))
	}
	if owner.GetNamespace() != "" && owner.GetNamespace() != obj.GetNamespace() {
		return errors.Errorf("owner namespace %q differs from object namespace %q", owner.GetNamespace(), obj.GetNamespace())
	}

	for _, ref := range obj.GetOwnerReferences() {
		if !matchesOwnerKind(ref, gvk) || ref.Name == "" || ref.UID == "" {
			continue
		}
		if owner.GetName() != "" && ref.Name != owner.GetName() ||
			owner.GetUID() != "" && ref.UID != owner.GetUID() {
			continue
		}

		key := ctrlclient.ObjectKey{Name: ref.Name, Namespace: obj.GetNamespace()}
		fetched := owner.DeepCopyObject().(ctrlclient.Object)
		if err := client.Get(ctx, key, fetched); err != nil {
			return err
		}
		if fetchedGVK := fetched.GetObjectKind().GroupVersionKind(); !fetchedGVK.Empty() {
			gvk = fetchedGVK
		}
		if !matchesOwnerRef(ref, fetched, gvk) || fetched.GetNamespace() != key.Namespace {
			return errors.Errorf("owner reference for %s %q does not match the fetched object's identity (UID %q, expected %q)",
				ref.Kind, key, fetched.GetUID(), ref.UID)
		}
		reflect.ValueOf(owner).Elem().Set(reflect.ValueOf(fetched).Elem())

		return nil
	}

	return errors.Errorf("owner %s not found for %q", gvk, ctrlclient.ObjectKeyFromObject(obj))
}

// GetObjectListFromOwner lists objects in the owner's namespace and retains
// only those with an OwnerReference to that exact owner.
func GetObjectListFromOwner(ctx context.Context, client ctrlclient.Client, owner ctrlclient.Object, objList ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
	gvk, err := apiutil.GVKForObject(owner, client.Scheme())
	if err != nil {
		return errors.Wrapf(err, "get GVK for owner %q", ctrlclient.ObjectKeyFromObject(owner))
	}
	if err := client.List(ctx, objList, append(opts, ctrlclient.InNamespace(owner.GetNamespace()))...); err != nil {
		return errors.Wrapf(err, "list objects for owner %q", ctrlclient.ObjectKeyFromObject(owner))
	}

	items, err := meta.ExtractList(objList)
	if err != nil {
		return errors.Wrap(err, "extract objects from list")
	}
	filtered := items[:0]
	for _, item := range items {
		obj, err := meta.Accessor(item)
		if err != nil {
			return errors.Wrap(err, "access listed object's metadata")
		}
		if obj.GetNamespace() != owner.GetNamespace() {
			continue
		}
		for _, ref := range obj.GetOwnerReferences() {
			if matchesOwnerRef(ref, owner, gvk) {
				filtered = append(filtered, item)
				break
			}
		}
	}

	return meta.SetList(objList, filtered)
}

// HasControllerOwner reports whether the object has the given controller owner
// in the same namespace.
func HasControllerOwner(obj, owner ctrlclient.Object) bool {
	ref := metav1.GetControllerOfNoCopy(obj)

	return ref != nil && obj.GetNamespace() == owner.GetNamespace() && MatchesOwnerRef(*ref, owner)
}

// MatchesOwnerRef compares group, kind, name and UID across API versions.
// Owner types outside the KubeKey scheme must carry their GVK in TypeMeta.
func MatchesOwnerRef(ref metav1.OwnerReference, owner ctrlclient.Object) bool {
	gvk := owner.GetObjectKind().GroupVersionKind()
	if gvk.Kind == "" || gvk.Version == "" {
		var err error
		gvk, err = apiutil.GVKForObject(owner, _const.Scheme)
		if err != nil {
			return false
		}
	}

	return matchesOwnerRef(ref, owner, gvk)
}

func matchesOwnerRef(ref metav1.OwnerReference, owner ctrlclient.Object, gvk schema.GroupVersionKind) bool {
	return ref.Name != "" && ref.Name == owner.GetName() &&
		ref.UID != "" && ref.UID == owner.GetUID() && matchesOwnerKind(ref, gvk)
}

func matchesOwnerKind(ref metav1.OwnerReference, gvk schema.GroupVersionKind) bool {
	gv, err := schema.ParseGroupVersion(ref.APIVersion)

	return err == nil && gv.Version != "" && gv.Group == gvk.Group && ref.Kind == gvk.Kind
}

// ObjectRef returns the reference to obj using the client's scheme to resolve its type.
func ObjectRef(client ctrlclient.Client, obj ctrlclient.Object) *corev1.ObjectReference {
	gvk, err := apiutil.GVKForObject(obj, client.Scheme())
	if err != nil {
		klog.ErrorS(err, "failed to get GVK", "object", ctrlclient.ObjectKeyFromObject(obj))

		return nil
	}

	return &corev1.ObjectReference{
		Kind:       gvk.Kind,
		APIVersion: gvk.GroupVersion().String(),
		Name:       obj.GetName(),
		Namespace:  obj.GetNamespace(),
	}
}

// PatchHelper records the original state of objects before reconciliation.
type PatchHelper struct {
	client  ctrlclient.Client
	helpers map[schema.GroupVersionKind]*patch.Helper
}

// NewPatchHelper snapshots the named objects so their changes can be patched later.
func NewPatchHelper(client ctrlclient.Client, obj ...ctrlclient.Object) (*PatchHelper, error) {
	helpers := make(map[schema.GroupVersionKind]*patch.Helper)
	for _, o := range obj {
		if o == nil || o.GetName() == "" {
			continue
		}
		helper, err := patch.NewHelper(o, client)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to create patch helper for object %q", ctrlclient.ObjectKeyFromObject(o))
		}
		gvk, err := apiutil.GVKForObject(o, client.Scheme())
		if err != nil {
			return nil, errors.Wrapf(err, "failed to get gvk for object %q", ctrlclient.ObjectKeyFromObject(o))
		}
		helpers[gvk] = helper
	}

	return &PatchHelper{
		client:  client,
		helpers: helpers,
	}, nil
}

// Patch applies changes to the objects recorded by NewPatchHelper.
func (p *PatchHelper) Patch(ctx context.Context, obj ...ctrlclient.Object) error {
	for _, o := range obj {
		gvk, err := apiutil.GVKForObject(o, p.client.Scheme())
		if err != nil {
			return errors.Wrapf(err, "failed to get gvk for object %q", ctrlclient.ObjectKeyFromObject(o))
		}
		if p.helpers[gvk] == nil {
			// object is created, should not patch.
			return nil
		}
		if err := p.helpers[gvk].Patch(ctx, o); err != nil {
			return errors.Wrapf(err, "failed to patch object %q", ctrlclient.ObjectKeyFromObject(o))
		}
	}

	return nil
}
