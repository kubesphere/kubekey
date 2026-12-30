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

// Package capkk_test checks that the CAPKK Docker version query keeps Docker's
// Go template literal after KubeKey renders the task command.
package capkk_test

import (
	"testing"

	"github.com/kubesphere/kubekey/v4/test/builtin/internal/dockercheck"
)

func TestCAPKKDockerVersionCommandTemplate(t *testing.T) {
	dockercheck.AssertVersionCommandRendered(
		t,
		"../../../builtin/roles/cri/docker/tasks/main.yaml",
		"Docker | Check if Docker is installed on the system",
	)
}
