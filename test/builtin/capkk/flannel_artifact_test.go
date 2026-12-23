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

// Package capkk_test. CAPKK's Flannel artifact URL must use the same
// flannel_version variable that the download task checks.
package capkk_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkArtifactDefaultsFile = "../../../builtin/capkk/roles/init/init-artifacts/defaults/main.yaml"

func TestCAPKKFlannelArtifactURL(t *testing.T) {
	raw, err := os.ReadFile(capkkArtifactDefaultsFile)
	require.NoError(t, err, "read %s", capkkArtifactDefaultsFile)

	var defaults map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &defaults), "parse artifact defaults")

	artifact, ok := defaults["artifact"].(map[string]any)
	require.True(t, ok, "artifact defaults are a map")
	artifactURLs, ok := artifact["artifact_url"].(map[string]any)
	require.True(t, ok, "artifact.artifact_url is a map")
	flannelURL, ok := artifactURLs["flannel"].(string)
	require.True(t, ok, "artifact.artifact_url.flannel is a string")

	rendered, err := tmpl.Parse(map[string]any{"flannel_version": "v0.28.9"}, flannelURL)
	require.NoError(t, err, "render Flannel artifact URL")

	assert.Equal(t,
		"https://github.com/flannel-io/flannel/releases/download/v0.28.9/flannel.tgz",
		strings.TrimSpace(string(rendered)))
	assert.NotContains(t, string(rendered), "<no value>")
}
