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

package capkk_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	kkcorev1alpha1 "github.com/kubesphere/kubekey/api/core/v1alpha1"
	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
	"github.com/kubesphere/kubekey/v4/pkg/project"
)

func TestKubeVIPBootstrapKubeconfigSwitch(t *testing.T) {
	dir := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "../../../hack/assemble-capkk-project.sh", dir).CombinedOutput()
	require.NoError(t, err, "%s", out)
	p, err := project.New(t.Context(), kkcorev1.Playbook{Spec: kkcorev1.PlaybookSpec{
		Project: kkcorev1.PlaybookProject{Addr: dir}, Playbook: "playbooks/add_node.yaml",
	}}, false)
	require.NoError(t, err)
	book, err := p.MarshalPlaybook()
	require.NoError(t, err)

	var detect kkprojectv1.Block
	var controlPlane string
	precheck, detection, apply := -1, -1, -1
	var vipRoles []kkprojectv1.Role
	var vipPlays []int
	for i, play := range book.Play {
		for _, task := range play.PreTasks {
			if facts, ok := task.UnknownField["set_fact"].(map[string]any); ok {
				if expr, ok := facts["capkk_control_plane"].(string); ok {
					controlPlane = expr
				}
			}
			if args, ok := task.UnknownField["cabpk"].(map[string]any); ok && args["phase"] == "precheck" {
				precheck = i
			}
			if task.Name == "Detect kubeadm init for kube-vip bootstrap" {
				detect, detection = task, i
				require.Equal(t, i, precheck, "detect the mode after validating the CABPK input")
			}
		}
		for _, role := range play.Roles {
			if role.Role == "kubernetes/pre-kubernetes/kube-vip" {
				vipRoles = append(vipRoles, role)
				vipPlays = append(vipPlays, i)
			}
		}
		for _, task := range play.Tasks {
			if args, ok := task.UnknownField["cabpk"].(map[string]any); ok && args["phase"] == "apply" {
				apply = i
			}
		}
	}
	require.NotEmpty(t, controlPlane)
	require.NotEmpty(t, detect.Register)
	require.Equal(t, "localhost", detect.DelegateTo)
	require.Len(t, vipRoles, 2)
	require.Less(t, detection, vipPlays[0])
	require.Equal(t, apply, vipPlays[0], "render the first manifest before the apply task")
	require.Greater(t, vipPlays[1], apply, "restore the manifest after the apply task")

	const (
		admin      = "/etc/kubernetes/admin.conf"
		superAdmin = "/etc/kubernetes/super-admin.conf"
		init       = "kubeadm init --config /run/kubeadm/kubeadm.yaml"
		join       = "kubeadm join --config /run/kubeadm/kubeadm-join-config.yaml"
	)
	for _, tc := range []struct {
		name, endpoint, version string
		roles                   []string
		commands                string
		install, useSuperAdmin  bool
	}{
		{"control-plane init on Kubernetes 1.34", "kube_vip", "v1.34.3", []string{"control-plane", "master", "worker"}, "  - '" + init + " --v=5 && touch /run/cluster-api/bootstrap-success.complete'\n", true, true},
		{"master init on Kubernetes 1.29", "kube-vip", "v1.29.0", []string{"master"}, "- " + init + "\n", true, true},
		{"control-plane join on Kubernetes 1.34", "kube_vip", "v1.34.3", []string{"control-plane", "master"}, "  - " + join + " && touch /run/cluster-api/bootstrap-success.complete\n", true, false},
		{"worker join on Kubernetes 1.34", "kube_vip", "v1.34.3", []string{"worker"}, "  - " + join + "\n", false, false},
		{"control-plane init on Kubernetes 1.28", "kube_vip", "v1.28.15", []string{"control-plane", "master"}, "  - " + init + "\n", true, false},
		{"control-plane init with a DNS endpoint", "dns", "v1.34.3", []string{"control-plane", "master"}, "  - " + init + "\n", false, false},
		{"init text in a pre-command on a joining control plane", "kube_vip", "v1.34.3", []string{"control-plane"}, "  - echo " + init + "\n  - " + join + "\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloud := filepath.Join(t.TempDir(), "cloud's mount")
			require.NoError(t, os.MkdirAll(filepath.Join(cloud, "cloud-config"), 0o700))
			payload := "#cloud-config\nwrite_files:\n- path: /test\n  content: |\n    - " + init + "\nruncmd:\n" + tc.commands
			require.NoError(t, os.WriteFile(filepath.Join(cloud, "cloud-config", "value"), []byte(payload), 0o600))
			for _, mode := range []string{"ARP", "BGP"} {
				t.Run(mode, func(t *testing.T) {
					vars := map[string]any{
						"cloud_config_dir":   cloud,
						"kube_vip_interface": "eth0",
						"kubernetes": map[string]any{
							"roles":        tc.roles,
							"kube_version": tc.version,
							"control_plane_endpoint": map[string]any{"type": tc.endpoint, "kube_vip": map[string]any{
								"mode": mode, "address": "192.0.2.100",
								"image": map[string]any{"registry": "docker.io", "repository": "plndr/kube-vip", "tag": "v0.7.2"},
							}},
						},
					}
					isControlPlane, err := tmpl.ParseBool(vars, controlPlane)
					require.NoError(t, err)
					vars["capkk_control_plane"] = isControlPlane
					active, err := tmpl.ParseBool(vars, detect.When.Data...)
					require.NoError(t, err)
					if active {
						script, err := tmpl.ParseFunc(vars, detect.UnknownField["command"].(string), tmpl.StringFunc)
						require.NoError(t, err)
						out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", script).CombinedOutput()
						require.NoError(t, err, "%s", out)
						vars[detect.Register] = map[string]any{"stdout": strings.TrimRight(string(out), "\n")}
					}

					install, err := tmpl.ParseBool(vars, vipRoles[0].When.Data...)
					require.NoError(t, err)
					require.Equal(t, tc.install, install)
					if install {
						want := admin
						if tc.useSuperAdmin {
							want = superAdmin
						}
						require.Equal(t, want, renderKubeVIPKubeconfig(t, p, vipRoles[0], vars))
					}

					restore, err := tmpl.ParseBool(vars, vipRoles[1].When.Data...)
					require.NoError(t, err)
					require.Equal(t, tc.useSuperAdmin, restore)
					if restore {
						require.Equal(t, admin, renderKubeVIPKubeconfig(t, p, vipRoles[1], vars))
					}
				})
			}
		})
	}
}

