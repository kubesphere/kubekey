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

// Package dockercheck verifies that community and CAPKK playbooks escape the
// Docker Go template used by the version query, so KubeKey's own template
// engine preserves it for the Docker CLI.
package dockercheck

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const wantCommand = "docker version --format '{{ .Client.Version }}' 2>/dev/null || true"

// AssertVersionCommandRendered loads the named task from path, renders its
// command with KubeKey's template engine, and asserts the Docker template
// reaches the shell unchanged.
func AssertVersionCommandRendered(t *testing.T, path, taskName string) {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "parse %s", path)

	task := findTask(tasks, taskName)
	require.NotNil(t, task, "task %q not found", taskName)
	command, ok := task["command"].(string)
	require.True(t, ok, "task %q has no command", taskName)

	rendered, err := tmpl.Parse(map[string]any{}, command)
	require.NoError(t, err, "render %s", taskName)
	assert.Equal(t, wantCommand, strings.TrimSpace(string(rendered)))
}

func findTask(tasks []map[string]any, name string) map[string]any {
	for _, task := range tasks {
		if task["name"] == name {
			return task
		}
		blocks, ok := task["block"].([]any)
		if !ok {
			continue
		}
		children := make([]map[string]any, 0, len(blocks))
		for _, block := range blocks {
			child, ok := block.(map[string]any)
			if !ok {
				continue
			}
			children = append(children, child)
		}
		if found := findTask(children, name); found != nil {
			return found
		}
	}

	return nil
}
