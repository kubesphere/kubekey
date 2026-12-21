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

// Package core_test. In kube-vip mode, a control-plane node that also has the
// worker role must keep resolving control_plane_endpoint to the VIP after kubeadm
// init/join. Its kubelet, kube-proxy and kubectl then still reach a healthy API
// server through kube-vip when the local API server is unavailable. Pure
// control-plane nodes, and every node when the endpoint type is haproxy, keep
// using loopback. The rules are expressed as YAML "when" conditions, so this
// test reads the init/join task files and evaluates those exact expressions.
package core_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"

	builtin "github.com/kubesphere/kubekey/v4/builtin"
	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const (
	endpointInitResetTask   = "Init | Reset local DNS for control_plane_endpoint"
	endpointJoinCPResetTask = "Join | Reset local DNS on control plane nodes"
	endpointJoinHAProxyTask = "Join | Reset local DNS on worker nodes (for haproxy endpoint)"
	initKubernetesTaskFile  = "roles/kubernetes/init-kubernetes/tasks/init_kubernetes.yaml"
	joinKubernetesTaskFile  = "roles/kubernetes/join-kubernetes/tasks/main.yaml"
)

// loadEndpointResetWhens returns the complete when list for the named tasks.
// Conditions of an enclosing block are prepended to those of its child tasks.
func loadEndpointResetWhens(t *testing.T, file string) map[string][]string {
	t.Helper()

	raw, err := builtin.BuiltinPlaybook.ReadFile(file)
	require.NoError(t, err, "read %s", file)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", file)

	result := make(map[string][]string)
	var collect func(items []map[string]any, inherited []string)
	collect = func(items []map[string]any, inherited []string) {
		for _, task := range items {
			when := append(append([]string{}, inherited...), endpointConditionList(task["when"])...)
			if name, _ := task["name"].(string); name != "" && len(when) > 0 {
				result[name] = when
			}
			block, ok := task["block"].([]any)
			if !ok {
				continue
			}
			children := make([]map[string]any, 0, len(block))
			for _, item := range block {
				if child, ok := item.(map[string]any); ok {
					children = append(children, child)
				}
			}
			collect(children, when)
		}
	}
	collect(tasks, nil)

	return result
}

func endpointConditionList(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if condition, ok := item.(string); ok {
				out = append(out, condition)
			}
		}
		return out
	default:
		return nil
	}
}

// endpointResetActive evaluates a task's when list the same way the assert
// module does: wrap a bare expression in template syntax, then parse it as bool.
func endpointResetActive(t *testing.T, when []string, vars map[string]any) bool {
	t.Helper()
	require.NotEmpty(t, when, "task has no when conditions")

	for _, condition := range when {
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

func endpointResetVars(endpointType, localAddress, node string, controlPlane, workers []any) map[string]any {
	return map[string]any{
		"inventory_hostname": node,
		"groups": map[string]any{
			"kube_control_plane": controlPlane,
			"kube_worker":        workers,
		},
		"kubernetes": map[string]any{
			"control_plane_endpoint": map[string]any{
				"type": endpointType,
				"local": map[string]any{
					"address": localAddress,
				},
			},
		},
	}
}

func TestKubeVIPInitLocalDNSReset(t *testing.T) {
	resetWhen := loadEndpointResetWhens(t, initKubernetesTaskFile)[endpointInitResetTask]

	testcases := []struct {
		name         string
		endpointType string
		localAddress string
		workers      []any
		wantReset    bool
	}{
		{
			name:         "kube-vip control-plane and worker keeps the VIP mapping",
			endpointType: "kube-vip",
			workers:      []any{"cp1"},
			wantReset:    false,
		},
		{
			name:         "kube-vip control-plane only resets to loopback",
			endpointType: "kube-vip",
			workers:      []any{"worker1"},
			wantReset:    true,
		},
		{
			name:         "haproxy control-plane and worker resets to loopback",
			endpointType: "haproxy",
			workers:      []any{"cp1"},
			wantReset:    true,
		},
		{
			name:         "local endpoint without an address resets to loopback",
			endpointType: "local",
			wantReset:    true,
		},
		{
			name:         "local endpoint with an external address is not reset",
			endpointType: "local",
			localAddress: "192.0.2.10",
			wantReset:    false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			vars := endpointResetVars(tc.endpointType, tc.localAddress, "cp1", []any{"cp1"}, tc.workers)
			assert.Equal(t, tc.wantReset, endpointResetActive(t, resetWhen, vars))
		})
	}
}

func TestKubeVIPJoinLocalDNSReset(t *testing.T) {
	tasks := loadEndpointResetWhens(t, joinKubernetesTaskFile)
	cpResetWhen := tasks[endpointJoinCPResetTask]
	haproxyResetWhen := tasks[endpointJoinHAProxyTask]

	testcases := []struct {
		name           string
		endpointType   string
		localAddress   string
		node           string
		controlPlane   []any
		workers        []any
		wantCPReset    bool
		wantHAProxySet bool
	}{
		{
			name:           "kube-vip control-plane and worker keeps the VIP mapping",
			endpointType:   "kube-vip",
			node:           "cp1",
			controlPlane:   []any{"cp1", "cp2", "cp3"},
			workers:        []any{"cp1", "cp2", "cp3"},
			wantCPReset:    false,
			wantHAProxySet: false,
		},
		{
			name:           "kube-vip control-plane only resets to loopback",
			endpointType:   "kube-vip",
			node:           "cp1",
			controlPlane:   []any{"cp1", "cp2", "cp3"},
			workers:        []any{"worker1"},
			wantCPReset:    true,
			wantHAProxySet: false,
		},
		{
			name:           "kube-vip worker only keeps the VIP mapping",
			endpointType:   "kube-vip",
			node:           "worker1",
			controlPlane:   []any{"cp1", "cp2", "cp3"},
			workers:        []any{"worker1"},
			wantCPReset:    false,
			wantHAProxySet: false,
		},
		{
			name:           "haproxy control-plane and worker resets to local haproxy",
			endpointType:   "haproxy",
			node:           "cp1",
			controlPlane:   []any{"cp1"},
			workers:        []any{"cp1"},
			wantCPReset:    true,
			wantHAProxySet: true,
		},
		{
			name:           "haproxy worker only resets to local haproxy",
			endpointType:   "haproxy",
			node:           "worker1",
			controlPlane:   []any{"cp1"},
			workers:        []any{"worker1"},
			wantCPReset:    false,
			wantHAProxySet: true,
		},
		{
			name:           "haproxy control-plane only resets to loopback",
			endpointType:   "haproxy",
			node:           "cp1",
			controlPlane:   []any{"cp1"},
			workers:        []any{"worker1"},
			wantCPReset:    true,
			wantHAProxySet: false,
		},
		{
			name:           "local endpoint with an external address is not reset",
			endpointType:   "local",
			localAddress:   "192.0.2.10",
			node:           "cp1",
			controlPlane:   []any{"cp1"},
			workers:        []any{"cp1"},
			wantCPReset:    false,
			wantHAProxySet: false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			vars := endpointResetVars(tc.endpointType, tc.localAddress, tc.node, tc.controlPlane, tc.workers)
			assert.Equal(t, tc.wantCPReset, endpointResetActive(t, cpResetWhen, vars), "control-plane reset task")
			assert.Equal(t, tc.wantHAProxySet, endpointResetActive(t, haproxyResetWhen, vars), "haproxy worker reset task")
		})
	}
}
