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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	_ homeResolver = (*localConnector)(nil)
	_ homeResolver = (*sshConnector)(nil)
)

func TestExpandTildePath(t *testing.T) {
	testcases := []struct {
		name string
		dst  string
		home string
		want string
	}{
		{
			name: "home directory",
			dst:  "~",
			home: "/home/alice",
			want: "/home/alice",
		},
		{
			name: "path below home",
			dst:  "~/foo/bar",
			home: "/home/alice",
			want: "/home/alice/foo/bar",
		},
		{
			name: "home with trailing slash",
			dst:  "~/foo",
			home: "/home/alice/",
			want: "/home/alice/foo",
		},
		{
			name: "named user is unchanged",
			dst:  "~alice/.kube/config",
			home: "/home/alice",
			want: "~alice/.kube/config",
		},
		{
			name: "absolute path is unchanged",
			dst:  "/var/lib/config",
			home: "/home/alice",
			want: "/var/lib/config",
		},
		{
			name: "relative path is unchanged",
			dst:  "config",
			home: "/home/alice",
			want: "config",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, expandTildePath(tc.dst, tc.home))
		})
	}
}

func TestResolveDestinationHome(t *testing.T) {
	testcases := []struct {
		name          string
		conn          Connector
		dest          string
		want          string
		wantHomeCalls int
	}{
		{
			name: "use connector user home",
			conn: &stubHomeConnector{
				stubConnector: &stubConnector{},
				home:          "/home/alice",
			},
			dest:          "~/.kube/config",
			want:          "/home/alice/.kube/config",
			wantHomeCalls: 1,
		},
		{
			name: "bare tilde resolves to home",
			conn: &stubHomeConnector{
				stubConnector: &stubConnector{},
				home:          "/home/alice",
			},
			dest:          "~",
			want:          "/home/alice",
			wantHomeCalls: 1,
		},
		{
			name: "do not resolve absolute path",
			conn: &stubHomeConnector{
				stubConnector: &stubConnector{},
				home:          "/home/alice",
			},
			dest:          "/etc/kubernetes/admin.conf",
			want:          "/etc/kubernetes/admin.conf",
			wantHomeCalls: 0,
		},
		{
			name: "do not resolve named user",
			conn: &stubHomeConnector{
				stubConnector: &stubConnector{},
				home:          "/home/alice",
			},
			dest:          "~alice/.kube/config",
			want:          "~alice/.kube/config",
			wantHomeCalls: 0,
		},
		{
			name:          "keep destination without home resolver",
			conn:          &stubConnector{},
			dest:          "~/.kube/config",
			want:          "~/.kube/config",
			wantHomeCalls: 0,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDestinationHome(context.Background(), tc.conn, tc.dest)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)

			if conn, ok := tc.conn.(*stubHomeConnector); ok {
				assert.Equal(t, tc.wantHomeCalls, conn.homeCalls)
			}
		})
	}
}

func TestResolveDestinationHomeErrors(t *testing.T) {
	lookupErr := errors.New("lookup failed")
	testcases := []struct {
		name            string
		home            string
		homeErr         error
		wantErrContains string
	}{
		{
			name:            "home lookup fails",
			homeErr:         lookupErr,
			wantErrContains: `failed to resolve home directory for destination "~/.kube/config"`,
		},
		{
			name:            "home is empty",
			wantErrContains: `connector user home directory is empty for destination "~/.kube/config"`,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &stubHomeConnector{
				stubConnector: &stubConnector{},
				home:          tc.home,
				homeErr:       tc.homeErr,
			}

			_, err := resolveDestinationHome(context.Background(), conn, "~/.kube/config")
			require.ErrorContains(t, err, tc.wantErrContains)
			if tc.homeErr != nil {
				require.ErrorIs(t, err, tc.homeErr)
			}
			assert.Equal(t, 1, conn.homeCalls)
		})
	}
}
