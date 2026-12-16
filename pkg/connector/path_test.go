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

package connector

import (
	"context"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExpandTildePath(t *testing.T) {
	testcases := []struct {
		name, dst, home, want string
	}{
		{"home-relative destination", "~/.kube/config", "/home/k8s", "/home/k8s/.kube/config"},
		{"home directory only", "~", "/home/k8s", "/home/k8s"},
		{"home with trailing slash", "~/config", "/home/k8s/", "/home/k8s/config"},
		{"root home", "~/config", "/", "/config"},
		{"absolute destination unchanged", "/root/.kube/config", "/home/k8s", "/root/.kube/config"},
		{"relative destination unchanged", "config", "/home/k8s", "config"},
		{"tilde in the middle unchanged", "./~/.kube/config", "/home/k8s", "./~/.kube/config"},
		{"named user unchanged", "~k8s/.kube/config", "/home/k8s", "~k8s/.kube/config"},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, expandTildePath(tc.dst, tc.home))
		})
	}
}

func TestPutFileExpandsTilde(t *testing.T) {
	kubeconfig := []byte("apiVersion: v1\nkind: Config\n")
	testcases := []struct {
		name  string
		write func(t *testing.T, home string, data []byte) error
	}{
		{
			name:  "through sftp",
			write: writeFileThroughSFTP,
		},
		{
			name:  "through local connector",
			write: writeFileThroughLocalConnector,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			require.NoError(t, tc.write(t, home, kubeconfig))
			assertKubeconfigWrittenToHome(t, home, kubeconfig)
		})
	}
}

func writeFileThroughSFTP(t *testing.T, home string, data []byte) error {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	server, err := sftp.NewServer(serverConn, sftp.WithServerWorkingDirectory(home))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = server.Close()
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	go func() {
		_ = server.Serve()
	}()

	client, err := sftp.NewClientPipe(clientConn, clientConn)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = client.Close()
	})

	return putSFTPFile(client, data, "~/.kube/config", 0600)
}

func writeFileThroughLocalConnector(t *testing.T, home string, data []byte) error {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("HOME is not used as the user home directory on Windows")
	}
	t.Setenv("HOME", home)
	conn := &localConnector{}

	return conn.PutFile(context.Background(), data, "~/.kube/config", 0600)
}

func assertKubeconfigWrittenToHome(t *testing.T, home string, want []byte) {
	t.Helper()
	target := filepath.Join(home, ".kube", "config")
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0600), info.Mode().Perm())

	_, err = os.Stat(filepath.Join(home, "~"))
	assert.True(t, os.IsNotExist(err), "a literal ~ directory must not be created")
}
