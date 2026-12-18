package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func coreScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(kkcorev1.AddToScheme(scheme))
	return scheme
}

// Only Get is available. Other API calls fail the test even if their result
// would otherwise be ignored or the write would be a no-op.
type readPlaybookClient struct {
	client.Client
	get func(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error
}

func (c readPlaybookClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.get(ctx, key, obj, opts...)
}

func TestPlaybookReconcilerIgnoresOtherDrivers(t *testing.T) {
	for _, source := range []string{"", kkcorev1.SourceKubesphereNexus, "another-driver"} {
		t.Run("source="+source, func(t *testing.T) {
			pb := &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "playbook", UID: "playbook"}}
			if source != "" {
				kkcorev1.SetSource(pb, source)
			}
			kube := fake.NewClientBuilder().WithScheme(coreScheme()).WithObjects(pb).WithStatusSubresource(pb).Build()
			r := PlaybookReconciler{Client: readPlaybookClient{get: kube.Get}}
			if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pb)}); err != nil {
				t.Fatal(err)
			}
			pods := &corev1.PodList{}
			if err := kube.List(t.Context(), pods); err != nil || len(pods.Items) != 0 {
				t.Fatalf("expected zero Pods, got %d (%v)", len(pods.Items), err)
			}
		})
	}
}

func TestPlaybookReconcilerCAPKKLifecycle(t *testing.T) {
	t.Setenv("EXECUTOR_IMAGE", "example.com/environment:stale")
	t.Setenv("EXECUTOR_IMAGE_PULLPOLICY", "Never")
	t.Setenv("EXECUTOR_VERBOSE", "1")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("executorImage: example.com/executor:test\nexecutorImagePullPolicy: IfNotPresent\nexecutorVerbose: '5'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAPKK_CONFIG_FILE", path)

	for _, podPhase := range []corev1.PodPhase{corev1.PodSucceeded, corev1.PodFailed} {
		t.Run(string(podPhase), func(t *testing.T) {
			ctx := t.Context()
			pb := &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "playbook", UID: "playbook",
				Finalizers: []string{kkcorev1.PlaybookCompletedFinalizer}},
				Spec: kkcorev1.PlaybookSpec{ServiceAccountName: "per-attempt"}}
			kkcorev1.SetSource(pb, kkcorev1.SourceCapkk)
			pb.Spec.Volumes = []corev1.Volume{{Name: "inputs", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			pb.Spec.VolumeMounts = []corev1.VolumeMount{{Name: "inputs", MountPath: "/inputs", ReadOnly: true}}
			kube := fake.NewClientBuilder().WithScheme(coreScheme()).WithObjects(pb).WithStatusSubresource(pb, &corev1.Pod{}).Build()
			key := client.ObjectKeyFromObject(pb)
			r := PlaybookReconciler{Client: kube}
			reconcile := func() {
				t.Helper()
				if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
					t.Fatal(err)
				}
			}
			reconcile()
			reconcile()
			pods := &corev1.PodList{}
			if err := kube.List(ctx, pods); err != nil || len(pods.Items) != 1 {
				t.Fatalf("expected one executor Pod, got %d (%v)", len(pods.Items), err)
			}
			pod := &pods.Items[0]
			container := pod.Spec.Containers[0]
			if !metav1.IsControlledBy(pod, pb) || container.Image != "example.com/executor:test" ||
				container.ImagePullPolicy != corev1.PullIfNotPresent ||
				!slices.Equal(container.Args, []string{"playbook", "--name", pb.Name, "--namespace", pb.Namespace, "-v", "5"}) ||
				pod.Spec.ServiceAccountName != pb.Spec.ServiceAccountName ||
				!apiequality.Semantic.DeepEqual(pod.Spec.Volumes, pb.Spec.Volumes) ||
				!apiequality.Semantic.DeepEqual(container.VolumeMounts, pb.Spec.VolumeMounts) {
				t.Fatalf("unexpected executor Pod: %+v", pod)
			}
			pod.Status.Phase = podPhase
			pod.Status.Message = "test Pod failure"
			if err := kube.Status().Update(ctx, pod); err != nil {
				t.Fatal(err)
			}
			reconcile()
			if err := kube.Get(ctx, key, pb); err != nil {
				t.Fatal(err)
			}
			if pb.Status.Phase != kkcorev1.PlaybookPhase(podPhase) ||
				podPhase == corev1.PodFailed && pb.Status.FailureReason != kkcorev1.PlaybookFailedReasonPodFailed {
				t.Fatalf("unexpected terminal status: %+v", pb.Status)
			}
			if err := kube.Delete(ctx, pod); err != nil {
				t.Fatal(err)
			}
			reconcile()
			if err := kube.Delete(ctx, pb); err != nil {
				t.Fatal(err)
			}
			reconcile()
			if err := kube.Get(ctx, key, pb); err != nil || !controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer) {
				t.Fatalf("expected CAPKK to retain the completion finalizer, got %v (%v)", pb.Finalizers, err)
			}
			if err := kube.List(ctx, pods); err != nil || len(pods.Items) != 0 {
				t.Fatalf("expected zero Pods after completion, got %d (%v)", len(pods.Items), err)
			}
		})
	}
}
