//go:build builtin

package builtin_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/kubesphere/kubekey/v4/builtin"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
	"github.com/kubesphere/kubekey/v4/pkg/executor"
	"github.com/kubesphere/kubekey/v4/pkg/project"
)

const preKubernetes = "roles/kubernetes/pre-kubernetes"

func marshalBootstrapPlaybook(t *testing.T, dir, entry string) *kkprojectv1.Playbook {
	t.Helper()
	p, err := project.New(t.Context(), localCAPKK(dir, entry), false)
	require.NoError(t, err)
	pb, err := p.MarshalPlaybook()
	require.NoError(t, err)
	return pb
}

func TestCAPKKBootstrapUsesCoreRoles(t *testing.T) {
	dir := assembleCAPKK(t)
	for _, removed := range []string{"init", "precheck", "install/cri", "install/kubernetes", "install/cloud-config"} {
		require.NoDirExists(t, filepath.Join(dir, "roles/capkk", removed))
	}
	type task struct {
		role string
		kkprojectv1.Block
	}
	var tasks []task
	var visitBlocks func(string, []kkprojectv1.Block)
	visitBlocks = func(role string, blocks []kkprojectv1.Block) {
		for _, block := range blocks {
			if len(block.UnknownField) > 0 {
				tasks = append(tasks, task{role: role, Block: block})
			}
			visitBlocks(role, block.Block)
			visitBlocks(role, block.Rescue)
			visitBlocks(role, block.Always)
		}
	}
	var roles []string
	var visitRole func(kkprojectv1.Role)
	visitRole = func(role kkprojectv1.Role) {
		roles = append(roles, role.Role)
		require.DirExists(t, filepath.Join("roles", role.Role))
		for _, dep := range role.RoleDependency {
			visitRole(dep)
		}
		visitBlocks(role.Role, role.Block)
	}
	visitEntry := func(entry string) {
		for _, play := range marshalBootstrapPlaybook(t, dir, entry).Play {
			visitBlocks("", play.PreTasks)
			for _, role := range play.Roles {
				visitRole(role)
			}
			visitBlocks("", play.Tasks)
			visitBlocks("", play.PostTasks)
		}
	}

	visitEntry("host_check")
	require.NotEmpty(t, tasks)
	for _, task := range tasks {
		require.True(t, task.UnknownField["setup"] != nil || task.UnknownField["result"] != nil, task.Name)
	}

	tasks = nil
	visitEntry("add_node")
	for _, role := range []string{"defaults/vars-only", "precheck/os", "precheck/network", "precheck/cri", "precheck/kubernetes",
		"download/node", "download/node/verify", "native/init", "native/network", "native/ntp", "native/repository", "cri",
		"cri/crictl", "cri/docker", "cri/containerd", "cri/cridockerd",
		"kubernetes/pre-kubernetes/binaries", "kubernetes/pre-kubernetes/kubelet", "kubernetes/pre-kubernetes/kube-vip"} {
		require.Contains(t, roles, role)
	}

	identity, precheck, apply, firstMutation, lastInstall, postcheck, result := -1, -1, -1, -1, -1, -1, -1
	for i, task := range tasks {
		require.NotContains(t, task.Name, "Synchronize cluster CA")
		require.NotContains(t, task.Name, "external etcd certificates")
		if task.UnknownField["result"] != nil {
			result = i
		}
		if task.Name == "Check for an existing kubelet identity before bootstrap" {
			identity = i
		}
		if task.Name == "Verify the active kubelet, cluster identity and CABPK completion marker" {
			postcheck = i
		}
		if args, ok := task.UnknownField["cabpk"].(map[string]any); ok {
			switch args["phase"] {
			case "precheck":
				require.Equal(t, -1, precheck)
				precheck = i
				require.Len(t, args, 4)
				require.Equal(t, "{{ .cloud_config_dir }}/cloud-config/value", args["cloud_config_path"])
			case "apply":
				require.Equal(t, -1, apply)
				apply = i
				require.Len(t, args, 4)
				require.Equal(t, "{{ .cloud_config_dir }}/cloud-config/value", args["cloud_config_path"])
			default:
				t.Fatalf("unexpected CABPK phase %v", args["phase"])
			}
			require.Equal(t, "{{ .binding_id }}", args["binding_id"])
			require.Equal(t, "{{ .operation_id }}", args["operation_id"])
		}
		if strings.HasPrefix(task.role, "native/") || strings.HasPrefix(task.role, "cri/") ||
			task.role == "download/node" || task.role == "kubernetes/pre-kubernetes/binaries" {
			if firstMutation == -1 {
				firstMutation = i
			}
			lastInstall = i
		}
		if strings.HasPrefix(task.role, "precheck/") || task.role == "download/node/verify" {
			require.Equal(t, -1, firstMutation, task.Name)
		}
	}
	require.GreaterOrEqual(t, identity, 0)
	require.Less(t, identity, precheck)
	require.Less(t, precheck, firstMutation)
	require.LessOrEqual(t, firstMutation, lastInstall)
	require.Less(t, lastInstall, apply)
	require.Less(t, apply, postcheck)
	require.Less(t, postcheck, result)
	for _, task := range tasks[:firstMutation] {
		for _, module := range []string{"copy", "template", "http_get_file", "image"} {
			require.NotContains(t, task.UnknownField, module, task.Name)
		}
	}
}

