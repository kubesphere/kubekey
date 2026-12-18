package cabpk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	kkcorev1alpha1 "github.com/kubesphere/kubekey/api/core/v1alpha1"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kubesphere/kubekey/v4/pkg/connector"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/executor"
	"github.com/kubesphere/kubekey/v4/pkg/modules/cabpk"
	"github.com/kubesphere/kubekey/v4/pkg/modules/internal"
	"github.com/kubesphere/kubekey/v4/pkg/modules/testutil"
)

const cloudConfig = `## template: jinja
#cloud-config
write_files:
- path: /run/kubeadm/kubeadm.yaml
  owner: root:root
  permissions: '0640'
  encoding: plain
  content: |
    kind: JoinConfiguration
    nodeRegistration:
      name: {{ .node_name }}
- path: /space and 'quote'/empty
runcmd:
- kubeadm join --config /run/kubeadm/kubeadm.yaml
- [printf, '%s', "a'b;literal"]
users: [default]
`

type put struct {
	dst     string
	content string
	mode    fs.FileMode
}

type recordingConnector struct {
	connector.Connector
	opened, closed   int
	writes           []put
	commands, events []string
	writeErr         error
	commandErr       error
}

func (c *recordingConnector) Init(context.Context) error {
	c.opened++
	return nil
}

func (c *recordingConnector) Close(context.Context) error {
	c.closed++
	return nil
}

func (c *recordingConnector) PutFile(_ context.Context, data []byte, dst string, mode fs.FileMode) error {
	c.writes = append(c.writes, put{dst, string(data), mode})
	c.events = append(c.events, "write")
	return c.writeErr
}

func (c *recordingConnector) ExecuteCommand(_ context.Context, cmd string) ([]byte, []byte, error) {
	c.commands = append(c.commands, cmd)
	c.events = append(c.events, "command")
	return []byte("connector-stdout-canary"), []byte("connector-stderr-canary"), c.commandErr
}

func invokeCABPK(t *testing.T, payload string, conn connector.Connector) func(string, string) (string, string, error) {
	t.Helper()
	input := filepath.Join(t.TempDir(), "cloud-config")
	require.NoError(t, os.WriteFile(input, []byte(payload), 0o600))
	v := testutil.NewTestVariable([]string{"localhost"}, map[string]any{
		"input": input, "node_name": "test-node",
	})
	ctx := t.Context()
	if conn != nil {
		ctx = context.WithValue(ctx, internal.ConnKey, conn)
	}
	return func(phase, creates string) (string, string, error) {
		raw, err := json.Marshal(map[string]string{
			"phase": phase, "cloud_config_path": "{{ .input }}", "creates": creates,
		})
		require.NoError(t, err)
		return cabpk.ModuleCABPK(ctx, internal.ExecOptions{
			Args: runtime.RawExtension{Raw: raw}, Host: "localhost", Variable: v,
		})
	}
}

func TestCABPKPrecheckAndApply(t *testing.T) {
	conn := &recordingConnector{}
	run := invokeCABPK(t, cloudConfig, conn)

	for range 2 {
		out, stderr, err := run("precheck", "")
		require.NoError(t, err)
		require.Equal(t, "CABPK input validated (2 files, 2 commands)", out)
		require.Empty(t, stderr)
	}
	require.Zero(t, conn.opened)
	require.Empty(t, conn.events)

	out, stderr, err := run("apply", "")
	require.NoError(t, err)
	require.Equal(t, "CABPK applied (2 files, 2 commands)", out)
	require.Empty(t, stderr)
	require.Equal(t, 1, conn.opened)
	require.Equal(t, 1, conn.closed)
	require.Equal(t, []put{
		{"/run/kubeadm/kubeadm.yaml", "kind: JoinConfiguration\nnodeRegistration:\n  name: test-node\n", 0o640},
		{"/space and 'quote'/empty", "", 0o644},
	}, conn.writes)
	require.Equal(t, []string{
		"chown 'root:root' '/run/kubeadm/kubeadm.yaml'",
		"kubeadm join --config /run/kubeadm/kubeadm.yaml",
		"'printf' '%s' 'a'\\''b;literal'",
	}, conn.commands)
	require.Equal(t, []string{"write", "command", "write", "command", "command"}, conn.events)
}

