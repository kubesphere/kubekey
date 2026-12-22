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

// Package capkk_test. CAPKK's kube-vip address precheck accepts IPv6 VIPs and
// must reject a VIP that matches either address family assigned to a node.
package capkk_test

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkKubeVIPConflictPrecheckFile = "../../../builtin/capkk/roles/precheck/env_check/tasks/kubernetes.yaml"

func TestCAPKKKubeVIPConflictChecksIPv6(t *testing.T) {
	tasks := loadCAPKKKubeVIPConflictPrecheckTasks(t, capkkKubeVIPConflictPrecheckFile)
	task := findTask(t, tasks, "Check kubevip if valid")

	assertArgs, ok := task["assert"].(map[string]any)
	require.True(t, ok, "assert arguments are a map")
	that, ok := assertArgs["that"].([]any)
	require.True(t, ok, "assert.that is a list")
	require.GreaterOrEqual(t, len(that), 3)
	existingIPExpr, ok := that[2].(string)
	require.True(t, ok, "the address-conflict expression is a string")
	existingIPExpr = strings.TrimSpace(existingIPExpr)

	testcases := []struct {
		name          string
		vip           string
		nodeIPv4      string
		nodeIPv6      string
		wantAvailable bool
	}{
		{
			name:          "unused IPv4 VIP passes",
			vip:           "192.0.2.100",
			nodeIPv4:      "192.0.2.10",
			nodeIPv6:      "2001:db8::10",
			wantAvailable: true,
		},
		{
			name:          "unused IPv6 VIP passes",
			vip:           "2001:db8::100",
			nodeIPv4:      "192.0.2.10",
			nodeIPv6:      "2001:db8::10",
			wantAvailable: true,
		},
		{
			name:          "IPv4 VIP matching a node fails",
			vip:           "192.0.2.10",
			nodeIPv4:      "192.0.2.10",
			nodeIPv6:      "2001:db8::10",
			wantAvailable: false,
		},
		{
			name:          "IPv6 VIP matching a node fails",
			vip:           "2001:db8::10",
			nodeIPv4:      "192.0.2.10",
			nodeIPv6:      "2001:db8::10",
			wantAvailable: false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			vars := map[string]any{
				"groups": map[string]any{
					"all": []any{"node1"},
				},
				"hostvars": map[string]any{
					"node1": map[string]any{
						"internal_ipv4": tc.nodeIPv4,
						"internal_ipv6": tc.nodeIPv6,
					},
				},
				"kubernetes": map[string]any{
					"control_plane_endpoint": map[string]any{
						"kube_vip": map[string]any{
							"address": tc.vip,
						},
					},
				},
			}

			rendered, err := tmpl.Parse(vars, existingIPExpr)
			require.NoError(t, err, "render address-conflict expression")
			available, err := strconv.ParseBool(strings.TrimSpace(string(rendered)))
			require.NoError(t, err, "parse rendered address-conflict expression %q", rendered)
			assert.Equal(t, tc.wantAvailable, available)
		})
	}
}

func loadCAPKKKubeVIPConflictPrecheckTasks(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", path)

	return tasks
}
