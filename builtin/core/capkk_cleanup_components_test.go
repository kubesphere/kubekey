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

package core_test

import (
	"encoding/json"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	kkcorev1alpha1 "github.com/kubesphere/kubekey/api/core/v1alpha1"
	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
	"github.com/kubesphere/kubekey/v4/pkg/executor"
	"github.com/kubesphere/kubekey/v4/pkg/project"
)

func loadCleanupComponentProject(t *testing.T, entry kkcorev1.Playbook) (project.Project, *kkprojectv1.Playbook) {
	t.Helper()
	p, err := project.New(t.Context(), entry, false)
	require.NoError(t, err)
	pb, err := p.MarshalPlaybook()
	require.NoError(t, err)
	require.NotEmpty(t, pb.Play)
	return p, pb
}

func TestCAPKKManagedCleanup(t *testing.T) {
	volume := assembleCAPKK(t)
	for _, dir := range []string{"uninstall", "install/cni", "install/storageclass"} {
		for _, root := range []string{"../capkk", volume} {
			require.NoDirExists(t, filepath.Join(root, "roles/capkk", dir))
		}
	}
	require.NoError(t, os.RemoveAll(filepath.Join(volume, "roles/defaults/vars")))
	entry := localCAPKK(volume, "delete_node")
	_, pb := loadCleanupComponentProject(t, entry)
	require.Len(t, pb.Play, 1)
	play := pb.Play[0]
	require.Equal(t, []string{"{{ .node_name }}"}, play.PlayHost.Hosts)
	require.False(t, play.GatherFacts)
	var roles []string
	tasks := logBaselineTasks(t, "CAPKK cleanup pre-tasks", play.PreTasks)
	maps.Copy(tasks, logBaselineTasks(t, "CAPKK cleanup tasks", play.Tasks))
	maps.Copy(tasks, logBaselineTasks(t, "CAPKK cleanup post-tasks", play.PostTasks))
	var visitRole func(kkprojectv1.Role)
	visitRole = func(role kkprojectv1.Role) {
		roles = append(roles, role.Role)
		for name, task := range logBaselineTasks(t, role.Role, role.Block) {
			tasks[name] = task
		}
		for _, dependency := range role.RoleDependency {
			visitRole(dependency)
		}
	}
	for _, role := range play.Roles {
		visitRole(role)
	}
	require.Contains(t, roles, "defaults/vars-only")
	require.Contains(t, roles, "uninstall/kubernetes/local")
	require.Contains(t, roles, "uninstall/cri")
	require.NotContains(t, roles, "uninstall/kubernetes")
	for _, task := range tasks {
		cmd, ok := task.UnknownField["command"].(string)
		if !ok {
			continue
		}
		require.NotRegexp(t, `kubectl\s+(cordon|drain|delete\s+node)|calicoctl\s+delete\s+node|iptables\s+-[FX]|ipvsadm\s+-C|pgrep\s+-f[^\n]*kubelet`, cmd, task.Name)
	}

	t.Run("network cleanup only removes managed resources", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("KK_NETWORK_LOG", filepath.Join(dir, "removed"))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "ip"), []byte(`#!/bin/sh
case "$1 $2 $3" in
  '-o link show')
    printf '1: external-caliabc: unmanaged\n'
    for link in kube-ipvs0 nodelocaldns cni0 tunl0 vxlan.calico caliabc; do
      if ! grep -Fxq "$link" "$KK_NETWORK_LOG"; then
        printf '2: %s@if3: managed\n' "$link"
      fi
    done
    ;;
  'netns show ')
    printf 'external-cni-test\n'
    if ! grep -Fxq cni-test "$KK_NETWORK_LOG"; then
      printf 'cni-test (id: 3)\n'
    fi
    ;;
  'link del dev') printf '%s\n' "$4" >> "$KK_NETWORK_LOG" ;;
  'netns del cni-test') printf '%s\n' "$3" >> "$KK_NETWORK_LOG" ;;
  *) exit 1 ;;
esac
`), 0o700))
		log := os.Getenv("KK_NETWORK_LOG")
		require.NoError(t, os.WriteFile(log, nil, 0o600))
		task := tasks["Network | Remove and verify managed links and namespaces"]
		raw, ok := task.UnknownField["command"].(string)
		require.True(t, ok)
		cmd, err := tmpl.Parse(map[string]any{"cni": map[string]any{"type": "calico"}}, raw)
		require.NoError(t, err)
		out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", string(cmd)).CombinedOutput()
		require.NoError(t, err, "%s", out)
		deleted, err := os.ReadFile(log)
		require.NoError(t, err)
		require.Equal(t, "kube-ipvs0\nnodelocaldns\ncni0\ntunl0\nvxlan.calico\ncaliabc\ncni-test\n", string(deleted))
	})

	bin := t.TempDir()
	// Cleanup tasks contain real absolute host paths. Record the commands and simulate their results.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sudo"), []byte(`#!/bin/sh