func TestCABPKRejectsInvalidInputBeforeConnecting(t *testing.T) {
	for _, tc := range []struct{ name, payload, field string }{
		{"empty input", "", "cloud-config"},
		{"malformed YAML", cloudConfig + "broken: [invalid\n", "cloud-config"},
		{"extra document", cloudConfig + "---\nruncmd: [echo]\n", "cloud-config"},
		{"unsupported directive", cloudConfig + "disk_setup: {}\n", "disk_setup"},
		{"duplicate directive", cloudConfig + "runcmd: [echo]\n", "runcmd"},
		{"relative path", strings.Replace(cloudConfig, "/run/kubeadm", "run/kubeadm", 1), "write_files[0].path"},
		{"unclean path", strings.Replace(cloudConfig, "/run/kubeadm", "/run/../kubeadm", 1), "write_files[0].path"},
		{"missing path", "write_files: [{content: value}]\nruncmd: [echo]\n", "write_files[0].path"},
		{"invalid mode", strings.Replace(cloudConfig, "'0640'", "'0999'", 1), "write_files[0].permissions"},
		{"unsupported encoding", strings.Replace(cloudConfig, "encoding: plain", "encoding: b64", 1), "write_files[0].encoding"},
		{"append", strings.Replace(cloudConfig, "encoding: plain", "append: true", 1), "write_files[0].append"},
		{"defer", strings.Replace(cloudConfig, "encoding: plain", "defer: true", 1), "write_files[0].defer"},
		{"invalid owner", strings.Replace(cloudConfig, "root:root", "root:--invalid", 1), "write_files[0].owner"},
		{"missing template variable", strings.Replace(cloudConfig, ".node_name", ".secret_canary", 1), "write_files[0].content"},
		{"missing commands", "write_files: []\n", "runcmd"},
		{"empty command", "runcmd: [' ']\n", "runcmd[0]"},
		{"empty command array", "runcmd: [[]]\n", "runcmd[0]"},
		{"non-string argument", strings.Replace(cloudConfig, "printf, '%s'", "printf, 123", 1), "runcmd[1][1]"},
		{"command NUL", "runcmd: [\"command\\0argument\"]\n", "runcmd[0]"},
		{"unsupported user", strings.Replace(cloudConfig, "users: [default]", "users: [root]", 1), "users[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &recordingConnector{}
			run := invokeCABPK(t, tc.payload, conn)
			for _, phase := range []string{"precheck", "apply"} {
				out, stderr, err := run(phase, "")
				require.ErrorContains(t, err, "InvalidBootstrapData")
				require.ErrorContains(t, err, tc.field)
				require.NotContains(t, fmt.Sprintf("%+v", err), "secret_canary")
				require.Equal(t, internal.StdoutFailed, out)
				require.Empty(t, stderr)
			}
			require.Zero(t, conn.opened)
			require.Empty(t, conn.events)
		})
	}
}

func TestCABPKApplyWithCompletionFile(t *testing.T) {
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHELL", "/bin/sh")
	dir := t.TempDir()
	dst := filepath.Join(dir, "payload")
	marker := filepath.Join(dir, "done with 'quotes'")
	payload := fmt.Sprintf(`write_files:
- path: %q
  content: start
  permissions: '0600'
runcmd:
- %q
- [touch, %q]
`, dst, "printf ' once' >> '"+dst+"'", marker)
	run := invokeCABPK(t, payload, nil)

	_, _, err := run("precheck", marker)
	require.NoError(t, err)
	require.NoFileExists(t, dst)
	require.NoFileExists(t, marker)
	out, _, err := run("apply", marker)
	require.NoError(t, err)
	require.Equal(t, "CABPK applied (1 files, 2 commands)", out)
	require.FileExists(t, marker)
	info, err := os.Stat(dst)
	require.NoError(t, err)
	require.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, "start once", string(data))

	require.NoError(t, os.WriteFile(dst, []byte("updated after apply"), 0o600))
	out, _, err = run("apply", marker)
	require.NoError(t, err)
	require.Equal(t, internal.StdoutSkip, out)
	data, err = os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, "updated after apply", string(data))
}

