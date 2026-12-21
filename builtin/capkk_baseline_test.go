//go:build builtin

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

package builtin_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	kkcorev1alpha1 "github.com/kubesphere/kubekey/api/core/v1alpha1"
	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kubesphere/kubekey/v4/builtin"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/modules"
	"github.com/kubesphere/kubekey/v4/pkg/project"
	"github.com/kubesphere/kubekey/v4/pkg/variable"
	"github.com/kubesphere/kubekey/v4/pkg/variable/source"
)

func TestCAPKKDualEntryBaseline(t *testing.T) {
	volume := assembleCAPKK(t)
	t.Run("embedded core assets match the assembled project", func(t *testing.T) {
		require.NoError(t, fs.WalkDir(builtin.BuiltinPlaybook, "roles", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			want, err := builtin.BuiltinPlaybook.ReadFile(path)
			require.NoError(t, err)
			got, err := os.ReadFile(filepath.Join(volume, path))
			require.NoError(t, err)
			require.Equal(t, want, got, path)
			return nil
		}))
	})

	ctx := t.Context()
	client, fixture, err := _const.NewTestPlaybook([]string{"control-plane", "worker"})
	require.NoError(t, err)
	inv := &kkcorev1.Inventory{}
	ref := fixture.Spec.InventoryRef
	require.NoError(t, client.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, inv))
	inv.Spec.Groups = map[string]kkcorev1.InventoryGroup{
		"k8s_cluster":        {Hosts: []string{"control-plane", "worker"}},
		"kube_control_plane": {Hosts: []string{"control-plane"}},
	}
	require.NoError(t, client.Update(ctx, inv))
	require.NoError(t, json.Unmarshal([]byte(`{"spec": {
		"node_name": "worker", "hostname": "worker", "kube_version": "v1.37.0",
		"connector": {"type": "local"},
		"internal_ipv4": "192.0.2.10", "internal_ipv6": "2001:db8::10",
		"kubernetes": {"cluster_name": "baseline", "kube_version": "v1.37.0", "kubelet": {"extra_args": {}}},
		"cni": {"pod_cidr": "10.244.0.0/16,fd00:10:244::/56"}
	}}`), &fixture.Spec.Config))

	// Capture the client command and simulate the template module's move within a temp directory.
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sudo"), []byte(`#!/bin/sh
case "$4" in
    'kubectl version --client'*) printf '%s' "$4" ;;
    'mkdir -p '*)
        set -- .kk.*
        [ "$#" -eq 1 ] && [ -f "$1" ] && [ -n "$KK_BASELINE_OUTPUT" ] || exit 1
        /bin/mv "$1" "$KK_BASELINE_OUTPUT"
        ;;
    *) exit 1 ;;
