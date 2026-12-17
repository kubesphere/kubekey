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

// Package capkk_test. The shared CNI role assembled into CAPKK derives Flannel
// podCidr and podCidrv6 from cni.pod_cidr; referring to undefined variables
// would render invalid podCidr values.
package capkk_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

func TestCAPKKFlannelPodCIDRValues(t *testing.T) {
	dir := assembleCAPKKProject(t)
	valuesPath := filepath.Join(dir, "roles/cni/flannel/templates/values.yaml")
	raw, err := os.ReadFile(valuesPath)
	require.NoError(t, err, "read %s", valuesPath)

	vars := map[string]any{
		"cni": map[string]any{
			"pod_cidr":        "10.244.0.0/16,fd00:244::/64",
			"flannel_version": "v0.27.4",
		},
		"image_registry": map[string]any{
			"ghcrio_registry": "ghcr.io",
			"k8sio_registry":  "registry.k8s.io",
		},
	}
	rendered, err := tmpl.Parse(vars, string(raw))
	require.NoError(t, err, "render Flannel values")

	assert.Contains(t, string(rendered), "podCidr: 10.244.0.0/16")
	assert.Contains(t, string(rendered), "podCidrv6: fd00:244::/64")
	assert.NotContains(t, string(rendered), "<no value>")
}
