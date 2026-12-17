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
// "kube_vip", while the core KubeKey API spells it "kube-vip". The shared
// precheck and uninstall roles assembled into the CAPKK project must accept
// both spellings so neither CAPKK nor core clusters skip validation or cleanup.
package capkk_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

func TestCAPKKKubeVIPEndpointTypeConditions(t *testing.T) {
	dir := assembleCAPKKProject(t)
	precheckTasks := loadCAPKKTasks(t, filepath.Join(dir, "roles/precheck/kubernetes/tasks/main.yaml"))
	uninstallTasks := loadCAPKKTasks(t, filepath.Join(dir, "roles/uninstall/kubernetes/tasks/network_managed.yaml"))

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
			name:         "core kube-vip endpoint runs precheck and cleanup",
			endpointType: "kube-vip",
			want:         true,
		},
		{
			name:         "non-kube-vip endpoint skips kube-vip precheck and cleanup",
			endpointType: "dns",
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
					name: "Kubernetes | Validate kube-vip address",
					when: taskWhenConditions(t, precheckTasks, "Kubernetes | Validate kube-vip address"),
				},
				{
					name: "Network | Remove and verify kube-vip address and neighbor entries",
					when: taskWhenConditions(t, uninstallTasks, "Network | Remove and verify kube-vip address and neighbor entries"),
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

func assembleCAPKKProject(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "../../../hack/assemble-capkk-project.sh", dir).CombinedOutput()
	require.NoError(t, err, "%s", out)

	return dir
}

func loadCAPKKTasks(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", path)

	return tasks
}

func findTask(t *testing.T, tasks []map[string]any, name string) map[string]any {
	t.Helper()

	for _, task := range tasks {
		if task["name"] == name {
			return task
		}
	}
	require.FailNowf(t, "task not found", "task %q not found", name)
	return nil
}

func taskCommand(t *testing.T, tasks []map[string]any, name string) string {
	t.Helper()

	command, ok := findTask(t, tasks, name)["command"].(string)
	require.True(t, ok, "task %q has no command", name)
	return command
}

func conditionList(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		res := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				res = append(res, s)
			}
		}
		return res
	default:
		return nil
	}
}

func taskWhenConditions(t *testing.T, tasks []map[string]any, name string) []string {
	t.Helper()
	conditions := conditionList(findTask(t, tasks, name)["when"])
	require.NotEmpty(t, conditions, "task %q has no when conditions", name)

	return conditions
}

func allConditionsActive(t *testing.T, conditions []string, vars map[string]any) bool {
	t.Helper()

	for _, condition := range conditions {
		if !kkprojectv1.IsTmplSyntax(condition) {
			condition = kkprojectv1.ParseTmplSyntax(condition)
		}
		active, err := tmpl.ParseBool(vars, condition)
		require.NoError(t, err, "evaluating %q", condition)
		if !active {
			return false
		}
	}

	return true
}
