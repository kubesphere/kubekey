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

// Package capkk_test. The Cilium CLI install task has no loop, so its binary
// path must use binary_type rather than the loop-scoped item variable.
package capkk_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkCiliumInstallFile = "../../../builtin/capkk/roles/install/cni/tasks/cilium.yaml"

func TestCAPKKCiliumCLIInstallPath(t *testing.T) {
	tasks := loadCAPKKTasks(t, capkkCiliumInstallFile)
	task := findTask(t, tasks, "Sync cilium cli package")

	copyArgs, ok := task["copy"].(map[string]any)
	require.True(t, ok, "copy arguments are a map")
	src, ok := copyArgs["src"].(string)
	require.True(t, ok, "copy.src is a string")

	testcases := []struct {
		binaryType string
		want       string
	}{
		{
			binaryType: "amd64",
			want:       "/var/lib/kubekey/cni/cilium/ciliumcli-v0.21.0/amd64",
		},
		{
			binaryType: "arm64",
			want:       "/var/lib/kubekey/cni/cilium/ciliumcli-v0.21.0/arm64",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.binaryType, func(t *testing.T) {
			rendered, err := tmpl.Parse(map[string]any{
				"binary_dir":        "/var/lib/kubekey",
				"ciliumcli_version": "v0.21.0",
				"binary_type":       tc.binaryType,
			}, src)
			require.NoError(t, err, "render ciliumcli source path")
			assert.Equal(t, tc.want, strings.TrimSpace(string(rendered)))
			assert.NotContains(t, string(rendered), "<no value>")
		})
	}
}
