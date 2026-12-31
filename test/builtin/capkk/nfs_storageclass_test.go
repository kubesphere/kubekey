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
// storage_class.nfs.default, independently of storage_class.local.default.
package capkk_test

import (
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkNFSStorageClassValuesFile = "../../../builtin/roles/storageclass/nfs/templates/values.yaml"

func TestCAPKKNFSStorageClassDefaultFlag(t *testing.T) {
	raw, err := os.ReadFile(capkkNFSStorageClassValuesFile)
	require.NoError(t, err, "read %s", capkkNFSStorageClassValuesFile)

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
				"image_registry": map[string]any{"k8sio_registry": "registry.example.com"},
				"storage_class": map[string]any{
					"local": map[string]any{"default": tc.localDefault},
					"nfs": map[string]any{
						"default": tc.nfsDefault,
						"server":  "192.0.2.10",
						"path":    "/share/kubernetes",
					},
				},
			}, string(raw))
			require.NoError(t, err, "render NFS Helm values")
			assert.Contains(t, string(rendered), "defaultClass: "+strconv.FormatBool(tc.nfsDefault))
		})
	}
}
