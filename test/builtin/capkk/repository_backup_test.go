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

// Package capkk_test. CAPKK's offline repository task must generate a timestamp
// without whitespace and quote every backup path that embeds the timestamp;
// otherwise the shell splits the path into multiple mv arguments.
package capkk_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

const capkkRepositoryTasksFile = "../../../builtin/capkk/roles/init/init-os/tasks/init_repository.yaml"

func TestCAPKKRepositoryBackupPaths(t *testing.T) {
	tasks := loadCAPKKRepositoryTasks(t, capkkRepositoryTasksFile)
	renderedVars := map[string]any{"tmp_dir": "/var/lib/kubekey"}

	testcases := []struct {
		name   string
		quoted []string
	}{
		{
			name: "Init debian repository",
			quoted: []string{
				`"/etc/apt/sources.list.kubekey-$now.bak"`,
				`"/etc/apt/sources.list.d.kubekey-$now.bak"`,
			},
		},
		{
			name: "Init rhel repository",
			quoted: []string{
				`"/etc/yum.repos.d.kubekey-$now.bak"`,
			},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			task := findCAPKKNestedTask(t, tasks, tc.name)
			require.NotNil(t, task, "task %q not found", tc.name)
			command, ok := task["command"].(string)
			require.True(t, ok, "task %q has no command", tc.name)

			rendered, err := tmpl.Parse(renderedVars, command)
			require.NoError(t, err, "render %s", tc.name)
			renderedCommand := string(rendered)

			assert.Contains(t, renderedCommand, "now=$(date +%Y%m%d%H%M%S)")
			assert.NotContains(t, renderedCommand, "%Y-%m-%d %H:%M:%S")
			for _, path := range tc.quoted {
				assert.Contains(t, renderedCommand, path)
			}
			assert.NotRegexp(t, `(?m)(?:^|\s)/\S*kubekey-\$now\.bak(?:\s|$)`, renderedCommand,
				"every backup path must be quoted so $now cannot split into extra mv arguments")
		})
	}
}

func findCAPKKNestedTask(t *testing.T, tasks []map[string]any, name string) map[string]any {
	t.Helper()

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
		if found := findCAPKKNestedTask(t, children, name); found != nil {
			return found
		}
	}

	return nil
}

func loadCAPKKRepositoryTasks(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &tasks), "unmarshal %s", path)

	return tasks
}