func TestCAPKKSharedKubeletTemplate(t *testing.T) {
	raw, err := builtin.BuiltinPlaybook.ReadFile(preKubernetes + "/templates/kubelet/kubelet.env")
	require.NoError(t, err)
	for _, tc := range []struct {
		cidrs  string
		nodeIP string
	}{
		{"10.244.0.0/16", "192.0.2.10"},
		{"fd00:10:244::/56", "2001:db8::10"},
		{"10.244.0.0/16,fd00:10:244::/56", "192.0.2.10,2001:db8::10"},
	} {
		t.Run(tc.cidrs, func(t *testing.T) {
			kubelet := map[string]any{}
			vars := map[string]any{
				"hostname": "node1", "node_name": "node1",
				"internal_ipv4": "192.0.2.10", "internal_ipv6": "2001:db8::10",
				"cni":        map[string]any{"pod_cidr": tc.cidrs},
				"kubernetes": map[string]any{"kubelet": kubelet},
			}
			cli, err := tmpl.ParseFunc(vars, string(raw), tmpl.StringFunc)
			require.NoError(t, err)
			require.Contains(t, cli, "--node-ip="+tc.nodeIP+" --hostname-override=node1")
			require.NotContains(t, cli, "--provider-id")

			kubelet["provider_id"] = "kk://demo/node1"
			kubelet["extra_args"] = map[string]any{"provider-id": "kk://demo/node1", "max-pods": 120, "root-dir": "/path with spaces"}
			capkk, err := tmpl.ParseFunc(vars, string(raw), tmpl.StringFunc)
			require.NoError(t, err)
			require.Contains(t, capkk, "--node-ip="+tc.nodeIP+" --hostname-override=node1")
			require.Equal(t, 1, strings.Count(capkk, "--provider-id=kk://demo/node1"))
			require.Contains(t, capkk, "--max-pods=120")
			require.Contains(t, capkk, `\"--root-dir=/path with spaces\"`)
		})
	}
}

