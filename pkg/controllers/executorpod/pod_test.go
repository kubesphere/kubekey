package executorpod

import (
	"os"
	"path/filepath"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestLoadExecutorPodConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("executorImage: registry.example/executor:mounted\n"), 0o600))
	t.Setenv("CAPKK_CONFIG_FILE", path)
	t.Setenv("EXECUTOR_IMAGE", "registry.example/executor:env")
	t.Setenv("EXECUTOR_IMAGE_PULLPOLICY", "Never")
	t.Setenv("EXECUTOR_VERBOSE", "")

	cfg := LoadExecutorPodConfig()
	require.Equal(t, ExecutorPodConfig{
		Image: "registry.example/executor:mounted", ImagePullPolicy: corev1.PullNever, Verbose: "0",
	}, cfg)
	require.NoError(t, ValidateExecutorPodConfig(cfg))
}

func TestValidateExecutorPodConfig(t *testing.T) {
	cfg := ExecutorPodConfig{
		Image: "docker.io/kubesphere/executor:latest", ImagePullPolicy: corev1.PullIfNotPresent, Verbose: "0",
	}
	require.NoError(t, ValidateExecutorPodConfig(cfg))

	for _, tt := range []struct {
		name, field string
		change      func(*ExecutorPodConfig)
	}{
		{"empty image", "EXECUTOR_IMAGE", func(cfg *ExecutorPodConfig) { cfg.Image = "" }},
		{"deployment placeholder", "EXECUTOR_IMAGE", func(cfg *ExecutorPodConfig) { cfg.Image = "executor-image" }},
		{"KubeKey placeholder", "EXECUTOR_IMAGE", func(cfg *ExecutorPodConfig) { cfg.Image = "kk-executor-image" }},
		{"CAPKK placeholder", "EXECUTOR_IMAGE", func(cfg *ExecutorPodConfig) { cfg.Image = "capkk-executor-image" }},
		{"unexpanded image", "EXECUTOR_IMAGE", func(cfg *ExecutorPodConfig) { cfg.Image = "${KK_EXECUTOR_IMG}" }},
		{"invalid pull policy", "EXECUTOR_IMAGE_PULLPOLICY", func(cfg *ExecutorPodConfig) { cfg.ImagePullPolicy = "Sometimes" }},
		{"empty pull policy", "EXECUTOR_IMAGE_PULLPOLICY", func(cfg *ExecutorPodConfig) { cfg.ImagePullPolicy = "" }},
		{"negative verbosity", "EXECUTOR_VERBOSE", func(cfg *ExecutorPodConfig) { cfg.Verbose = "-1" }},
		{"fractional verbosity", "EXECUTOR_VERBOSE", func(cfg *ExecutorPodConfig) { cfg.Verbose = "1.5" }},
		{"missing verbosity", "EXECUTOR_VERBOSE", func(cfg *ExecutorPodConfig) { cfg.Verbose = "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changed := cfg
			tt.change(&changed)
			require.ErrorContains(t, ValidateExecutorPodConfig(changed), tt.field)
		})
	}
}

func TestBuildExecutorPod(t *testing.T) {
	pb := &kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "ns", UID: "demo-uid"},
		Spec: kkcorev1.PlaybookSpec{
			ServiceAccountName: "attempt-account",
			Volumes: []corev1.Volume{{
				Name: "work",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "shared"},
				},
			}},
			VolumeMounts: []corev1.VolumeMount{{Name: "work", MountPath: "/work"}},
		},
	}
	before := pb.DeepCopy()
	cfg := ExecutorPodConfig{Image: "registry.example/executor:v4", ImagePullPolicy: corev1.PullAlways, Verbose: "5"}
	got, err := BuildExecutorPod(pb, cfg)
	require.NoError(t, err)
	require.Empty(t, got.Name)
	require.Equal(t, "demo-", got.GenerateName)
	require.Equal(t, pb.Namespace, got.Namespace)
	require.Equal(t, pb.Name, got.Labels[ExecutorPlaybookLabel])
	require.Equal(t, string(pb.UID), got.Labels[ExecutorPlaybookUIDLabel])
	require.Equal(t, metav1.NewControllerRef(pb, kkcorev1.SchemeGroupVersion.WithKind("Playbook")), metav1.GetControllerOf(got))
	require.Equal(t, corev1.RestartPolicyNever, got.Spec.RestartPolicy)
	require.Equal(t, pb.Spec.ServiceAccountName, got.Spec.ServiceAccountName)
	require.Equal(t, pb.Spec.Volumes, got.Spec.Volumes)
	require.Len(t, got.Spec.Containers, 1)
	container := &got.Spec.Containers[0]
	require.Equal(t, cfg.Image, container.Image)
	require.Equal(t, cfg.ImagePullPolicy, container.ImagePullPolicy)
	require.Equal(t, []string{"kk"}, container.Command)
	require.Equal(t, []string{"playbook", "--name", pb.Name, "--namespace", pb.Namespace, "-v", "5"}, container.Args)
	require.Equal(t, pb.Spec.VolumeMounts, container.VolumeMounts)

	got.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "other"
	container.VolumeMounts[0].MountPath = "/other"
	require.Equal(t, before, pb)

	_, err = BuildExecutorPod(nil, cfg)
	require.ErrorContains(t, err, "Playbook")
	_, err = BuildExecutorPod(pb, ExecutorPodConfig{})
	require.ErrorContains(t, err, "EXECUTOR_IMAGE")
}