printf '%s\n' "$4" >> "$KK_CLEANUP_LOG"
case "$4" in
  *'systemctl show -p LoadState'*)
    if [ "$KK_CLEANUP_FAIL" = yes ]; then
      printf 'kubelet.service remains\n' >&2
      exit 1
    fi
    ;;
esac
exit 0
`), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name       string
		cri, fails bool
	}{
		{name: "preserve CRI"},
		{name: "uninstall CRI", cri: true},
		{name: "residue prevents a success result", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			log := filepath.Join(work, "commands")
			t.Setenv("KK_CLEANUP_LOG", log)
			if tc.fails {
				t.Setenv("KK_CLEANUP_FAIL", "yes")
			}
			cfg := map[string]any{
				"node_name": "worker", "binding_id": "binding-1", "operation_id": "cleanup-1",
				"work_dir": work, "connector": map[string]any{"type": "local"},
				"kubernetes": map[string]any{"kube_version": "v1.99.123"},
				"delete":     map[string]any{"cri": tc.cri},
			}
			client, playbook := newCleanupComponentAttempt(t, entry, "worker", cfg)
			err := executor.NewPlaybookExecutor(t.Context(), client, playbook, io.Discard).Exec(t.Context())
			if tc.fails {
				require.Error(t, err)
				require.Equal(t, kkcorev1.PlaybookPhaseFailed, playbook.Status.Phase)
				require.Empty(t, playbook.Status.Result.Raw)
			} else {
				require.NoError(t, err)
				require.Equal(t, kkcorev1.PlaybookPhaseSucceeded, playbook.Status.Phase)
				require.JSONEq(t, `{"bindingID":"binding-1","operationID":"cleanup-1","targetHost":"worker","cleaned":true}`,
					string(playbook.Status.Result.Raw))
			}
			cmds, err := os.ReadFile(log)
			require.NoError(t, err)
			for _, want := range []string{"kubeadm reset -f --skip-phases remove-etcd-member", "systemctl disable kubelet.service", "pgrep -x", "ip netns del", "rm -rf /run/kubeadm/", "systemctl show -p LoadState"} {
				require.Contains(t, string(cmds), want)
			}
			require.Equal(t, tc.cri, strings.Contains(string(cmds), "systemctl stop containerd.service"))
		})
	}
}

func newCleanupComponentAttempt(t *testing.T, entry kkcorev1.Playbook, target string, cfg map[string]any) (ctrlclient.Client, *kkcorev1.Playbook) {
	t.Helper()
	var hosts []string
	if target != "localhost" {
		hosts = []string{target, "other"}
	}
	client, pb, err := _const.NewTestPlaybook(hosts)
	require.NoError(t, err)
	if target == "localhost" {
		pb.Spec.InventoryRef = nil
	}
	pb.UID = "executor-attempt"
	pb.Spec.Project, pb.Spec.Playbook = entry.Spec.Project, entry.Spec.Playbook
	pb.Spec.Config.Spec.Raw, err = json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, client.Create(t.Context(), pb))
	return client, pb
}

func TestCAPKKClusterComponents(t *testing.T) {
	volume := assembleCAPKK(t)
	entry := localCAPKK(volume, "cluster_components")
	_, pb := loadCleanupComponentProject(t, entry)
	for _, play := range pb.Play {
		require.Equal(t, []string{"localhost"}, play.PlayHost.Hosts)
		require.False(t, play.GatherFacts)
	}

	cliEntry := kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{kkcorev1.BuiltinsProjectAnnotation: ""}},
		Spec:       kkcorev1.PlaybookSpec{Playbook: "playbooks/create_cluster.yaml"},
	}
	cli, cliPB := loadCleanupComponentProject(t, cliEntry)
	cliRoles := make(map[string]kkprojectv1.Role)
	for _, play := range cliPB.Play {
		for _, role := range play.Roles {
			if role.Role == "cni" || role.Role == "storageclass" {
				for _, dep := range role.RoleDependency {
					cliRoles[dep.Role] = dep
				}
			}
		}
	}

	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700))
	for _, tool := range []string{"helm", "kubectl"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, tool), []byte(`#!/bin/sh
