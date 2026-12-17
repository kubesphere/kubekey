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

// Package capkk_test. CAPKK's Flannel artifact URL (assembled from shared core
// defaults) must render cleanly with the selected Flannel version.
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

func TestCAPKKFlannelArtifactURL(t *testing.T) {
	dir := assembleCAPKKProject(t)
	downloadDefaultsPath := filepath.Join(dir, "roles/defaults/defaults/main/10-download.yaml")
	raw, err := os.ReadFile(downloadDefaultsPath)
	require.NoError(t, err, "read %s", downloadDefaultsPath)

	var defaults map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &defaults), "parse download defaults")

	download, ok := defaults["download"].(map[string]any)
	require.True(t, ok, "download defaults are a map")
	artifactURLs, ok := download["artifact_url"].(map[string]any)
	require.True(t, ok, "download.artifact_url is a map")
	flannelTemplate, ok := artifactURLs["flannel"].(string)
	require.True(t, ok, "download.artifact_url.flannel is a string")

	// First pass resolves .zone (producing the inner {{ .version }} template),
	// matching how core defaults load; second pass renders the concrete version.
	defaults["zone"] = ""
	urlTemplate, err := tmpl.Parse(defaults, flannelTemplate)
	require.NoError(t, err, "resolve Flannel artifact URL template")
	rendered, err := tmpl.Parse(map[string]any{"version": "v0.28.9"}, string(urlTemplate))
	require.NoError(t, err, "render Flannel artifact URL")

	assert.Equal(t,
		"https://github.com/flannel-io/flannel/releases/download/v0.28.9/flannel.tgz",
		strings.TrimSpace(string(rendered)))
	assert.NotContains(t, string(rendered), "<no value>")
}
