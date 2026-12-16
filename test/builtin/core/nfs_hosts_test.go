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

// Package core_test. The init script writes /etc/hosts entries for every role
// group. The NFS block must use the address family it is testing: IPv4 hosts
// get their IPv4 address, IPv6 hosts get their IPv6 address, and dual-stack
// hosts get both. A copy/paste error that printed internal_ipv4 in the IPv6
// branch duplicated the IPv4 line and emitted an empty address for IPv6-only
// NFS hosts.
package core_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/kubesphere/kubekey/v4/builtin/core"
	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

func TestInitOSNFSHostsAddressFamilies(t *testing.T) {
	raw, err := core.BuiltinPlaybook.ReadFile("roles/native/init/templates/init-os.sh")
	require.NoError(t, err, "read init-os.sh from the embedded playbook")

	vars := map[string]any{
		"groups": map[string]any{
			"nfs": []any{"dual-stack", "ipv6-only", "ipv4-only"},
		},
		"hostvars": map[string]any{
			"dual-stack": map[string]any{
				"internal_ipv4": "192.0.2.10",
				"internal_ipv6": "2001:db8::10",
				"hostname":      "dual-stack",
			},
			"ipv6-only": map[string]any{
				"internal_ipv6": "2001:db8::11",
				"hostname":      "ipv6-only",
			},
			"ipv4-only": map[string]any{
				"internal_ipv4": "192.0.2.12",
				"hostname":      "ipv4-only",
			},
		},
	}

	rendered, err := tmpl.Parse(vars, initOSNFSTemplate(t, string(raw)))
	require.NoError(t, err, "render the NFS hosts block")

	var entries []string
	for _, line := range strings.Split(string(rendered), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entries = append(entries, line)
	}

	assert.Equal(t, []string{
		"192.0.2.10 dual-stack",
		"2001:db8::10 dual-stack",
		"2001:db8::11 ipv6-only",
		"192.0.2.12 ipv4-only",
	}, entries)
}

func initOSNFSTemplate(t *testing.T, script string) string {
	t.Helper()

	start := strings.Index(script, "# nfs hosts")
	require.GreaterOrEqual(t, start, 0, "NFS hosts block start marker not found")

	rest := script[start:]
	end := strings.Index(rest, "# kubekey hosts END")
	require.GreaterOrEqual(t, end, 0, "hosts block end marker not found")

	return rest[:end]
}