func TestCABPKRejectsInvalidCompletionFile(t *testing.T) {
	conn := &recordingConnector{}
	run := invokeCABPK(t, cloudConfig, conn)
	for _, path := range []string{"relative", "/run/kubeadm/kubeadm.yaml"} {
		for _, phase := range []string{"precheck", "apply"} {
			_, _, err := run(phase, path)
			require.ErrorContains(t, err, "cabpk.creates")
		}
	}
	require.Zero(t, conn.opened)
	_, _, err := run("apply", "/run/bootstrap.done")
	require.ErrorContains(t, err, "could not check the completion file")
	require.Empty(t, conn.writes)
	require.Len(t, conn.commands, 1)
}

func TestCABPKExecutionRecordsExcludePayload(t *testing.T) {
	const canary = "cabpk-payload-canary"
	for _, scenario := range []string{"success", "write failure", "command failure"} {
		t.Run(scenario, func(t *testing.T) {
			client, pb, err := _const.NewTestPlaybook([]string{"node"})
			require.NoError(t, err)
			workdir := t.TempDir()
			pb.Spec.Config.Spec.Raw = fmt.Appendf(nil, `{"work_dir":%q}`, workdir)
			pb.Spec.Playbook = filepath.Join(workdir, "bootstrap.yaml")
			require.NoError(t, client.Create(t.Context(), pb))

			payload := fmt.Sprintf("write_files: [{path: /run/kubeadm.yaml, content: %s}]\nruncmd: [printf %s, true-command]\n", canary, canary)
			input := filepath.Join(t.TempDir(), "cloud-config")
			require.NoError(t, os.WriteFile(input, []byte(payload), 0o600))
			play := fmt.Sprintf(`- hosts: node
  gather_facts: false
  tasks:
    - name: Verify input
      cabpk:
        phase: precheck
        cloud_config_path: %q
    - name: Apply input
      cabpk:
        phase: apply
        cloud_config_path: %q
      register: bootstrap_result
`, input, input)
			require.NoError(t, os.WriteFile(pb.Spec.Playbook, []byte(play), 0o600))
			conn := &recordingConnector{}
			switch scenario {
			case "write failure":
				conn.writeErr = fmt.Errorf("write error: %s", canary)
			case "command failure":
				conn.commandErr = fmt.Errorf("command error: %s", canary)
			}

			var log bytes.Buffer
			ctx := context.WithValue(t.Context(), internal.ConnKey, conn)
			err = executor.NewPlaybookExecutor(ctx, client, pb, &log).Exec(ctx)
			switch scenario {
			case "success":
				require.NoError(t, err)
				require.Equal(t, kkcorev1.PlaybookPhaseSucceeded, pb.Status.Phase)
				require.Len(t, conn.commands, 2)
			case "write failure":
				require.ErrorContains(t, err, "cabpk.write_files[0]")
				require.Empty(t, conn.commands)
			case "command failure":
				require.ErrorContains(t, err, "cabpk.runcmd[0]")
				require.Len(t, conn.commands, 1)
			}
			require.Equal(t, 1, conn.opened)
			require.Equal(t, 1, conn.closed)
			require.Len(t, conn.writes, 1)

			tasks := &kkcorev1alpha1.TaskList{}
			require.NoError(t, client.List(ctx, tasks))
			require.Len(t, tasks.Items, 2)
			taskJSON, errJSON := json.Marshal(tasks)
			require.NoError(t, errJSON)

			varFile := filepath.Join(workdir, _const.RuntimeDir, kkcorev1.SchemeGroupVersion.String(),
				_const.RuntimePlaybookDir, pb.Namespace, pb.Name, _const.RuntimePlaybookVariableDir, "node.yaml")
			vars, readErr := os.ReadFile(varFile)
			require.NoError(t, readErr)
			require.Contains(t, string(vars), "bootstrap_result")
			for _, record := range []string{string(taskJSON), string(vars), log.String(), fmt.Sprintf("%+v", err), pb.Status.FailureMessage} {
				require.NotContains(t, record, canary)
				require.NotContains(t, record, "connector-stdout-canary")
				require.NotContains(t, record, "connector-stderr-canary")
			}
		})
	}
}
