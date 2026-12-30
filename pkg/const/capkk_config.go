package _const

import (
	"cmp"
	"errors"
	"io/fs"
	"os"

	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// CAPKKRuntimeConfig holds the paths and executor settings used by CAPKK.
type CAPKKRuntimeConfig struct {
	ProjectDir              string `json:"projectDir"`
	BinaryDir               string `json:"binaryDir"`
	WorkDir                 string `json:"workDir"`
	CloudConfigPath         string `json:"cloudConfigPath"`
	KubeconfigPath          string `json:"kubeconfigPath"`
	DefaultsDir             string `json:"defaultsDir"`
	ExecutorImage           string `json:"executorImage"`
	ExecutorImagePullPolicy string `json:"executorImagePullPolicy"`
	ExecutorVerbose         string `json:"executorVerbose"`
}

// LoadCAPKKRuntimeConfig reads a mounted ConfigMap, then fills empty fields
// from the environment and package defaults. An unreadable or invalid file
// falls back to the environment and defaults.
func LoadCAPKKRuntimeConfig() CAPKKRuntimeConfig {
	path := os.Getenv(capkkConfigFile.env)
	cfg := readCAPKKRuntimeConfig(cmp.Or(path, capkkConfigFile.def), path != "")
	cfg.ProjectDir = cmp.Or(cfg.ProjectDir, Getenv(capkkProjectDir), capkkProjectDir.def)
	cfg.BinaryDir = cmp.Or(cfg.BinaryDir, Getenv(capkkBinaryDir), capkkBinaryDir.def)
	cfg.WorkDir = cmp.Or(cfg.WorkDir, Getenv(capkkWorkDir), capkkWorkDir.def)
	cfg.CloudConfigPath = cmp.Or(cfg.CloudConfigPath, Getenv(capkkCloudConfigPath), capkkCloudConfigPath.def)
	cfg.KubeconfigPath = cmp.Or(cfg.KubeconfigPath, Getenv(capkkKubeconfigPath), Getenv(CAPKKWorkclusterKubeconfig), CAPKKComponentKubeconfigPath)
	cfg.DefaultsDir = cmp.Or(cfg.DefaultsDir, Getenv(capkkDefaultsDir), capkkDefaultsDir.def)
	cfg.ExecutorImage = cmp.Or(cfg.ExecutorImage, Getenv(ExecutorImage), ExecutorImage.def)
	cfg.ExecutorImagePullPolicy = cmp.Or(cfg.ExecutorImagePullPolicy, Getenv(ExecutorImagePullPolicy), ExecutorImagePullPolicy.def)
	cfg.ExecutorVerbose = cmp.Or(cfg.ExecutorVerbose, Getenv(ExecutorVerbose), ExecutorVerbose.def)

	return cfg
}

func readCAPKKRuntimeConfig(path string, explicit bool) CAPKKRuntimeConfig {
	data, err := os.ReadFile(path)
	if err != nil {
		if explicit || !errors.Is(err, fs.ErrNotExist) {
			klog.Warningf("Read CAPKK runtime configuration %q: %v", path, err)
		}
		return CAPKKRuntimeConfig{}
	}
	var cfg CAPKKRuntimeConfig
	if err := yaml.UnmarshalStrict(data, &cfg); err != nil {
		klog.Warningf("Decode CAPKK runtime configuration %q: %v", path, err)
		return CAPKKRuntimeConfig{}
	}

	return cfg
}
