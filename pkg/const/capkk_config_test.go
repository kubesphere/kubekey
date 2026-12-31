package _const

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadCAPKKRuntimeConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("CAPKK_CONFIG_FILE", path)
	t.Setenv("CAPKK_PROJECT_DIR", "/env/project")
	t.Setenv("CAPKK_BINARY_DIR", "/env/bin")
	t.Setenv("CAPKK_WORK_DIR", "/env/work")
	t.Setenv("CAPKK_CLOUD_CONFIG_PATH", "/env/cloud-config")
	t.Setenv("CAPKK_KUBECONFIG_PATH", "/env/kubeconfig")
	t.Setenv("CAPKK_WORKCLUSTER_KUBECONFIG", "/legacy/kubeconfig")
	t.Setenv("CAPKK_DEFAULTS_DIR", "/env/defaults")
	t.Setenv("EXECUTOR_IMAGE", "registry.example/executor:env")
	t.Setenv("EXECUTOR_IMAGE_PULLPOLICY", "Always")
	t.Setenv("EXECUTOR_VERBOSE", "5")

	require.NoError(t, os.WriteFile(path, []byte(`
projectDir: /mounted/project
binaryDir: /mounted/bin
workDir: /mounted/work
cloudConfigPath: /mounted/cloud-config
kubeconfigPath: /mounted/kubeconfig
defaultsDir: /mounted/defaults
executorImage: registry.example/executor:mounted
executorImagePullPolicy: Never
executorVerbose: 0
`), 0o600))
	require.Equal(t, CAPKKRuntimeConfig{
		ProjectDir: "/mounted/project", BinaryDir: "/mounted/bin", WorkDir: "/mounted/work",
		CloudConfigPath: "/mounted/cloud-config", KubeconfigPath: "/mounted/kubeconfig", DefaultsDir: "/mounted/defaults",
		ExecutorImage: "registry.example/executor:mounted", ExecutorImagePullPolicy: "Never", ExecutorVerbose: "0",
	}, LoadCAPKKRuntimeConfig())

	fromEnv := CAPKKRuntimeConfig{
		ProjectDir: "/env/project", BinaryDir: "/env/bin", WorkDir: "/env/work",
		CloudConfigPath: "/env/cloud-config", KubeconfigPath: "/env/kubeconfig", DefaultsDir: "/env/defaults",
		ExecutorImage: "registry.example/executor:env", ExecutorImagePullPolicy: "Always", ExecutorVerbose: "5",
	}
	require.NoError(t, os.WriteFile(path, []byte("projectDir: /mounted/project\nworkDir: ''\n"), 0o600))
	partial := fromEnv
	partial.ProjectDir = "/mounted/project"
	require.Equal(t, partial, LoadCAPKKRuntimeConfig())

	require.NoError(t, os.WriteFile(path, []byte("projectDir: /mounted/project\nexecutorVerbose: ["), 0o600))
	require.Equal(t, fromEnv, LoadCAPKKRuntimeConfig())
	require.NoError(t, os.Remove(path))
	require.Equal(t, fromEnv, LoadCAPKKRuntimeConfig())

	t.Setenv("CAPKK_KUBECONFIG_PATH", "")
	require.Equal(t, "/legacy/kubeconfig", LoadCAPKKRuntimeConfig().KubeconfigPath)
}

func TestLoadCAPKKRuntimeConfigDefaults(t *testing.T) {
	t.Setenv("CAPKK_CONFIG_FILE", filepath.Join(t.TempDir(), "config.yaml"))
	for _, name := range []string{
		"CAPKK_PROJECT_DIR", "CAPKK_BINARY_DIR", "CAPKK_WORK_DIR", "CAPKK_CLOUD_CONFIG_PATH",
		"CAPKK_KUBECONFIG_PATH", "CAPKK_WORKCLUSTER_KUBECONFIG", "CAPKK_DEFAULTS_DIR",
		"EXECUTOR_IMAGE", "EXECUTOR_IMAGE_PULLPOLICY", "EXECUTOR_VERBOSE",
	} {
		t.Setenv(name, "")
	}
	require.Equal(t, CAPKKRuntimeConfig{
		ProjectDir: CAPKKProjectdir, BinaryDir: CAPKKBinarydir, WorkDir: CAPKKWorkdir,
		CloudConfigPath: CAPKKCloudConfigPath, KubeconfigPath: CAPKKComponentKubeconfigPath, DefaultsDir: "/etc/capkk/defaults",
		ExecutorImage: "docker.io/kubesphere/executor:latest", ExecutorImagePullPolicy: "IfNotPresent", ExecutorVerbose: "0",
	}, LoadCAPKKRuntimeConfig())
}
