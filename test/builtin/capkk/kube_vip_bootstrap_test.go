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

// Package capkk_test. CAPKK installs the kube-vip static Pod before the Cluster
// API cloud-config runs "kubeadm init". On Kubernetes 1.29+ the admin.conf
// identity cannot pass RBAC during bootstrap, while super-admin.conf can. The
// role must switch the manifest to super-admin.conf only for the initial
// control-plane node, then switch back to admin.conf after runcmd. Joined
// control-plane nodes only have admin.conf, so their kubeadm join command must
// not trigger the switch. These tests read the actual bundled task file and
// evaluate its when expressions with the same template evaluator as KubeKey.
package capkk_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const (
	cloudConfigTasksFile = "../../../builtin/capkk/roles/install/cloud-config/tasks/main.yaml"
	switchToSuperAdmin   = "Kube-vip | Use super-admin kubeconfig during kubeadm init"
	restoreAdmin         = "Kube-vip | Restore admin kubeconfig after kubeadm init"
)

func TestKubeVIPBootstrapKubeconfigSwitch(t *testing.T) {
	tasks := loadCloudConfigTasks(t)
	switchWhen := taskWhen(t, tasks, switchToSuperAdmin)
	restoreWhen := taskWhen(t, tasks, restoreAdmin)

	testcases := []struct {
		name, endpointType, kubeVersion string
		roles, runcmd                   []any
		want                            bool
	}{
		{"kube-vip control-plane init on Kubernetes 1.34", "kube_vip", "v1.34.3", []any{"control-plane", "master", "worker"}, []any{"kubeadm init --config /run/kubeadm/kubeadm.yaml --v=5 && touch /run/cluster-api/bootstrap-success.complete"}, true},
		{"kube-vip master init at the minimum supported version", "kube_vip", "v1.29.0", []any{"master"}, []any{"kubeadm init --config /run/kubeadm/kubeadm.yaml"}, true},
		{"kube-vip control-plane join keeps admin.conf", "kube_vip", "v1.34.3", []any{"control-plane", "master"}, []any{"kubeadm join 192.0.2.100:6443 --token abcdef.0123456789abcdef --control-plane --certificate-key key"}, false},
		{"kube-vip worker join keeps admin.conf", "kube_vip", "v1.34.3", []any{"worker"}, []any{"kubeadm join 192.0.2.100:6443 --token abcdef.0123456789abcdef"}, false},
		{"Kubernetes before 1.29 has no super-admin.conf", "kube_vip", "v1.28.15", []any{"control-plane", "master"}, []any{"kubeadm init --config /run/kubeadm/kubeadm.yaml"}, false},
		{"non kube-vip endpoint", "dns", "v1.34.3", []any{"control-plane", "master"}, []any{"kubeadm init --config /run/kubeadm/kubeadm.yaml"}, false},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			vars := bootstrapVars(tc.endpointType, tc.kubeVersion, tc.roles, tc.runcmd)
			assert.Equal(t, tc.want, allConditionsActive(t, switchWhen, vars), "switch to super-admin.conf")
			assert.Equal(t, tc.want, allConditionsActive(t, restoreWhen, vars), "restore admin.conf")
		})
	}
}

func bootstrapVars(endpointType, kubeVersion string, roles, runcmd []any) map[string]any {
	return map[string]any{
		"kubernetes": map[string]any{
			"control_plane_endpoint": map[string]any{"type": endpointType},
			"roles":                  roles,
		},
		"kube_version": kubeVersion,
		"cloud_config": map[string]any{"runcmd": runcmd},
	}
}

func TestKubeVIPBootstrapSwitchCommands(t *testing.T) {
	tasks := loadCloudConfigTasks(t)
	assert.Contains(t, taskCommand(t, tasks, switchToSuperAdmin),
		"s#path: /etc/kubernetes/admin.conf#path: /etc/kubernetes/super-admin.conf#")
	assert.Contains(t, taskCommand(t, tasks, restoreAdmin),
		"s#path: /etc/kubernetes/super-admin.conf#path: /etc/kubernetes/admin.conf#")
}

func loadCloudConfigTasks(t *testing.T) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(cloudConfigTasksFile)
	require.NoError(t, err, "read %s", cloudConfigTasksFile)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", cloudConfigTasksFile)

	return tasks
}

func taskWhen(t *testing.T, tasks []map[string]any, name string) []string {
	t.Helper()
	when := conditionList(findTask(t, tasks, name)["when"])
	require.NotEmpty(t, when, "task %q has no when conditions", name)

	return when
}

func taskCommand(t *testing.T, tasks []map[string]any, name string) string {
	t.Helper()
	command, _ := findTask(t, tasks, name)["command"].(string)
	require.NotEmpty(t, command, "task %q has no command", name)

	return strings.TrimSpace(command)
}

func findTask(t *testing.T, tasks []map[string]any, name string) map[string]any {
	t.Helper()
	for _, task := range tasks {
		if task["name"] == name {
			return task
		}
	}
	require.FailNow(t, "task not found", "name %q", name)

	return nil
}

func conditionList(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		conditions := make([]string, 0, len(typed))
		for _, item := range typed {
			if condition, ok := item.(string); ok {
				conditions = append(conditions, condition)
			}
		}
		return conditions
	default:
		return nil
	}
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
