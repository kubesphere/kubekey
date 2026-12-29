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

// Package capkk_test. The NFS StorageClass default flag must follow
// sc.nfs.default, independently of sc.local.default.
package capkk_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkNFSStorageClassFile = "../../../builtin/capkk/roles/install/storageclass/tasks/nfs.yaml"

func TestCAPKKNFSStorageClassDefaultFlag(t *testing.T) {
	tasks := loadCAPKKTasks(t, capkkNFSStorageClassFile)
	command, ok := findTask(t, tasks, "Deploy nfs provisioner")["command"].(string)
	require.True(t, ok, "Deploy nfs provisioner has a command")

	testcases := []struct {
		name         string
		localDefault bool
		nfsDefault   bool
	}{
		{
			name:         "NFS follows its own false default while local is default",
			localDefault: true,
			nfsDefault:   false,
		},
		{
			name:         "NFS can be default while local is not default",
			localDefault: false,
			nfsDefault:   true,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			rendered, err := tmpl.Parse(map[string]any{
				"work_dir":                "/var/lib/kubekey",
				"nfs_provisioner_version": "4.0.19",
				"sc": map[string]any{
					"local": map[string]any{"default": tc.localDefault},
					"nfs": map[string]any{
						"default": tc.nfsDefault,
						"server":  "192.0.2.10",
						"path":    "/share/kubernetes",
					},
				},
			}, command)
			require.NoError(t, err, "render Deploy nfs provisioner command")
			assert.Contains(t, string(rendered), "--set storageClass.defaultClass="+strconv.FormatBool(tc.nfsDefault))
		})
	}
}
