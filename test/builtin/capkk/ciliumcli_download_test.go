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

// Package capkk_test. The ciliumcli artifact task must check and download the
// cilium-cli archive, not the Helm archive.
package capkk_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkDownloadBinaryFile = "../../../builtin/capkk/roles/init/init-artifacts/tasks/download_binary.yaml"

func TestCAPKKCiliumCLIDownloadURL(t *testing.T) {
	tasks := loadCAPKKTasks(t, capkkDownloadBinaryFile)
	command := taskCommand(t, tasks, "Check binaries for ciliumcli")

	const (
		ciliumCLIURL = "https://example.com/cilium-linux-amd64.tar.gz"
		helmURL      = "https://example.com/helm-v3.18.0-linux-amd64.tar.gz"
	)
	vars := map[string]any{
		"binary_dir":        "/var/lib/kubekey",
		"item":              "amd64",
		"cilium_version":    "1.17.0",
		"ciliumcli_version": "v0.21.0",
		"artifact": map[string]any{
			"artifact_url": map[string]any{
				"ciliumcli": map[string]any{"amd64": ciliumCLIURL},
				"helm":      map[string]any{"amd64": helmURL},
			},
		},
	}

	rendered, err := tmpl.Parse(vars, command)
	require.NoError(t, err, "render ciliumcli download command")

	output := string(rendered)
	assert.Equal(t, 2, strings.Count(output, ciliumCLIURL), "both HTTP check and download must use ciliumcli URL")
	assert.NotContains(t, output, helmURL, "ciliumcli download must not use the Helm URL")
}