func TestCAPKKSharedKubeVIPTemplates(t *testing.T) {
	defaults, err := builtin.BuiltinPlaybook.ReadFile("roles/defaults/defaults/main/03-kubernetes.yaml")
	require.NoError(t, err)
	for _, mode := range []string{"ARP", "BGP"} {
		t.Run(mode, func(t *testing.T) {
			raw, err := builtin.BuiltinPlaybook.ReadFile(preKubernetes + "/templates/kubevip/kubevip." + mode)
			require.NoError(t, err)
			for _, tc := range []struct {
				useSuperAdmin any
				path          string
			}{
				{nil, "/etc/kubernetes/admin.conf"},
				{true, "/etc/kubernetes/super-admin.conf"},
				{false, "/etc/kubernetes/admin.conf"},
			} {
				var vars map[string]any
				require.NoError(t, yaml.Unmarshal(defaults, &vars))
				kubernetes := vars["kubernetes"].(map[string]any)
				endpoint := kubernetes["control_plane_endpoint"].(map[string]any)
				endpoint["port"] = 7443
				vip := endpoint["kube_vip"].(map[string]any)
				vip["address"] = "2001:db8::100"
				vip["image"] = map[string]any{"registry": "docker.io", "repository": "plndr/kube-vip", "tag": "v0.7.2"}
				env := vip["env"].(map[string]any)
				for _, key := range []string{"port", "lb_port", "vip_cidr"} {
					env[key], err = tmpl.ParseFunc(vars, env[key].(string), tmpl.StringFunc)
					require.NoError(t, err)
				}
				if tc.useSuperAdmin != nil {
					vars["kube_vip_use_super_admin"] = tc.useSuperAdmin
				}
				vars["kube_vip_interface"] = map[string]any{"stdout": "eth0\n"}
				rendered, err := tmpl.Parse(vars, string(raw))
				require.NoError(t, err)
				var pod corev1.Pod
				require.NoError(t, yaml.Unmarshal(rendered, &pod))
				imageEnv := map[string]string{}
				for _, item := range pod.Spec.Containers[0].Env {
					imageEnv[item.Name] = item.Value
				}
				require.Equal(t, "7443", imageEnv["port"])
				require.Equal(t, "7443", imageEnv["lb_port"])
				require.Equal(t, "128", imageEnv["vip_cidr"])
				require.Equal(t, "2001:db8::100", imageEnv["address"])
				require.Equal(t, tc.path, pod.Spec.Volumes[0].HostPath.Path)
				require.Contains(t, string(rendered), "path: "+tc.path+"\n")
				require.Equal(t, corev1.HostPathFileOrCreate, *pod.Spec.Volumes[0].HostPath.Type)
				require.True(t, pod.Spec.Containers[0].VolumeMounts[0].ReadOnly)
			}
		})
	}
}

func TestCAPKKBootstrapRejectsExistingKubeletBeforeMutation(t *testing.T) {
	dir := assembleCAPKK(t)
	ctx := t.Context()
	client, pb, err := _const.NewTestPlaybook([]string{"node1", "other"})
	require.NoError(t, err)
	pb.UID = "bootstrap-attempt"
	entry := localCAPKK(dir, "add_node")
	pb.Spec.Project, pb.Spec.Playbook = entry.Spec.Project, entry.Spec.Playbook
	pb.Spec.Config.Spec.Raw, err = json.Marshal(map[string]any{
		"work_dir": t.TempDir(), "connector": map[string]any{"type": "local"},
		"node_name": "node1", "provider_id": "kk://demo/node1", "binding_id": "node-binding", "operation_id": "bootstrap",
		"cni": map[string]any{"pod_cidr": "10.244.0.0/16", "service_cidr": "10.96.0.0/28"},
		"kubernetes": map[string]any{
			"cluster_name": "demo", "kube_version": "v1.31.0", "roles": []string{"worker"},
			"control_plane_endpoint": map[string]any{"type": "dns", "host": "api.example.test", "port": 7443},
		},
	})
	require.NoError(t, err)
	require.NoError(t, client.Create(ctx, pb))

	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sudo"), []byte(`#!/bin/sh
script=$(printf '%s' "$4" | sed -e "s|/run/cluster-api|$KK_TEST_REMOTE_ROOT/run/cluster-api|g" \
    -e "s|/etc/kubernetes|$KK_TEST_REMOTE_ROOT/etc/kubernetes|g" \
    -e "s|/var/lib/kubelet|$KK_TEST_REMOTE_ROOT/var/lib/kubelet|g" \
    -e "s|/etc/systemd|$KK_TEST_REMOTE_ROOT/etc/systemd|g")
exec "$2" -c "$script"
`), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "systemctl"), []byte(`#!/bin/sh
case "$*" in
   'show -p LoadState --value kubelet.service') echo "$KK_TEST_LOAD_STATE" ;;
   'show -p ActiveState --value kubelet.service') echo "$KK_TEST_ACTIVE_STATE" ;;
   *) exit 1 ;;
