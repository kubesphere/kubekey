/*
Copyright 2023 The KubeSphere Authors.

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
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

func TestSSHInitPrivateKeyPriority(t *testing.T) {
	inlineKey := testPrivateKeyPEM(t)
	fileKey := testPrivateKeyPEM(t)
	path := filepath.Join(t.TempDir(), "identity")
	require.NoError(t, os.WriteFile(path, fileKey, 0o600))

	for _, tc := range []struct {
		name   string
		inline []byte
		want   []byte
	}{
		{name: "inline before file", inline: inlineKey, want: inlineKey},
		{name: "explicit file before defaults", want: fileKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := ssh.ParsePrivateKey(tc.want)
			require.NoError(t, err)
			config := &ssh.ServerConfig{
				PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
					if !bytes.Equal(want.PublicKey().Marshal(), key.Marshal()) {
						return nil, errors.New("unexpected private key")
					}
					return nil, nil
				},
			}
			dial, _ := sshInitTestServer(t, config, true, 0)
			conn := &sshConnector{
				Host: "test-host", Port: 22, User: "root",
				PrivateKey: path, PrivateKeyContent: string(tc.inline), useDefaultPrivateKeys: true,
			}
			require.NoError(t, conn.initWithDial(dial))
			require.NoError(t, conn.Close(t.Context()))
		})
	}
}

func TestSSHInitClosesClientOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		openSession bool
		shellStatus uint32
		wantErr     string
	}{
		{name: "session rejected", wantErr: "failed to create session"},
		{name: "shell detection fails", openSession: true, shellStatus: 1, wantErr: "failed to env command"},
		{name: "success", openSession: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := &ssh.ServerConfig{
				PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
					if string(password) != "test-password" {
						return nil, errors.New("unexpected password")
					}
					return nil, nil
				},
			}
			dial, done := sshInitTestServer(t, config, tc.openSession, tc.shellStatus)
			conn := &sshConnector{Host: "test-host", Port: 22, User: "root", Password: "test-password"}
			err := conn.initWithDial(dial)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, conn.client)
			} else {
				require.NoError(t, err)
				require.Equal(t, "/bin/sh", conn.shell)
				select {
				case <-done:
					t.Fatal("SSH connection closed after successful initialization")
				default:
				}
				require.NoError(t, conn.Close(t.Context()))
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("SSH server did not observe the client closing")
			}
		})
	}
}

// Use a socket pair so the test exercises real SSH sessions without listening on TCP.
func sshInitTestServer(t *testing.T, config *ssh.ServerConfig, openSession bool, shellStatus uint32) (func(string, string, *ssh.ClientConfig) (*ssh.Client, error), <-chan struct{}) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	require.NoError(t, err)
	config.AddHostKey(signer)

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	require.NoError(t, err)
	clientFile := os.NewFile(uintptr(fds[0]), "ssh-test-client")
	defer clientFile.Close()
	serverFile := os.NewFile(uintptr(fds[1]), "ssh-test-server")
	defer serverFile.Close()
	client, err := net.FileConn(clientFile)
	require.NoError(t, err)
	server, err := net.FileConn(serverFile)
	require.NoError(t, err)
	require.NoError(t, client.SetDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, server.SetDeadline(time.Now().Add(5*time.Second)))

	done := make(chan struct{})
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
		<-done
	})
	go func() {
		defer close(done)
		defer server.Close()
		conn, channels, requests, err := ssh.NewServerConn(server, config)
		if err != nil {
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			if !openSession || incoming.ChannelType() != "session" {
				_ = incoming.Reject(ssh.Prohibited, "session unavailable")
				continue
			}
			channel, requests, err := incoming.Accept()
			if err != nil {
				return
			}
			for req := range requests {
				var payload struct{ Command string }
				if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil || payload.Command != "echo $SHELL" {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				_, _ = io.WriteString(channel, "/bin/sh\n")
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{shellStatus}))
				break
			}
			_ = channel.Close()
		}
	}()
	return func(_, addr string, config *ssh.ClientConfig) (*ssh.Client, error) {
		conn, channels, requests, err := ssh.NewClientConn(client, addr, config)
		if err != nil {
			return nil, err
		}
		return ssh.NewClient(conn, channels, requests), nil
	}, done
}
