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

// Package core_test checks the NFS /etc/hosts entries of the core native init
// script. The shared assertions live in test/builtin/internal/nfshosts.
package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	builtin "github.com/kubesphere/kubekey/v4/builtin"
	"github.com/kubesphere/kubekey/v4/test/builtin/internal/nfshosts"
)

func TestInitOSNFSHostsAddressFamilies(t *testing.T) {
	raw, err := builtin.BuiltinPlaybook.ReadFile("roles/native/init/templates/init-os.sh")
	require.NoError(t, err, "read init-os.sh from the embedded playbook")

	nfshosts.AssertInitOSNFSHostsEntries(t, string(raw))
}