esac
`), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pgrep"), []byte("#!/bin/sh\nexit 1\n"), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("KK_TEST_REMOTE_ROOT", t.TempDir())
	t.Setenv("KK_TEST_LOAD_STATE", "loaded")
	t.Setenv("KK_TEST_ACTIVE_STATE", "active")

	err = executor.NewPlaybookExecutor(ctx, client, pb, io.Discard).Exec(ctx)
	require.ErrorContains(t, err, "IdentityConflict")
	require.Equal(t, kkcorev1.PlaybookPhaseFailed, pb.Status.Phase)
	var tasks kkcorev1alpha1.TaskList
	require.NoError(t, client.List(ctx, &tasks))
	for _, task := range tasks.Items {
		require.Contains(t, []string{"include_vars", "assert", "set_fact", "command"}, task.Spec.Module.Name)
	}
}

func TestCAPKKVIPInterfaceUsesIPv6Routes(t *testing.T) {
	dir := assembleCAPKK(t)
	var command string
	for _, play := range marshalBootstrapPlaybook(t, dir, "add_node").Play {
		for _, role := range play.Roles {
			if role.Role == "kubernetes/pre-kubernetes/kube-vip/precheck" {
				command = logBaselineRole(t, role)["Kubevip | Discover on-link network interface for the VIP"].UnknownField["command"].(string)
			}
		}
	}
	require.NotEmpty(t, command)
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ip"), []byte(`#!/bin/sh
case "$*" in
    '-o addr show')
        printf '%s\n' '1: lo inet6 ::1/128 scope host' \
            '2: docker0 inet6 2001:db8:1::10/64 scope global' \
            '3: eth0 inet6 fe80::2/64 scope link' \
            '4: eth1 inet6 2001:db8:1::20/64 scope global' \
            '5: veth123 inet6 2001:db8:1::30/64 scope global' \
            '6: eth2 inet 192.0.2.30/24 scope global'
        ;;
    '-6 -o route show table main match 2001:db8:1::100')
        printf '%s\n' '2001:db8:1::/64 dev docker0 proto kernel' \
            '2001:db8:1::/64 dev eth0 proto kernel' \
            '2001:db8:1::/64 dev veth123 proto kernel' \
            '2001:db8:1::/64 dev eth1 proto kernel' \
            'default via fe80::1 dev eth2'
        ;;
    *) exit 1 ;;
