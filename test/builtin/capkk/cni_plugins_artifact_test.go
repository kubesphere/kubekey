//go:build builtin
// +build builtin

/*
Copyright 2026 The KubeSphere Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package capkk_test. CAPKK's cni_plugins artifact URL must use the China
// mirror for kkzone cn and GitHub for other zones, matching the rest of the
// artifact defaults and the core KubeKey download configuration.
package capkk_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

func TestCAPKKCNIPluginsArtifactURL(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(assembleCAPKKProject(t), "roles/defaults/defaults/main/10-download.yaml"))
	require.NoError(t, err, "read download defaults")

	var defaults map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &defaults), "parse download defaults")

	download, ok := defaults["download"].(map[string]any)
	require.True(t, ok, "download defaults are a map")
	artifactURLs, ok := download["artifact_url"].(map[string]any)
	require.True(t, ok, "download.artifact_url is a map")
	cniPlugins, ok := artifactURLs["cni_plugins"].(string)
	require.True(t, ok, "download.artifact_url.cni_plugins is a string")

	const version = "v1.9.1"
	testcases := []struct {
		name string
		arch string
		zone string
		want string
	}{
		{
			name: "cn amd64 uses China mirror",
			arch: "amd64",
			zone: "cn",
			want: "https://kubekey.pek3b.qingstor.com/github.com/containernetworking/plugins/releases/download/v1.9.1/cni-plugins-linux-amd64-v1.9.1.tgz",
		},
		{
			name: "cn arm64 uses China mirror",
			arch: "arm64",
			zone: "cn",
			want: "https://kubekey.pek3b.qingstor.com/github.com/containernetworking/plugins/releases/download/v1.9.1/cni-plugins-linux-arm64-v1.9.1.tgz",
		},
		{
			name: "non-cn amd64 uses GitHub",
			arch: "amd64",
			zone: "us",
			want: "https://github.com/containernetworking/plugins/releases/download/v1.9.1/cni-plugins-linux-amd64-v1.9.1.tgz",
		},
		{
			name: "non-cn arm64 uses GitHub",
			arch: "arm64",
			zone: "us",
			want: "https://github.com/containernetworking/plugins/releases/download/v1.9.1/cni-plugins-linux-arm64-v1.9.1.tgz",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			defaults["zone"] = tc.zone
			urlTemplate, err := tmpl.Parse(defaults, cniPlugins)
			require.NoError(t, err, "resolve cni_plugins URL template")
			rendered, err := tmpl.Parse(map[string]any{
				"version": version,
				"arch":    tc.arch,
			}, string(urlTemplate))
			require.NoError(t, err, "render cni_plugins URL")
			assert.Equal(t, tc.want, strings.TrimSpace(string(rendered)))
			assert.NotContains(t, string(rendered), "<no value>")
		})
	}
}
