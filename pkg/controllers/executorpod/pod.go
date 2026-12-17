package executorpod

import (
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

const (
	ExecutorPlaybookLabel    = "kubekey.kubesphere.io/playbook"
	ExecutorPlaybookUIDLabel = "kubekey.kubesphere.io/playbook-uid"
)

// ExecutorPodConfig contains settings shared by Playbook dispatchers.
type ExecutorPodConfig struct {
	Image           string
	ImagePullPolicy corev1.PullPolicy
	Verbose         string
}

// LoadExecutorPodConfig loads executor settings from the mounted configuration,
// then the environment and package defaults.
func LoadExecutorPodConfig() ExecutorPodConfig {
	cfg := _const.LoadCAPKKRuntimeConfig()

	return ExecutorPodConfig{
		Image:           cfg.ExecutorImage,
		ImagePullPolicy: corev1.PullPolicy(cfg.ExecutorImagePullPolicy),
		Verbose:         cfg.ExecutorVerbose,
	}
}

// ValidateExecutorPodConfig checks that the Pod can use the configured settings.
func ValidateExecutorPodConfig(cfg ExecutorPodConfig) error {
	switch cfg.Image {
	case "executor-image", "kk-executor-image", "capkk-executor-image":
		return errors.New("InvalidConfiguration: EXECUTOR_IMAGE contains an unresolved placeholder")
	}
	if cfg.Image == "" || strings.ContainsAny(cfg.Image, " \t\r\n${}") {
		return errors.New("InvalidConfiguration: EXECUTOR_IMAGE must contain a configured image reference")
	}
	switch cfg.ImagePullPolicy {
	case corev1.PullAlways, corev1.PullIfNotPresent, corev1.PullNever:
	default:
		return errors.New("InvalidConfiguration: EXECUTOR_IMAGE_PULLPOLICY must be Always, IfNotPresent or Never")
	}
	if verbose, err := strconv.ParseInt(cfg.Verbose, 10, 32); err != nil || verbose < 0 {
		return errors.New("InvalidConfiguration: EXECUTOR_VERBOSE must be a non-negative integer")
	}

	return nil
}

// BuildExecutorPod constructs a Pod for the given Playbook.
func BuildExecutorPod(playbook *kkcorev1.Playbook, cfg ExecutorPodConfig) (*corev1.Pod, error) {
	if playbook == nil {
		return nil, errors.New("cannot build an executor Pod without a Playbook")
	}
	if err := ValidateExecutorPodConfig(cfg); err != nil {
		return nil, err
	}
	spec := playbook.Spec.DeepCopy()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: playbook.Name + "-",
			Namespace:    playbook.Namespace,
			Labels: map[string]string{
				ExecutorPlaybookLabel:    playbook.Name,
				ExecutorPlaybookUIDLabel: string(playbook.UID),
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(playbook, kkcorev1.SchemeGroupVersion.WithKind("Playbook")),
			},
		},
		Spec: corev1.PodSpec{
			ServiceAccountName: spec.ServiceAccountName,
			RestartPolicy:      corev1.RestartPolicyNever,
			Volumes:            spec.Volumes,
			Containers: []corev1.Container{{
				Name:            "executor",
				Image:           cfg.Image,
				ImagePullPolicy: cfg.ImagePullPolicy,
				Command:         []string{"kk"},
				Args:            []string{"playbook", "--name", playbook.Name, "--namespace", playbook.Namespace, "-v", cfg.Verbose},
				SecurityContext: &corev1.SecurityContext{RunAsUser: ptr.To[int64](0), RunAsGroup: ptr.To[int64](0)},
				VolumeMounts:    spec.VolumeMounts,
			}},
		},
	}

	return pod, nil
}
