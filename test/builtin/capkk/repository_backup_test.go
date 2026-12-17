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

// Package capkk_test. The shared offline repository task assembled into CAPKK
// must generate a timestamp without whitespace and quote every backup path that
// embeds the timestamp; otherwise the shell splits the path into multiple mv
// arguments.
package capkk_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubesphere/kubekey/v4/pkg/converter/tmpl"
)

func TestCAPKKRepositoryBackupPaths(t *testing.T) {
	dir := assembleCAPKKProject(t)
	tasks := loadCAPKKTasks(t, filepath.Join(dir, "roles/native/repository/tasks/install_package.yaml"))
	renderedVars := map[string]any{
		"tmp_dir":            "/var/lib/kubekey",
		"inventory_hostname": "node1",
		"native": map[string]any{
			"node_only": true,
			"packages": map[string]any{
				"debs": []any{"socat"},
				"rpms": []any{"socat"},
			},
		},
		"kubernetes": map[string]any{
			"kube_proxy": map[string]any{
				"mode": "iptables",
			},
		},
		"groups": map[string]any{},
	}

	testcases := []struct {
		name   string
		date   string
		quoted []string
	}{
		{
			name: "Repository | Initialize Debian-based repository and install required system packages",
			date: `now=$(date +"%Y%m%d%H%M%S")`,
			quoted: []string{
				`"/etc/apt/sources.list.kubekey-$now.bak"`,
				`"/etc/apt/sources.list.d.kubekey-$now.bak"`,
			},
		},
		{
			name: "Repository | Initialize RHEL-based repository and install required system packages",
			date: `BACKUP_FILE="/etc/yum.repos.d.kubekey.bak-$(date +%Y%m%d%H%M%S)"`,
			quoted: []string{
				`"$BACKUP_FILE"`,
			},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			command := taskCommand(t, tasks, tc.name)

			rendered, err := tmpl.Parse(renderedVars, command)
			require.NoError(t, err, "render %s", tc.name)
			renderedCommand := string(rendered)

			assert.Contains(t, renderedCommand, tc.date)
			assert.NotContains(t, renderedCommand, "%Y-%m-%d %H:%M:%S")
			for _, path := range tc.quoted {
				assert.Contains(t, renderedCommand, path)
			}
			assert.NotRegexp(t, `(?m)(?:^|\s)/\S*kubekey-\$now\.bak(?:\s|$)`, renderedCommand,
				"every backup path must be quoted so $now cannot split into extra mv arguments")
		})
	}
}