esac
`), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	vars := map[string]any{"kubernetes": map[string]any{
		"control_plane_endpoint": map[string]any{"kube_vip": map[string]any{"address": "2001:db8:1::100"}},
	}}
	script, err := tmpl.ParseFunc(vars, command, tmpl.StringFunc)
	require.NoError(t, err)
	output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", script).CombinedOutput()
	require.NoError(t, err, "%s", output)
	require.Equal(t, "eth1", strings.TrimSpace(string(output)))
}

func TestCAPKKKubeletLauncherDeduplicatesProviderID(t *testing.T) {
	raw, err := builtin.BuiltinPlaybook.ReadFile(preKubernetes + "/files/kubelet-with-provider-id.sh")
	require.NoError(t, err)
	launcher := strings.Replace(string(raw), "/usr/local/bin/kubelet", "/usr/bin/printf '%s\\n'", 1)
	prefix := []string{"-c", launcher, "kubelet-with-provider-id", "--provider-id=kk://demo/node1"}
	output, err := exec.CommandContext(t.Context(), "/bin/sh",
		append(prefix, "--provider-id", "kk://demo/node1", "--node-ip=192.0.2.10", "--provider-id=kk://demo/node1")...).CombinedOutput()
	require.NoError(t, err, "%s", output)
	require.Equal(t, "--node-ip=192.0.2.10\n--provider-id=kk://demo/node1\n", string(output))
	output, err = exec.CommandContext(t.Context(), "/bin/sh", append(prefix, "--provider-id=kk://other/node1")...).CombinedOutput()
	require.Error(t, err)
	require.Contains(t, string(output), "IdentityConflict")
}

func TestCAPKKSharedCRIVersionSelection(t *testing.T) {
	dir := assembleCAPKK(t)
	deps := map[string]kkprojectv1.Role{}
	for _, play := range marshalBootstrapPlaybook(t, dir, "add_node").Play {
		for _, role := range play.Roles {
			if role.Role == "cri" {
				for _, dep := range role.RoleDependency {
					deps[dep.Role] = dep
				}
			}
		}
	}
	for _, tc := range []struct {
		runtime, register, probe, binary, configure, target, installed string
	}{
		{"docker", "docker_install_version", "Docker | Check if Docker is installed on the system",
			"Docker | Install and configure Docker if not present or version mismatch", "Docker | Configure Docker daemon",
			"28.0.4", "28.0.4"},
		{"containerd", "containerd_install_version", "Containerd | Check if containerd is installed on the system",
			"Containerd | Install and configure containerd if not present or version mismatch", "Containerd | Configure containerd",
			"v2.1.0", "containerd github.com/containerd/containerd/v2 v2.1.0 revision"},
	} {
		t.Run(tc.runtime, func(t *testing.T) {
			role := deps["cri/"+tc.runtime]
			blocks := logBaselineRole(t, role)
			for _, block := range role.Block {
				for _, sub := range block.Block {
					blocks[sub.Name] = sub // Parent blocks can define install or configuration guards.
				}
				blocks[block.Name] = block
			}
			require.Contains(t, blocks, tc.binary)
			require.Contains(t, blocks, tc.configure)
			if tc.runtime == "docker" {
				command, err := tmpl.ParseFunc(map[string]any{}, blocks[tc.probe].UnknownField["command"].(string), tmpl.StringFunc)
				require.NoError(t, err)
				require.Contains(t, command, "docker version --format")
			}
			cri := map[string]any{
				"container_manager": tc.runtime, tc.runtime + "_version": tc.target,
				"docker":     map[string]any{"daemon_policy": ""},
				"containerd": map[string]any{"config_policy": ""},
			}
			vars := map[string]any{"cri": cri}
			for _, state := range []struct {
				name, version, errMsg, policy string
				install, configure            bool
			}{
				{"missing", "", "binary not found", "", true, true},
				{"matching", tc.installed, "", "", false, false},
				{"mismatch", "older", "", "", true, true},
				{"matching with explicit config override", tc.installed, "", "override", false, true},
			} {
				t.Run(state.name, func(t *testing.T) {
					vars[tc.register] = map[string]any{"stdout": state.version, "error": state.errMsg}
					cri["docker"].(map[string]any)["daemon_policy"] = state.policy
					cri["containerd"].(map[string]any)["config_policy"] = state.policy
					install, err := tmpl.ParseBool(vars, blocks[tc.binary].When.Data...)
					require.NoError(t, err)
					require.Equal(t, state.install, install)
					configure, err := tmpl.ParseBool(vars, blocks[tc.configure].When.Data...)
					require.NoError(t, err)
					require.Equal(t, state.configure, configure)
				})
			}
		})
	}
}

func TestCAPKKOfflineBundleVerification(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is required by the executor image and this test")
	}
	dir := assembleCAPKK(t)
	var command string
	for _, play := range marshalBootstrapPlaybook(t, dir, "add_node").Play {
		for _, role := range play.Roles {
			if role.Role == "download/node/verify" {
				command = logBaselineRole(t, role)["Node artifacts | Verify offline bundle checksums and image contents"].UnknownField["command"].(string)
			}
		}
	}
	require.NotEmpty(t, command)
	for _, tc := range []struct {
		name, imageRef, imageArch, want string
		machine                         byte
		tamper, omitManifest            bool
	}{
		{name: "valid", imageRef: "registry.k8s.io/pause:3.10", imageArch: "arm64", machine: 0xb7},
		{name: "wrong binary arch", imageRef: "registry.k8s.io/pause:3.10", imageArch: "arm64", machine: 0x3e, want: "wrong binary architecture"},
		{name: "wrong image arch", imageRef: "registry.k8s.io/pause:3.10", imageArch: "amd64", machine: 0xb7, want: "image archive platform does not match"},
		{name: "missing image", imageRef: "registry.k8s.io/pause:3.9", imageArch: "arm64", machine: 0xb7, want: "missing image"},
		{name: "corrupted binary", imageRef: "registry.k8s.io/pause:3.10", imageArch: "arm64", machine: 0xb7, tamper: true, want: "FAILED"},
		{name: "missing manifest", imageRef: "registry.k8s.io/pause:3.10", imageArch: "arm64", machine: 0xb7, omitManifest: true, want: "SHA256SUMS is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := t.TempDir()
			const bin = "kube/v1.31.0/arm64/kubeadm"
			const archive = "images/v1.31.0/arm64/worker.tar"
			header := make([]byte, 20)
			copy(header, "\x7fELF")
			header[18] = tc.machine

			var img bytes.Buffer
			tw := tar.NewWriter(&img)
			for path, data := range map[string]string{
				"manifest.json": fmt.Sprintf(`[{"Config":"config.json","RepoTags":[%q],"Layers":[]}]`, tc.imageRef),
				"config.json":   fmt.Sprintf(`{"architecture":%q,"os":"linux"}`, tc.imageArch),
			} {
				require.NoError(t, tw.WriteHeader(&tar.Header{Name: path, Mode: 0o600, Size: int64(len(data))}))
				_, err := io.WriteString(tw, data)
				require.NoError(t, err)
			}
			require.NoError(t, tw.Close())

			var checksums strings.Builder
			for path, data := range map[string][]byte{bin: header, archive: img.Bytes()} {
				full := filepath.Join(bundle, path)
				require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
				require.NoError(t, os.WriteFile(full, data, 0o600))
				fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(data), path)
			}
			if !tc.omitManifest {
				require.NoError(t, os.WriteFile(filepath.Join(bundle, "SHA256SUMS"), []byte(checksums.String()), 0o600))
			}
			if tc.tamper {
				require.NoError(t, os.WriteFile(filepath.Join(bundle, bin), []byte("corrupt"), 0o600))
			}
			vars := map[string]any{
				"binary_dir": bundle, "binary_type": "arm64",
				"node_downloads": []map[string]any{{"artifact": "kubeadm", "path": bin}},
				"kubernetes": map[string]any{
					"kube_version":           "v1.31.0",
					"image_repository":       "registry.k8s.io",
					"sandbox_image":          map[string]any{"registry": "registry.k8s.io", "repository": "pause", "tag": "3.10"},
					"control_plane_endpoint": map[string]any{"type": "dns"},
				},
			}
			script, err := tmpl.ParseFunc(vars, command, tmpl.StringFunc)
			require.NoError(t, err)
			output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", script).CombinedOutput()
			if tc.want != "" {
				require.Error(t, err)
				require.Contains(t, string(output), tc.want)
			} else {
				require.NoError(t, err, "%s", output)
				require.Contains(t, string(output), fmt.Sprintf("%x", sha256.Sum256(img.Bytes())))
			}
		})
	}
}

func TestCAPKKBootstrapRejectsMissingCoreDependencies(t *testing.T) {
	for _, path := range []string{"roles/precheck/os", "roles/kubernetes/pre-kubernetes/tasks/install_kubelet.yaml"} {
		t.Run(path, func(t *testing.T) {
			dir := assembleCAPKK(t)
			require.NoError(t, os.RemoveAll(filepath.Join(dir, path)))
			p, err := project.New(t.Context(), localCAPKK(dir, "add_node"), false)
			require.NoError(t, err)
			_, err = p.MarshalPlaybook()
			require.ErrorContains(t, err, filepath.Base(path))
		})
	}
}