func renderKubeVIPKubeconfig(t *testing.T, p project.Project, role kkprojectv1.Role, vars map[string]any) string {
	t.Helper()
	mergeVars := func(roleVars kkprojectv1.Vars) {
		for _, node := range roleVars.Nodes {
			var values map[string]any
			require.NoError(t, node.Decode(&values))
			for key, value := range values {
				if expr, ok := value.(string); ok {
					rendered, err := tmpl.ParseFunc(vars, expr, tmpl.StringFunc)
					require.NoError(t, err)
					value = rendered
				}
				vars[key] = value
			}
		}
	}
	mergeVars(role.Vars)
	for _, include := range role.Block {
		mergeVars(include.Vars)
		for _, task := range include.Block {
			args, ok := task.UnknownField["template"].(map[string]any)
			if !ok {
				continue
			}
			require.Equal(t, "/etc/kubernetes/manifests/kube-vip.yaml", args["dest"])
			src, err := tmpl.ParseFunc(vars, args["src"].(string), tmpl.StringFunc)
			require.NoError(t, err)
			anns := task.UnknownField["annotations"].(map[string]string)
			raw, err := p.ReadFile(filepath.Join(anns[kkcorev1alpha1.TaskAnnotationRelativePath], "templates", src))
			require.NoError(t, err)
			rendered, err := tmpl.Parse(vars, string(raw))
			require.NoError(t, err)
			var pod corev1.Pod
			require.NoError(t, yaml.Unmarshal(rendered, &pod))
			require.Len(t, pod.Spec.Volumes, 1)
			require.NotNil(t, pod.Spec.Volumes[0].HostPath)
			return pod.Spec.Volumes[0].HostPath.Path
		}
	}
	t.Fatal("missing kube-vip manifest template task")
	return ""
}