[ "$1" = "--kubeconfig" ] && [ "$2" = "$KK_WORKLOAD_CONFIG" ] || exit 1
if [ "$3 $4 $5" = 'apply -f -' ]; then
  IFS= read -r manifest && [ "$manifest" = 'kind: Namespace' ] || exit 1
fi
printf '%s %s\n' "${0##*/}" "$3" >> "$KK_COMPONENT_LOG"
case "$3" in
  create)
    [ "$4 $5 $6 $7 $8" = 'ns kube-flannel --dry-run=client -o yaml' ] || exit 1
    printf 'kind: Namespace\n'
    ;;
  config) [ ! -e "$KK_COMPONENT_STAGE" ] || exit 1 ;;
  apply|label|upgrade) ;;
  *) exit 1 ;;
esac
`), 0o700))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("KUBECONFIG", "/management-kubeconfig")

	for _, tc := range []struct {
		name, role, component, archive, version, values string
		commands                                        []string
	}{
		{"calico", "cni/calico", "cni", "tigera-operator-v3.32.2.tgz", "v3.32.2", "calico", []string{"kubectl apply"}},
		{"cilium", "cni/cilium", "cni", "cilium-1.20.1.tgz", "1.20.1", "cilium", nil},
		{"flannel", "cni/flannel", "cni", "flannel-v0.28.9.tgz", "v0.28.9", "flannel", []string{"kubectl create", "kubectl apply", "kubectl label"}},
		{"local", "storageclass/local", "storage_class", "localpv-provisioner-4.4.0.tgz", "4.4.0", "localpv", nil},
		{"nfs", "storageclass/nfs", "storage_class", "nfs-subdir-external-provisioner-4.0.18.tgz", "4.0.18", "nfs", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			kubeconfig := filepath.Join(dir, "workload's kubeconfig")
			stage := filepath.Join(dir, "staging")
			log := filepath.Join(dir, "commands")
			t.Setenv("KK_WORKLOAD_CONFIG", kubeconfig)
			t.Setenv("KK_COMPONENT_LOG", log)
			t.Setenv("KK_COMPONENT_STAGE", stage)

			binaries := filepath.Join(dir, "artifacts")
			charts := filepath.Join(binaries, tc.role)
			require.NoError(t, os.MkdirAll(charts, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(charts, tc.archive), []byte("test chart"), 0o600))
			if tc.name == "calico" {
				const crd = "crd.projectcalico.org.v1"
				require.NoError(t, os.MkdirAll(filepath.Join(dir, crd, "templates"), 0o700))
				out, err := exec.CommandContext(t.Context(), "tar", "-czf", filepath.Join(charts, crd+"-"+tc.version+".tgz"), "-C", dir, crd).CombinedOutput()
				require.NoError(t, err, "%s", out)
			}

			cniType := "calico"
			if tc.component == "cni" {
				cniType = tc.name
			}
			cfg := map[string]any{
				"work_dir": dir, "binary_dir": binaries, "operation_id": "component-1", "component_digest": "sha256:component",
				"component_name": tc.component, "component_provider": tc.name, "component_kubeconfig": kubeconfig, "component_staging_dir": stage,
				"kubernetes": map[string]any{"kube_version": "v1.37.0"},
				"image_registry": map[string]any{
					"dockerio_registry": "registry.example/docker", "quayio_registry": "registry.example/quay",
					"ghcrio_registry": "registry.example/ghcr", "k8sio_registry": "registry.example/k8s",
				},
				"cni": map[string]any{
					"type": cniType, "cilium_version": "1.20.1", "flannel_version": "v0.28.9",
					"pod_cidr": "10.244.0.0/16,fd00:10:244::/56", "ipv4_mask_size": 24, "ipv6_mask_size": 64, "multi_cni": "none",
				},
				"storage_class": map[string]any{
					"local": map[string]any{"enabled": true, "default": false, "path": "/test/local"},
					"nfs":   map[string]any{"enabled": true, "default": true, "server": "nfs.example", "path": "/share"},
				},
			}

			client, playbook := newCleanupComponentAttempt(t, entry, "localhost", cfg)
			err := executor.NewPlaybookExecutor(t.Context(), client, playbook, io.Discard).Exec(t.Context())
			require.Error(t, err)
			require.Contains(t, playbook.Status.FailureMessage, "existing workload kubeconfig")
			require.NoDirExists(t, stage)
			require.NoFileExists(t, log)

			require.NoError(t, os.WriteFile(kubeconfig, []byte("test workload credentials"), 0o600))
			client, playbook = newCleanupComponentAttempt(t, entry, "localhost", cfg)
			err = executor.NewPlaybookExecutor(t.Context(), client, playbook, io.Discard).Exec(t.Context())
			require.NoError(t, err, playbook.Status.FailureMessage)
			require.Equal(t, kkcorev1.PlaybookPhaseSucceeded, playbook.Status.Phase)
			var result map[string]any
			require.NoError(t, json.Unmarshal(playbook.Status.Result.Raw, &result))
			require.Equal(t, map[string]any{
				"operationID": "component-1", "component": tc.component, "version": tc.version,
				"digest": "sha256:component", "verified": true,
			}, result)
			commands, err := os.ReadFile(log)
			require.NoError(t, err)
			require.Equal(t, append(append([]string{"kubectl config"}, tc.commands...), "helm upgrade"), strings.Split(strings.TrimSpace(string(commands)), "\n"))

			// Locate the template through the actual CLI role and compare its rendered contents.
			role, ok := cliRoles[tc.role]
			require.True(t, ok, tc.role)
			cliVars := maps.Clone(cfg)
			delete(cliVars, "component_kubeconfig")
			delete(cliVars, "component_staging_dir")
			cliStagingDir := "/etc/kubernetes/" + strings.SplitN(tc.role, "/", 2)[0]
			var cliValues []byte
			for _, task := range role.Block {
				if args, ok := task.UnknownField["template"].(map[string]any); ok {
					anns := task.UnknownField["annotations"].(map[string]string)
					raw, err := cli.ReadFile(filepath.Join(anns[kkcorev1alpha1.TaskAnnotationRelativePath], "templates", args["src"].(string)))
					require.NoError(t, err)
					cliValues, err = tmpl.Parse(cliVars, string(raw))
					require.NoError(t, err)
				}
				if cmd, ok := task.UnknownField["command"].(string); ok {
					rendered, err := tmpl.Parse(cliVars, cmd)
					require.NoError(t, err)
					require.NotContains(t, string(rendered), "--kubeconfig")
					require.Contains(t, string(rendered), cliStagingDir)
				}
			}
			require.NotEmpty(t, cliValues)
			values, err := os.ReadFile(filepath.Join(stage, tc.values+"-default-values.yaml"))
			require.NoError(t, err)
			require.Equal(t, string(cliValues), string(values))
		})
	}
}
