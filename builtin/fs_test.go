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

package builtin_test

import (
	"io/fs"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	kkprojectv1 "github.com/kubesphere/kubekey/api/project/v1"

	"github.com/kubesphere/kubekey/v4/builtin"
	"github.com/kubesphere/kubekey/v4/pkg/modules"
)

func TestBuiltinTasksHaveNoUnknownFields(t *testing.T) {
	err := fs.WalkDir(builtin.BuiltinPlaybook, "roles", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.Contains(path, "/tasks/") || !strings.HasSuffix(path, ".yaml") {
			return nil
		}
		data, err := fs.ReadFile(builtin.BuiltinPlaybook, path)
		if err != nil {
			return err
		}
		var blocks []kkprojectv1.Block
		if err := yaml.Unmarshal(data, &blocks); err != nil {
			t.Errorf("%s: %v", path, err)
			return nil
		}
		checkUnknownFields(t, path, blocks)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkUnknownFields(t *testing.T, path string, blocks []kkprojectv1.Block) {
	t.Helper()
	for _, b := range blocks {
		checkUnknownFields(t, path, b.Block)
		checkUnknownFields(t, path, b.Rescue)
		checkUnknownFields(t, path, b.Always)
		for name := range b.UnknownField {
			if modules.FindModule(name) == nil {
				t.Errorf("%s: task %q has field %q, which is neither a task field nor a module", path, b.Name, name)
			}
		}
	}
}
