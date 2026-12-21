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

// Package capkk_test. CAPKK's CNI role defines ipv4_pods_cidr and
// ipv6_pods_cidr. The Flannel Helm values must read those variables; referring
// to nonexistent ipv4_pod_cidr / ipv6_pod_cidr variables renders invalid
// podCidr values.
package capkk_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkCNIDefaultsFile = "../../../builtin/capkk/roles/install/cni/defaults/main.yaml"

func TestCAPKKFlannelPodCIDRValues(t *testing.T) {
	raw, err := os.ReadFile(capkkCNIDefaultsFile)
	require.NoError(t, err, "read %s", capkkCNIDefaultsFile)

	var defaults map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &defaults), "parse CNI defaults")

	cni, ok := defaults["cni"].(map[string]any)
	require.True(t, ok, "cni defaults are a map")
	require.Contains(t, cni, "ipv4_pods_cidr")
	require.Contains(t, cni, "ipv6_pods_cidr")

	flannel, ok := cni["flannel"].(map[string]any)
	require.True(t, ok, "cni.flannel defaults are a map")
	values, ok := flannel["values"].(string)
	require.True(t, ok, "cni.flannel.values is a string")

	// The real defaults define only the plural "pods" names. Render the
	// Flannel values with exactly those names, so a reference to the singular
	// spellings stays unresolved.
	vars := map[string]any{
		"cni": map[string]any{
			"ipv4_pods_cidr": "10.244.0.0/16",
			"ipv6_pods_cidr": "fd00:244::/64",
		},
		"dockerio_registry": "docker.io",
	}
	rendered, err := tmpl.Parse(vars, values)
	require.NoError(t, err, "render Flannel values")

	assert.Contains(t, string(rendered), "podCidr: 10.244.0.0/16")
	assert.Contains(t, string(rendered), "podCidrv6: fd00:244::/64")
	assert.NotContains(t, string(rendered), "<no value>")
}
