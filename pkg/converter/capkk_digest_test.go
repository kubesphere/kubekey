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
package converter

import (
	"encoding/json"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestConvertCAPKKInventoryHosts(t *testing.T) {
	cluster := &capkkinfrav1beta1.KKCluster{Spec: capkkinfrav1beta1.KKClusterSpec{
		InventoryHosts: []capkkinfrav1beta1.InventoryHost{
			{Name: "legacy", Connector: capkkinfrav1beta1.InventoryHostConnector{
				Type: "ssh", Host: "192.0.2.10", Port: 2022, Password: "inline-legacy", PrivateKey: "/keys/legacy",
			}, Vars: runtime.RawExtension{Raw: []byte(`{
				"connector": {"port": 22, "user": "ubuntu", "privateKey": "/camel", "private_key": "/var-key", "timeout": 12},
				"internal_ipv4": "192.0.2.10", "custom": {"enabled": true}
			}`)}},
			{Name: "managed", Connector: capkkinfrav1beta1.InventoryHostConnector{
				SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{
					Name: "ssh-creds", PasswordKey: "ssh-password", PrivateKeyKey: "ssh-privatekey",
				},
				Password: "inline-typed-password", PrivateKey: "inline-typed-key",
			}, Vars: runtime.RawExtension{Raw: []byte(`{"connector": {
				"type": "ssh", "port": 2222, "password": "inline-vars-password",
				"privateKey": "inline-vars-key", "private_key_content": "inline-key-material",
				"password_file": "/old/password", "token": "inline-vars-token"
			}}`)}},
			{Name: "key-only", Connector: capkkinfrav1beta1.InventoryHostConnector{
				SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{Name: "ssh-creds", PrivateKeyKey: "alt-key"},
			}},
			{Name: "password-only", Connector: capkkinfrav1beta1.InventoryHostConnector{
				SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{Name: "ssh-creds", PasswordKey: "alt-password"},
			}},
			{Name: "vars-only", Vars: runtime.RawExtension{Raw: []byte(`{"connector":{
				"privateKey":"/keys/vars", "private_key_content":"inline-key", "password":"inline-password",
				"password_file":"/old/password", "passwordFile":"/old/password"
			}}`)}},
			{Name: "null-vars", Vars: runtime.RawExtension{Raw: []byte("null")}},
		},
	}}
	got, err := ConvertKKClusterToInventoryHost(cluster)
	require.NoError(t, err)
	for _, tt := range []struct {
		name string
		want string
	}{
		{"legacy", `{"connector":{"type":"ssh","host":"192.0.2.10","port":2022,"password":"inline-legacy","private_key":"/keys/legacy","user":"ubuntu","timeout":12},"internal_ipv4":"192.0.2.10","custom":{"enabled":true}}`},
		{"managed", `{"connector":{"type":"ssh","port":2222,"private_key":"/capkk/ssh/ssh-creds/ssh-privatekey"}}`},
		{"key-only", `{"connector":{"private_key":"/capkk/ssh/ssh-creds/alt-key"}}`},
		{"password-only", `{"connector":{}}`},
		{"vars-only", `{"connector":{"private_key":"/keys/vars","private_key_content":"inline-key","password":"inline-password"}}`},
		{"null-vars", `{"connector":{}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.JSONEq(t, tt.want, string(got[tt.name].Raw))
		})
	}
	require.Equal(t, "/capkk/ssh/ssh-creds", CAPKKHostSecretMountDir("ssh-creds"))
	require.Contains(t, string(cluster.Spec.InventoryHosts[1].Vars.Raw), "inline-vars-password")
}

func TestConvertCAPKKInventoryHostRejectsInvalidSecretMount(t *testing.T) {
	for _, ref := range []capkkinfrav1beta1.InventoryHostSecretRef{
		{Name: "../outside", PasswordKey: "value"},
		{Name: "valid"},
		{Name: "valid", PrivateKeyKey: "../outside"},
		{Name: "valid", PrivateKeyKey: ".."},
	} {
		cluster := &capkkinfrav1beta1.KKCluster{Spec: capkkinfrav1beta1.KKClusterSpec{
			InventoryHosts: []capkkinfrav1beta1.InventoryHost{{
				Name: "node", Connector: capkkinfrav1beta1.InventoryHostConnector{SecretRef: &ref},
			}},
		}}
		_, err := ConvertKKClusterToInventoryHost(cluster)
		require.ErrorContains(t, err, "connector.secretRef")
	}
}

func TestNormalizeHostTarget(t *testing.T) {
	for _, tt := range []struct {
		name, host, addr string
		port             int32
		want             string
		wantPort         int32
	}{
		{"IPv4", "unused", "10.0.0.1", 2022, "10.0.0.1", 2022},
		{"IPv6", "unused", "2001:0DB8:0:0:0:0:0:1", 0, "2001:db8::1", 22},
		{"loopback", "unused", "0:0:0:0:0:0:0:1", 22, "::1", 22},
		{"mapped IPv4", "unused", "::ffff:10.0.0.1", 0, "10.0.0.1", 22},
		{"DNS", "unused", "NODE.Example.COM.", 65535, "node.example.com", 65535},
		{"fallback", "Example.COM.", "", 0, "example.com", 22},
	} {
		t.Run(tt.name, func(t *testing.T) {
			addr, port, err := NormalizeHostTarget(tt.host, tt.addr, tt.port)
			require.NoError(t, err)
			require.Equal(t, tt.want, addr)
			require.Equal(t, tt.wantPort, port)
		})
	}
	for _, port := range []int32{-1, 65536} {
		_, _, err := NormalizeHostTarget("example.com", "", port)
		require.ErrorContains(t, err, "invalid SSH port")
	}
	for _, addr := range []string{"", ".", "bad host", "example.com:22", "2001:db8::bad::1"} {
		_, _, err := NormalizeHostTarget("", addr, 0)
		require.Error(t, err)
	}
}

func TestHostCheckDigest(t *testing.T) {
	input := HostCheckDigestInput{
		HostName: "host-a", Addr: "SSH.Example.COM.", User: "root", ConnectorType: "ssh",
		SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{Name: "ssh-credentials", PrivateKeyKey: "ssh-privatekey"},
		SecretUID: "uid-1", SecretResourceVersion: "33",
	}
	first := json.RawMessage(`{"retry":1,"keepalive":10,"nested":{"b":2,"a":1}}`)
	input.ConnectorOptions = map[string]any{"ssh": first, "password": "ignored-password", "private_key_content": "ignored-private-key"}
	want, err := ComputeHostCheckDigest(input)
	require.NoError(t, err)
	require.Len(t, want, 64)
	input.HostName, input.Addr, input.Port, input.User, input.ConnectorType = "host-b", "ssh.example.com", 22, "", ""
	input.ConnectorOptions = map[string]any{"ssh": json.RawMessage(`{"nested":{"a":1,"b":2},"keepalive":10,"retry":1}`)}
	got, err := ComputeHostCheckDigest(input)
	require.NoError(t, err)
	require.Equal(t, want, got)

	for _, tt := range []struct {
		name   string
		mutate func(*HostCheckDigestInput)
	}{
		{"target", func(in *HostCheckDigestInput) { in.Addr = "other.example.com" }},
		{"port", func(in *HostCheckDigestInput) { in.Port++ }},
		{"user", func(in *HostCheckDigestInput) { in.User = "ubuntu" }},
		{"connector type", func(in *HostCheckDigestInput) { in.ConnectorType = "local" }},
		{"connector option", func(in *HostCheckDigestInput) { in.ConnectorOptions = map[string]any{"timeout": 4} }},
		{"private key path", func(in *HostCheckDigestInput) { in.PrivateKeyPath = "/keys/new" }},
		{"secret name", func(in *HostCheckDigestInput) { in.SecretRef.Name = "different-secret" }},
		{"secret key", func(in *HostCheckDigestInput) { in.SecretRef.PasswordKey = "password" }},
		{"secret replacement", func(in *HostCheckDigestInput) { in.SecretUID = "uid-2" }},
		{"secret rotation", func(in *HostCheckDigestInput) { in.SecretResourceVersion = "34" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changed := input
			changed.SecretRef = input.SecretRef.DeepCopy()
			tt.mutate(&changed)
			got, err := ComputeHostCheckDigest(changed)
			require.NoError(t, err)
			require.NotEqual(t, want, got)
		})
	}

	input.ConnectorOptions = map[string]any{"invalid": make(chan int)}
	_, err = ComputeHostCheckDigest(input)
	require.ErrorContains(t, err, "encode digest configuration")
}

func TestComponentConfigDigest(t *testing.T) {
	a := map[string]any{
		"values":    "replicas: 3\nimage:\n  repository: private/calico\n  tag: v3.29.0\n",
		"manifests": "---\nkind: ConfigMap\ndata: {a: one, b: two}\n---\nkind: Secret\ndata: {arbitrary: AAAA}\n",
		"task_id":   "first", "credentials": map[string]string{"secret": "first"},
	}
	b := map[string]any{
		"values":    "image: {tag: v3.29.0, repository: private/calico}\nreplicas: 3\n",
		"manifests": "data: {b: two, a: one}\nkind: ConfigMap\n---\nkind: Secret\ndata: {arbitrary: BBBB}\n",
		"taskID":    "second", "workcluster_kubeconfig": "/mounted/second",
	}
	want, err := ComputeComponentConfigDigest("calico", "3.29.0", a)
	require.NoError(t, err)
	got, err := ComputeComponentConfigDigest("calico", "3.29.0", b)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Contains(t, a, "credentials")

	got, err = ComputeComponentConfigDigest("calico", "3.29.1", b)
	require.NoError(t, err)
	require.NotEqual(t, want, got)
	got, err = ComputeComponentConfigDigest("another-component", "3.29.0", b)
	require.NoError(t, err)
	require.NotEqual(t, want, got)
	b["values"] = "image: {tag: v3.29.0, repository: private/calico}\nreplicas: 5\n"
	got, err = ComputeComponentConfigDigest("calico", "3.29.0", b)
	require.NoError(t, err)
	require.NotEqual(t, want, got)
}
