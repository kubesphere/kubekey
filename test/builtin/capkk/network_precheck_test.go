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

// Package capkk_test. CAPKK's network precheck must actually fail when the
// configured IPv4 or IPv6 address is not assigned to any network interface.
// The task command is rendered from the real YAML task and executed with a fake
// `ip` binary, so a malformed shell condition cannot silently pass.
package capkk_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkNetworkPrecheckFile = "../../../builtin/capkk/roles/precheck/env_check/tasks/network.yaml"

func TestCAPKKNetworkInterfacePrecheck(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is required to execute the network precheck command")
	}

	tasks := loadCAPKKNetworkPrecheckTasks(t, capkkNetworkPrecheckFile)
	command := taskCommand(t, tasks, "Should found network interface")

	testcases := []struct {
		name       string
		vars       map[string]any
		ipOutput   string
		wantError  bool
		wantOutput string
	}{
		{
			name:       "missing ipv4 address fails",
			vars:       map[string]any{"internal_ipv4": "192.0.2.10"},
			ipOutput:   "",
			wantError:  true,
			wantOutput: "No ipv4 network interface found",
		},
		{
			name:     "present ipv4 address passes",
			vars:     map[string]any{"internal_ipv4": "192.0.2.10"},
			ipOutput: "inet 192.0.2.10/24 scope global eth0",
		},
		{
			name:       "missing ipv6 address fails",
			vars:       map[string]any{"internal_ipv6": "2001:db8::10"},
			ipOutput:   "",
			wantError:  true,
			wantOutput: "No ipv6 network interface found",
		},
		{
			name:     "present ipv6 address passes",
			vars:     map[string]any{"internal_ipv6": "2001:db8::10"},
			ipOutput: "inet6 2001:db8::10/64 scope global eth0",
		},
		{
			name: "both addresses present pass",
			vars: map[string]any{
				"internal_ipv4": "192.0.2.10",
				"internal_ipv6": "2001:db8::10",
			},
			ipOutput: "inet 192.0.2.10/24 scope global eth0\ninet6 2001:db8::10/64 scope global eth0",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			rendered, err := tmpl.Parse(tc.vars, command)
			require.NoError(t, err, "render network precheck command")

			fakeBin := t.TempDir()
			fakeIP := fakeBin + "/ip"
			require.NoError(t, os.WriteFile(fakeIP, []byte("#!/bin/sh\nprintf '%s\\n' \"$FAKE_IP_OUTPUT\"\n"), 0o755))

			cmd := exec.Command(bash, "-c", string(rendered))
			cmd.Env = append(os.Environ(),
				"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"FAKE_IP_OUTPUT="+tc.ipOutput,
			)
			output, err := cmd.CombinedOutput()
			if tc.wantError {
				require.Error(t, err, "output: %s", output)
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr)
				assert.Equal(t, 1, exitErr.ExitCode(), "output: %s", output)
				assert.Contains(t, string(output), tc.wantOutput)
				return
			}
			require.NoError(t, err, "output: %s", output)
		})
	}
}

func loadCAPKKNetworkPrecheckTasks(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", path)

	return tasks
}
