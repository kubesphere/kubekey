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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type putFileCall struct {
	data []byte
	dest string
	mode fs.FileMode
}

type stubConnector struct {
	putFiles   []putFileCall
	commands   []string
	putFileErr error
	commandErr error
}

func (c *stubConnector) Init(context.Context) error {
	return nil
}

func (c *stubConnector) Close(context.Context) error {
	return nil
}

func (c *stubConnector) PutFile(_ context.Context, data []byte, dest string, mode fs.FileMode) error {
	c.putFiles = append(c.putFiles, putFileCall{data: data, dest: dest, mode: mode})
	return c.putFileErr
}

func (c *stubConnector) FetchFile(context.Context, string, io.Writer) error {
	return nil
}

func (c *stubConnector) ExecuteCommand(_ context.Context, cmd string) ([]byte, []byte, error) {
	c.commands = append(c.commands, cmd)
	return nil, nil, c.commandErr
}

type stubHomeConnector struct {
	*stubConnector
	home      string
	homeErr   error
	homeCalls int
}

func (c *stubHomeConnector) UserHomeDir(context.Context) (string, error) {
	c.homeCalls++
	return c.home, c.homeErr
}

func TestPutDataDestination(t *testing.T) {
	testcases := []struct {
		name          string
		dest          string
		wantDest      string
		wantDir       string
		wantHomeCalls int
	}{
		{
			name:          "resolve leading tilde",
			dest:          "~/.kube/config",
			wantDest:      "/home/alice/.kube/config",
			wantDir:       "/home/alice/.kube",
			wantHomeCalls: 1,
		},
		{
			name:          "leave absolute destination unchanged",
			dest:          "/etc/kubernetes/admin.conf",
			wantDest:      "/etc/kubernetes/admin.conf",
			wantDir:       "/etc/kubernetes",
			wantHomeCalls: 0,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &stubHomeConnector{
				stubConnector: &stubConnector{},
				home:          "/home/alice",
			}
			data := []byte("apiVersion: v1\n")
			mode := fs.FileMode(0o600)

			err := PutData(context.Background(), data, tc.dest, mode, conn)
			require.NoError(t, err)
			assert.Equal(t, tc.wantHomeCalls, conn.homeCalls)

			require.Len(t, conn.putFiles, 1)
			put := conn.putFiles[0]
			assert.Equal(t, data, put.data)
			assert.Equal(t, mode, put.mode)
			assert.True(t, strings.HasPrefix(put.dest, ".kk."), "expected a generated temporary name, got %q", put.dest)
			assert.NotContains(t, put.dest, "/")

			require.Len(t, conn.commands, 1)
			wantCommand := fmt.Sprintf(
				"mkdir -p '%s' && mv '%s' '%s' || { rm -f '%s'; exit 1; }",
				tc.wantDir, put.dest, tc.wantDest, put.dest,
			)
			assert.Equal(t, wantCommand, conn.commands[0])
		})
	}
}

func TestPutDataWithoutHomeResolver(t *testing.T) {
	conn := &stubConnector{}
	err := PutData(context.Background(), []byte("data"), "~/config.yaml", 0o600, conn)
	require.NoError(t, err)

	require.Len(t, conn.putFiles, 1)
	tmp := conn.putFiles[0].dest
	require.Len(t, conn.commands, 1)
	assert.Equal(t,
		fmt.Sprintf("mkdir -p '~' && mv '%s' '~/config.yaml' || { rm -f '%s'; exit 1; }", tmp, tmp),
		conn.commands[0],
	)
}

func TestPutDataErrors(t *testing.T) {
	homeErr := errors.New("resolve home")
	putFileErr := errors.New("put file")
	commandErr := errors.New("execute command")

	testcases := []struct {
		name         string
		homeErr      error
		putFileErr   error
		commandErr   error
		wantErr      error
		wantPutFiles int
		wantCommands int
	}{
		{
			name:         "resolve home fails",
			homeErr:      homeErr,
			wantErr:      homeErr,
			wantPutFiles: 0,
			wantCommands: 0,
		},
		{
			name:         "put file fails",
			putFileErr:   putFileErr,
			wantErr:      putFileErr,
			wantPutFiles: 1,
			wantCommands: 0,
		},
		{
			name:         "execute command fails",
			commandErr:   commandErr,
			wantErr:      commandErr,
			wantPutFiles: 1,
			wantCommands: 1,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &stubHomeConnector{
				stubConnector: &stubConnector{
					putFileErr: tc.putFileErr,
					commandErr: tc.commandErr,
				},
				home:    "/home/alice",
				homeErr: tc.homeErr,
			}

			err := PutData(context.Background(), []byte("data"), "~/.kube/config", 0o600, conn)
			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, 1, conn.homeCalls)
			assert.Len(t, conn.putFiles, tc.wantPutFiles)
			assert.Len(t, conn.commands, tc.wantCommands)
		})
	}
}
