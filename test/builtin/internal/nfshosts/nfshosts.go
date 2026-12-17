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

// Package nfshosts provides shared assertions for the NFS hosts block of the
// init scripts embedded in the core and CAPKK builtin projects. Both scripts
// must render IPv4, IPv6 and dual-stack NFS host entries with the matching
// address family; keeping the check here avoids duplicating the test cases in
// the two builtin test packages.
package nfshosts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

// AssertInitOSNFSHostsEntries extracts the "# nfs hosts" block from the
// rendered init script and asserts its complete /etc/hosts entry list for a
// dual-stack, an IPv6-only and an IPv4-only NFS host.
func AssertInitOSNFSHostsEntries(t *testing.T, script string) {
	t.Helper()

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

	rendered, err := tmpl.Parse(vars, initOSNFSBlock(t, script))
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

func initOSNFSBlock(t *testing.T, script string) string {
	t.Helper()

	start := strings.Index(script, "# nfs hosts")
	require.GreaterOrEqual(t, start, 0, "NFS hosts block start marker not found")

	rest := script[start:]
	end := strings.Index(rest, "# kubekey hosts END")
	require.GreaterOrEqual(t, end, 0, "hosts block end marker not found")

	return rest[:end]
}
