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

// Package capkk_test. CAPKK's KKCluster API spells the kube-vip endpoint type
// "kube_vip", while the core KubeKey API spells it "kube-vip". The CAPKK
// precheck and uninstall tasks must use the CAPKK value, otherwise the address
// check and stale VIP cleanup are silently skipped for every CAPKK cluster.
package capkk_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const (
	capkkKubeVIPPrecheckFile  = "../../../builtin/capkk/roles/precheck/env_check/tasks/kubernetes.yaml"
	capkkKubeVIPUninstallFile = "../../../builtin/capkk/roles/uninstall/kubernetes/tasks/network.yaml"
)

func TestCAPKKKubeVIPEndpointTypeConditions(t *testing.T) {
	precheckTasks := loadCAPKKTasks(t, capkkKubeVIPPrecheckFile)
	uninstallTasks := loadCAPKKTasks(t, capkkKubeVIPUninstallFile)

	testcases := []struct {
		name         string
		endpointType string
		want         bool
	}{
		{
			name:         "CAPKK kube_vip endpoint runs precheck and cleanup",
			endpointType: "kube_vip",
			want:         true,
		},
		{
			name:         "core kube-vip spelling does not satisfy CAPKK tasks",
			endpointType: "kube-vip",
			want:         false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			tasks := []struct {
				name string
				when []string
			}{
				{
					name: "Check kubevip if valid",
					when: taskWhenConditions(t, precheckTasks, "Check kubevip if valid"),
				},
				{
					name: "Delete arp by kube-vip",
					when: taskWhenConditions(t, uninstallTasks, "Delete arp by kube-vip"),
				},
			}
			vars := map[string]any{
				"kubernetes": map[string]any{
					"control_plane_endpoint": map[string]any{
						"type": tc.endpointType,
					},
				},
			}

			for _, task := range tasks {
				assert.Equal(t, tc.want, allConditionsActive(t, task.when, vars), task.name)
			}
		})
	}
}

func loadCAPKKTasks(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", path)

	return tasks
}

func taskWhenConditions(t *testing.T, tasks []map[string]any, name string) []string {
	t.Helper()
	conditions := conditionList(findTask(t, tasks, name)["when"])
	require.NotEmpty(t, conditions, "task %q has no when conditions", name)

	return conditions
}
