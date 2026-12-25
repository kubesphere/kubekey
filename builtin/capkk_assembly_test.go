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
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/project"
)

const capkkAssemblyScript = "../hack/assemble-capkk-project.sh"

func assembleCAPKK(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out, err := exec.CommandContext(t.Context(), capkkAssemblyScript, dir).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return dir
}

func localCAPKK(dir, name string) kkcorev1.Playbook {
	return kkcorev1.Playbook{Spec: kkcorev1.PlaybookSpec{
		Project:  kkcorev1.PlaybookProject{Addr: dir},
		Playbook: "playbooks/" + name + ".yaml",
	}}
}

func TestAssembledCAPKKProject(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), capkkAssemblyScript, "--verify-only").CombinedOutput()
	require.NoError(t, err, "%s", out)
	volume := assembleCAPKK(t)
	makeProjectReadOnly(t, volume)

	for _, entry := range []string{"host_check", "add_node", "delete_node", "cluster_components"} {
		t.Run(entry, func(t *testing.T) {
			proj, err := project.New(t.Context(), localCAPKK(volume, entry), false)
			require.NoError(t, err)
			pb, err := proj.MarshalPlaybook()
			require.NoError(t, err)
			require.NotEmpty(t, pb.Play)
		})
	}

	require.NoDirExists(t, filepath.Join(volume, "roles/capkk"))
	for _, rel := range []string{
		"roles/uninstall/kubernetes/tasks/kubernetes.yaml",
		"roles/uninstall/kubernetes/tasks/main.yaml",
		"roles/uninstall/kubernetes/tasks/network.yaml",
		"roles/uninstall/kubernetes/local/tasks/main.yaml",
	} {
		want, err := os.ReadFile(rel)
		require.NoError(t, err)
		got, err := os.ReadFile(filepath.Join(volume, rel))
		require.NoError(t, err)
		require.Equal(t, want, got, rel)
	}
}

func TestCAPKKAssemblyHasNoPrivateRoles(t *testing.T) {
	require.NoDirExists(t, filepath.Join("roles", "capkk"))
	require.NoDirExists(t, filepath.Join("playbooks", "capkk", "roles"))
	volume := assembleCAPKK(t)
	require.NoDirExists(t, filepath.Join(volume, "roles", "capkk"))
}

func TestIncompleteCAPKKProjectVolumeFailsToLoad(t *testing.T) {
	for _, tc := range []struct {
		path, want string
	}{
		{"roles/precheck/os", `failed to find role "precheck/os"`},
		{"roles/kubernetes/pre-kubernetes/tasks/install_kubelet.yaml", `failed to find include_task "../../tasks/install_kubelet.yaml"`},
		{"playbooks/vars/main.yaml", `failed to find vars_files "vars/main.yaml"`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			volume := assembleCAPKK(t)
			require.NoError(t, os.RemoveAll(filepath.Join(volume, tc.path)))
			makeProjectReadOnly(t, volume)
			proj, err := project.New(t.Context(), localCAPKK(volume, "add_node"), false)
			require.NoError(t, err)
			pb, err := proj.MarshalPlaybook()
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, pb)
		})
	}
}

func makeProjectReadOnly(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			return os.Chmod(path, 0o755)
		}))
	})
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(path, info.Mode().Perm()&^0o222)
	}))
}
