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

// Package capkk_test. In the shared-role CAPKK project, Cilium is deployed via
// its Helm chart archive (download.artifact_url.cilium) and node artifacts are
// fetched dynamically by .item.artifact rather than reusing the Helm URL.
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

func TestCAPKKCiliumArtifactDownloadURL(t *testing.T) {
	dir := assembleCAPKKProject(t)

	// Verify download/node resolves each artifact via its own key rather than
	// hardcoding another artifact's URL (e.g. helm).
	nodeDownloadTasks := loadCAPKKTasks(t, filepath.Join(dir, "roles/download/node/tasks/main.yaml"))
	nodeTask := findTask(t, nodeDownloadTasks, "Node artifacts | Download the selected binaries into the executor cache")
	httpGet, ok := nodeTask["http_get_file"].(map[string]any)
	require.True(t, ok, "http_get_file arguments are a map")
	urlExpr, ok := httpGet["url"].(string)
	require.True(t, ok, "http_get_file.url is a string")

	const (
		artifactURL = "https://example.com/cilium-linux-amd64.tar.gz"
		helmURL     = "https://example.com/helm-v3.18.0-linux-amd64.tar.gz"
	)
	renderedNodeURL, err := tmpl.Parse(map[string]any{
		"item": map[string]any{"artifact": "ciliumcli", "arch": "amd64"},
		"download": map[string]any{
			"artifact_url": map[string]any{
				"ciliumcli": artifactURL,
				"helm":      helmURL,
			},
		},
	}, urlExpr)
	require.NoError(t, err, "render node artifact URL")
	assert.Equal(t, artifactURL, strings.TrimSpace(string(renderedNodeURL)))
	assert.NotContains(t, string(renderedNodeURL), helmURL)

	// Verify Cilium's chart URL in the assembled defaults resolves to the Cilium chart.
	raw, err := os.ReadFile(filepath.Join(dir, "roles/defaults/defaults/main/10-download.yaml"))
	require.NoError(t, err)
	var defaults map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &defaults))
	download := defaults["download"].(map[string]any)
	artifactURLs := download["artifact_url"].(map[string]any)
	ciliumTemplate, ok := artifactURLs["cilium"].(string)
	require.True(t, ok, "download.artifact_url.cilium is a string")

	defaults["zone"] = ""
	urlTemplate, err := tmpl.Parse(defaults, ciliumTemplate)
	require.NoError(t, err)
	renderedCiliumURL, err := tmpl.Parse(map[string]any{"version": "1.17.0"}, string(urlTemplate))
	require.NoError(t, err)
	assert.Equal(t, "https://helm.cilium.io/cilium-1.17.0.tgz", strings.TrimSpace(string(renderedCiliumURL)))
	assert.NotContains(t, string(renderedCiliumURL), "<no value>")
}