esac
`), 0o700))
	t.Setenv("PATH", bin)

	for _, tc := range []struct {
		name, commandRole, templateRole, commandTask, templateTask, command, nodeIP string
		entry                                                                       kkcorev1.Playbook
		installationHosts                                                           []string
		providerID                                                                  string
	}{
		{
			name: "CLI", commandRole: "kubernetes/pre-kubernetes", templateRole: "kubernetes/pre-kubernetes",
			entry: kkcorev1.Playbook{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{kkcorev1.BuiltinsProjectAnnotation: ""}},
				Spec:       kkcorev1.PlaybookSpec{Playbook: "playbooks/add_nodes.yaml"},
			},
			commandTask: "Binary | Check if kubectl is installed", templateTask: "Binary | Deploy kubelet environment configuration",
			command: "kubectl version --client -o yaml", nodeIP: "192.0.2.10,2001:db8::10",
			installationHosts: []string{"control-plane", "worker"},
		},
		{
			name: "CAPKK", commandRole: "kubernetes/pre-kubernetes/binaries", templateRole: "kubernetes/pre-kubernetes/kubelet",
			entry:       localCAPKK(volume, "add_node"),
			commandTask: "Binary | Check if kubectl is installed", templateTask: "Binary | Deploy kubelet environment configuration",
			command: "kubectl version --client -o yaml", nodeIP: "192.0.2.10,2001:db8::10", providerID: "--provider-id=kk://baseline/worker",
			installationHosts: []string{"worker"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			t.Chdir(work)
			entry := tc.entry
			entry.Spec.InventoryRef, entry.Spec.Config = ref, fixture.Spec.Config
			if tc.providerID != "" {
				var cfg map[string]any
				require.NoError(t, json.Unmarshal(entry.Spec.Config.Spec.Raw, &cfg))
				k8sCfg := cfg["kubernetes"].(map[string]any)
				k8sCfg["kubelet"].(map[string]any)["provider_id"] = strings.TrimPrefix(tc.providerID, "--provider-id=")
				raw, err := json.Marshal(cfg)
				require.NoError(t, err)
				entry.Spec.Config.Spec.Raw = raw
			}
			vars, err := variable.New(ctx, client, entry, source.MemorySource)
			require.NoError(t, err)
			proj, err := project.New(ctx, entry, false)
			require.NoError(t, err)
			pb, err := proj.MarshalPlaybook()
			require.NoError(t, err)

			var commandTasks, templateTasks map[string]kkprojectv1.Block
			var roles []string
			for _, play := range pb.Play {
				hosts, err := vars.Get(variable.GetHostnames(play.PlayHost.Hosts))
				require.NoError(t, err)
				t.Logf("play %q hosts %v select %v", play.Name, play.PlayHost.Hosts, hosts)
				logBaselineTasks(t, "pre_tasks", play.PreTasks)
				logBaselineTasks(t, "tasks", play.Tasks)
				for _, role := range play.Roles {
					roles = append(roles, role.Role)
					resolved := logBaselineRole(t, role)
					if role.Role == tc.commandRole {
						require.ElementsMatch(t, tc.installationHosts, hosts)
						commandTasks = resolved
					}
					if role.Role == tc.templateRole {
						require.ElementsMatch(t, tc.installationHosts, hosts)
						templateTasks = resolved
						for _, b := range role.Block {
							if len(b.Vars.Nodes) > 0 {
								require.NoError(t, vars.Merge(variable.MergeRuntimeVariable(b.Vars.Nodes, "worker")))
							}
						}
					}
					if role.Role == "defaults/cli" {
						assertBaselineVersionDefaults(t, entry, vars, role, resolved)
						task := resolved["Defaults | Load default templates download"]
						args := task.UnknownField["template"].(map[string]any)
						annotations := task.UnknownField["annotations"].(map[string]string)
						path := filepath.Join(annotations[kkcorev1alpha1.TaskAnnotationRelativePath], "templates", args["src"].(string))
						_, err := proj.Stat(path)
						require.NoError(t, err)
					}
				}
				logBaselineTasks(t, "post_tasks", play.PostTasks)
			}
			if tc.name == "CAPKK" {
				require.Equal(t, []string{
					"defaults/vars-only",
					"precheck/os", "precheck/network", "precheck/cri", "precheck/kubernetes",
					"kubernetes/pre-kubernetes/kube-vip/precheck",
					"download/node/plan", "download/node/verify",
					"download/node", "native/init", "native/network", "native/repository", "native/ntp",
					"cri", "download/node/import",
					"kubernetes/pre-kubernetes/binaries", "kubernetes/pre-kubernetes/kubelet", "kubernetes/pre-kubernetes/kube-vip",
					"kubernetes/pre-kubernetes/kube-vip",
				}, roles)
			} else {
				require.Contains(t, roles, "etcd/install")
				require.Contains(t, roles, "kubernetes/join-kubernetes")
			}

			command, ok := commandTasks[tc.commandTask]
			require.True(t, ok, "missing command task %q", tc.commandTask)
			opts := baselineModuleOptions(t, entry, vars, command, command.UnknownField["command"])
			require.Equal(t, "roles/"+tc.commandRole, opts.Task.Annotations[kkcorev1alpha1.TaskAnnotationRelativePath])
			stdout, stderr, err := modules.FindModule("command")(ctx, opts)
			require.NoError(t, err, "%s", stderr)
			require.Equal(t, tc.command, strings.TrimSpace(stdout))
			t.Logf("host %s command %q", opts.Host, stdout)

			task, ok := templateTasks[tc.templateTask]
			require.True(t, ok, "missing template task %q", tc.templateTask)
			args, ok := task.UnknownField["template"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, "/etc/systemd/system/kubelet.service.d/10-kubeadm.conf", args["dest"])
			output := filepath.Join(work, "10-kubeadm.conf")
			t.Setenv("KK_BASELINE_OUTPUT", output)
			opts = baselineModuleOptions(t, entry, vars, task, map[string]any{"src": args["src"], "dest": output})
			require.Equal(t, "roles/"+tc.templateRole, opts.Task.Annotations[kkcorev1alpha1.TaskAnnotationRelativePath])
			stdout, stderr, err = modules.FindModule("template")(ctx, opts)
			require.NoError(t, err, "%s", stderr)
			require.Equal(t, modules.StdoutSuccess, stdout)
			data, err := os.ReadFile(output)
			require.NoError(t, err)
			require.Contains(t, string(data), "--node-ip="+tc.nodeIP+" --hostname-override=worker")
			if tc.providerID == "" {
				require.NotContains(t, string(data), "--provider-id=")
			} else {
				require.Equal(t, 1, strings.Count(string(data), tc.providerID))
			}
			t.Logf("host %s rendered %s from %s/%s:\n%s", opts.Host, args["dest"], tc.templateRole, args["src"], data)
		})
	}

	t.Run("CAPKK can load core variables independently", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(volume, "playbooks", "load_core_defaults.yaml"),
			[]byte("- hosts: worker\n  roles:\n    - defaults/vars-only\n"), 0o600))
		entry := localCAPKK(volume, "load_core_defaults")
		entry.Spec.InventoryRef, entry.Spec.Config = ref, fixture.Spec.Config
		proj, err := project.New(t.Context(), entry, false)
		require.NoError(t, err)
		pb, err := proj.MarshalPlaybook()
		require.NoError(t, err)
		require.Len(t, pb.Play, 1)
		require.Len(t, pb.Play[0].Roles, 1)
		role := pb.Play[0].Roles[0]
		require.Len(t, role.Block, 1)
		vars, err := variable.New(t.Context(), client, entry, source.MemorySource)
		require.NoError(t, err)
		assertBaselineVersionDefaults(t, entry, vars, role, logBaselineRole(t, role))
	})
}

func assertBaselineVersionDefaults(t *testing.T, entry kkcorev1.Playbook, vars variable.Variable, role kkprojectv1.Role, tasks map[string]kkprojectv1.Block) {
	t.Helper()
	require.Len(t, role.RoleDependency, 1)
	shared := role.RoleDependency[0]
	require.Equal(t, "defaults", shared.Role)
	require.NotEmpty(t, shared.Vars.Nodes)
	require.Empty(t, shared.Block)
	require.NoError(t, vars.Merge(variable.MergeRuntimeVariable(shared.Vars.Nodes, "worker")))

	task, ok := tasks["Defaults | Load version-specific settings for Kubernetes"]
	require.True(t, ok)
	opts := baselineModuleOptions(t, entry, vars, task, task.UnknownField["include_vars"])
	stdout, stderr, err := modules.FindModule("include_vars")(t.Context(), opts)
	require.NoError(t, err, "%s", stderr)
	require.Equal(t, modules.StdoutSuccess, stdout)
	data, err := opts.GetAllVariables()
	require.NoError(t, err)
	crictl, err := variable.StringVar(nil, data, "cri", "crictl_version")
	require.NoError(t, err)
	require.Equal(t, "v1.37.0", crictl)
}

func logBaselineRole(t *testing.T, role kkprojectv1.Role) map[string]kkprojectv1.Block {
	t.Helper()
	for _, dep := range role.RoleDependency {
		logBaselineRole(t, dep)
	}
	return logBaselineTasks(t, role.Role, role.Block)
}

func logBaselineTasks(t *testing.T, label string, blocks []kkprojectv1.Block) map[string]kkprojectv1.Block {
	t.Helper()
	var names []string
	tasks := make(map[string]kkprojectv1.Block)
	var visit func([]kkprojectv1.Block)
	visit = func(blocks []kkprojectv1.Block) {
		for _, block := range blocks {
			if len(block.UnknownField) > 0 {
				names = append(names, block.Name)
				tasks[block.Name] = block
			}
			visit(block.Block)
			visit(block.Rescue)
			visit(block.Always)
		}
	}
	visit(blocks)
	if len(names) > 0 {
		t.Logf("%s: %q", label, names)
	}
	return tasks
}

func baselineModuleOptions(t *testing.T, entry kkcorev1.Playbook, vars variable.Variable, task kkprojectv1.Block, args any) modules.ExecOptions {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	annotations, ok := task.UnknownField["annotations"].(map[string]string)
	require.True(t, ok)
	return modules.ExecOptions{
		Host: "worker", Playbook: entry, Variable: vars, Args: runtime.RawExtension{Raw: raw},
		Task: kkcorev1alpha1.Task{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}},
	}
}
