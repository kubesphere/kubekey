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

// Package capkk_test checks the NFS /etc/hosts entries of the init script
// assembled into the CAPKK project. The shared assertions live in
// test/builtin/internal/nfshosts.
package capkk_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/project"
	"github.com/kubesphere/kubekey/v4/test/builtin/internal/nfshosts"
)

func TestCAPKKInitOSNFSHostsAddressFamilies(t *testing.T) {
	dir := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "../../../hack/assemble-capkk-project.sh", dir).CombinedOutput()
	require.NoError(t, err, "%s", out)

	p, err := project.New(t.Context(), kkcorev1.Playbook{Spec: kkcorev1.PlaybookSpec{
		Project: kkcorev1.PlaybookProject{Addr: dir}, Playbook: "playbooks/add_node.yaml",
	}}, false)
	require.NoError(t, err)
	book, err := p.MarshalPlaybook()
	require.NoError(t, err)

	hasNativeInit := false
	for _, play := range book.Play {
		for _, role := range play.Roles {
			if role.Role == "native/init" {
				hasNativeInit = true
				break
			}
		}
	}
	require.True(t, hasNativeInit, "CAPKK add_node.yaml must include the shared native/init role")

	initOSPath := filepath.Join(dir, "roles/native/init/templates/init-os.sh")
	raw, err := os.ReadFile(initOSPath)
	require.NoError(t, err, "read %s", initOSPath)

	nfshosts.AssertInitOSNFSHostsEntries(t, string(raw))
}
