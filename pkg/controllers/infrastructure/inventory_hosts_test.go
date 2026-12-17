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

package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

func TestInventoryHostsEqual(t *testing.T) {
	const (
		connectorOrdered = `{"connector":{"type":"ssh","host":"172.30.0.11","user":"k8s","password":"secret"},"internal_ipv4":"172.30.0.11"}`
		keysReordered    = "{\n  \"connector\": {\n    \"host\": \"172.30.0.11\",\n    \"password\": \"secret\",\n    \"type\": \"ssh\",\n    \"user\": \"k8s\"\n  },\n  \"internal_ipv4\": \"172.30.0.11\"\n}"
		passwordChanged  = `{"connector":{"host":"172.30.0.11","password":"changed","type":"ssh","user":"k8s"},"internal_ipv4":"172.30.0.11"}`
	)

	testcases := []struct {
		name string
		a    kkcorev1.InventoryHost
		b    kkcorev1.InventoryHost
		want bool
	}{
		{
			name: "identical raw JSON",
			a:    kkcorev1.InventoryHost{"node1": {Raw: []byte(connectorOrdered)}},
			b:    kkcorev1.InventoryHost{"node1": {Raw: []byte(connectorOrdered)}},
			want: true,
		},
		{
			name: "equivalent JSON with reordered keys and whitespace",
			a:    kkcorev1.InventoryHost{"node1": {Raw: []byte(connectorOrdered)}},
			b:    kkcorev1.InventoryHost{"node1": {Raw: []byte(keysReordered)}},
			want: true,
		},
		{
			name: "changed connector password",
			a:    kkcorev1.InventoryHost{"node1": {Raw: []byte(connectorOrdered)}},
			b:    kkcorev1.InventoryHost{"node1": {Raw: []byte(passwordChanged)}},
			want: false,
		},
		{
			name: "different value type",
			a:    kkcorev1.InventoryHost{"node1": {Raw: []byte(`{"retries":1}`)}},
			b:    kkcorev1.InventoryHost{"node1": {Raw: []byte(`{"retries":"1"}`)}},
			want: false,
		},
		{
			name: "host added",
			a:    kkcorev1.InventoryHost{"node1": {Raw: []byte(connectorOrdered)}},
			b: kkcorev1.InventoryHost{
				"node1": {Raw: []byte(connectorOrdered)},
				"node2": {Raw: []byte(`{}`)},
			},
			want: false,
		},
		{
			name: "host renamed",
			a:    kkcorev1.InventoryHost{"node1": {Raw: []byte(connectorOrdered)}},
			b:    kkcorev1.InventoryHost{"node2": {Raw: []byte(connectorOrdered)}},
			want: false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, inventoryHostsEqual(tc.a, tc.b))
		})
	}
}

func TestReconcileNormalSkipsSemanticallyEqualInventoryHosts(t *testing.T) {
	cluster := newInventoryTestKKCluster("secret")
	want, err := converter.ConvertKKClusterToInventoryHost(cluster)
	require.NoError(t, err)

	// The API server serializes the connector object with sorted keys, while
	// the converter keeps struct field order. The raw bytes differ although the
	// configuration is unchanged.
	hosts := apiNormalizedInventoryHosts(t, want)
	require.False(t, reflect.DeepEqual(hosts, want), "test setup must reproduce differing raw JSON bytes")

	scope := newInventoryTestScope(cluster, hosts)
	require.NoError(t, (&KKClusterReconciler{}).reconcileNormal(context.Background(), scope))

	assert.Equal(t, "existing-host-check", scope.Inventory.Annotations[kkcorev1.HostCheckPlaybookAnnotation])
	assert.Equal(t, kkcorev1.InventoryPhaseSucceeded, scope.Inventory.Status.Phase)
	assert.True(t, scope.Inventory.Status.Ready)
	assert.True(t, reflect.DeepEqual(hosts, scope.Inventory.Spec.Hosts), "inventory hosts should not be rewritten")
}

func TestReconcileNormalResetsChangedInventoryHosts(t *testing.T) {
	cluster := newInventoryTestKKCluster("secret")
	oldHosts, err := converter.ConvertKKClusterToInventoryHost(cluster)
	require.NoError(t, err)

	scope := newInventoryTestScope(cluster, apiNormalizedInventoryHosts(t, oldHosts))
	cluster.Spec.InventoryHosts[0].Connector.Password = "changed"

	require.NoError(t, (&KKClusterReconciler{}).reconcileNormal(context.Background(), scope))

	newHosts, err := converter.ConvertKKClusterToInventoryHost(cluster)
	require.NoError(t, err)
	assert.True(t, inventoryHostsEqual(scope.Inventory.Spec.Hosts, newHosts))
	assert.Empty(t, scope.Inventory.Annotations[kkcorev1.HostCheckPlaybookAnnotation])
	assert.Equal(t, kkcorev1.InventoryPhasePending, scope.Inventory.Status.Phase)
	assert.False(t, scope.Inventory.Status.Ready)
}

func newInventoryTestKKCluster(password string) *capkkinfrav1beta1.KKCluster {
	return &capkkinfrav1beta1.KKCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "capkk-workload",
			Namespace: "default",
		},
		Spec: capkkinfrav1beta1.KKClusterSpec{
			InventoryHosts: []capkkinfrav1beta1.InventoryHost{
				{
					Name: "k8s-worker1",
					Connector: capkkinfrav1beta1.InventoryHostConnector{
						Type:     "ssh",
						Host:     "172.30.0.11",
						User:     "k8s",
						Password: password,
					},
					Vars: runtime.RawExtension{Raw: []byte(`{"internal_ipv4":"172.30.0.11"}`)},
				},
			},
		},
	}
}

// apiNormalizedInventoryHosts sends hosts through a generic JSON map, matching
// how a custom resource is normalized by the API server: object keys are
// reordered even though the decoded configuration stays the same.
func apiNormalizedInventoryHosts(t *testing.T, hosts kkcorev1.InventoryHost) kkcorev1.InventoryHost {
	t.Helper()

	data, err := json.Marshal(kkcorev1.Inventory{Spec: kkcorev1.InventorySpec{Hosts: hosts}})
	require.NoError(t, err)

	var object map[string]any
	require.NoError(t, json.Unmarshal(data, &object))
	data, err = json.Marshal(object)
	require.NoError(t, err)

	var inventory kkcorev1.Inventory
	require.NoError(t, json.Unmarshal(data, &inventory))

	return inventory.Spec.Hosts
}

func newInventoryTestScope(cluster *capkkinfrav1beta1.KKCluster, hosts kkcorev1.InventoryHost) *clusterScope {
	return &clusterScope{
		KKCluster: cluster,
		Inventory: &kkcorev1.Inventory{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "capkk-workload",
				Namespace: "default",
				Annotations: map[string]string{
					kkcorev1.HostCheckPlaybookAnnotation: "existing-host-check",
				},
			},
			Spec: kkcorev1.InventorySpec{
				Hosts: hosts,
			},
			Status: kkcorev1.InventoryStatus{
				Ready: true,
				Phase: kkcorev1.InventoryPhaseSucceeded,
			},
		},
	}
}

func TestInventoryDuplicateNormalizedTargets(t *testing.T) {
	f := newInventoryFixture("a", "dns-a", "dns-b", "ipv6-a", "ipv6-b", "other-port", "same-name")
	f.machine("pending")
	for name, raw := range map[string]string{
		"dns-a":      `{"connector":{"host":"Node.Example.","user":"root"}}`,
		"dns-b":      `{"connector":{"host":"node.example","user":"ubuntu","port":22}}`,
		"ipv6-a":     `{"connector":{"host":"2001:0db8:0:0::10","user":"ubuntu"}}`,
		"ipv6-b":     `{"connector":{"host":"[2001:db8::10]","port":22}}`,
		"other-port": `{"connector":{"host":"node.example","port":2222}}`,
	} {
		f.inv.Spec.Hosts[name] = runtime.RawExtension{Raw: []byte(raw)}
	}
	f.infra.Spec.InventoryHosts = []capkkinfrav1beta1.InventoryHost{{Name: "same-name"}, {Name: "same-name"}}
	f.infra.Spec.Tolerate = true
	r := &InventoryReconciler{Client: inventoryClient(interceptor.Funcs{}, f.objects...)}
	seedHostChecks(t, r, f, "other-port")
	runInventory(t, r, f)
	inv := loadInventory(t, r.Client, f)
	for _, pair := range [][2]string{{"dns-a", "dns-b"}, {"ipv6-a", "ipv6-b"}} {
		for _, name := range pair {
			status := testInventoryStatus(inv).Hosts[name]
			assert.Equal(t, "DuplicateTarget", status.FailureReason)
			assert.Contains(t, status.FailureMessage, pair[0])
			assert.Contains(t, status.FailureMessage, pair[1])
			assert.False(t, status.Reachable)
		}
	}
	assert.Equal(t, "node.example", testInventoryStatus(inv).Hosts["dns-a"].TargetAddress)
	assert.Equal(t, "2001:db8::10", testInventoryStatus(inv).Hosts["ipv6-a"].TargetAddress)
	assert.Equal(t, "DuplicateHostName", testInventoryStatus(inv).Hosts["same-name"].FailureReason)
	require.Len(t, testInventorySpec(inv).Bindings, 1)
	assert.EqualValues(t, 2222, testInventorySpec(inv).Bindings["other-port"].EffectivePort)
	assert.Empty(t, inventoryPlaybooks(t, r.Client, "a"))
}

func TestInventoryDigestInvalidatesOnlyChangedHost(t *testing.T) {
	inventoryExecutorConfig(t)
	f := newInventoryFixture("a", "alpha", "beta")
	f.inv.Spec.Hosts["alpha"] = runtime.RawExtension{Raw: []byte(`{"connector":{"user":"root","host":"alpha.example","option":{"b":2,"a":1}}}`)}
	f.infra.Spec.InventoryHosts = []capkkinfrav1beta1.InventoryHost{{
		Name: "alpha", Connector: capkkinfrav1beta1.InventoryHostConnector{
			SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{Name: "creds", PrivateKeyKey: "identity"},
		},
	}}
	binding := f.binding(f.machine("claimed"), "alpha", capkkinfrav1beta1.InventoryHostBindingReserved)
	secret := &corev1.Secret{ObjectMeta: inventoryMetadata("a", "creds"), Data: map[string][]byte{"identity": []byte("test-data")}}
	f.objects = append(f.objects, secret)
	c := inventoryClient(interceptor.Funcs{}, f.objects...)
	r := &InventoryReconciler{Client: c}

	rewrite := func(raw string) {
		t.Helper()
		inv := loadInventory(t, c, f)
		inv.Spec.Hosts["alpha"] = runtime.RawExtension{Raw: []byte(raw)}
		require.NoError(t, c.Update(t.Context(), inv))
	}
	verifyChange := func(before capkkinfrav1beta1.InventoryHostCheckStatus, expectChange bool) capkkinfrav1beta1.InventoryHostCheckStatus {
		t.Helper()
		runInventory(t, r, f)
		inv := loadInventory(t, c, f)
		alpha := testInventoryStatus(inv).Hosts["alpha"]
		if expectChange {
			assert.NotEqual(t, before.ConfigDigest, alpha.ConfigDigest)
			assert.False(t, alpha.Reachable)
			assert.Nil(t, alpha.CheckedAt)
		} else {
			assert.Equal(t, before, alpha)
		}
		assert.Equal(t, binding.BindingID, testInventorySpec(inv).Bindings["alpha"].BindingID)
		assert.Equal(t, binding.ProviderID, testInventorySpec(inv).Bindings["alpha"].ProviderID)
		return alpha
	}

	seedHostChecks(t, r, f, "alpha", "beta")
	status := testInventoryStatus(loadInventory(t, c, f)).Hosts
	rewrite(`{"connector":{"option":{"a":1,"b":2},"host":"alpha.example","user":"root"}}`)
	verifyChange(status["alpha"], false)
	assert.Empty(t, inventoryPlaybooks(t, c, "a"))

	rewrite(`{"connector":{"option":{"a":1,"b":2},"host":"alpha.example","user":"ubuntu"}}`)
	user := verifyChange(status["alpha"], true)
	pbs := inventoryPlaybooks(t, c, "a")
	require.Len(t, pbs, 1)
	assert.Equal(t, user.ConfigDigest, testPlaybookMetadata(&pbs[0]).InputDigest)
	assert.Contains(t, string(pbs[0].Spec.Config.Spec.Raw), "/capkk/ssh/creds/identity")
	assert.NotContains(t, string(pbs[0].Spec.Config.Spec.Raw), "test-data")

	current := &corev1.Secret{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(secret), current))
	current.Data["identity"] = []byte("rotated")
	require.NoError(t, c.Update(t.Context(), current))
	assert.Equal(t, []ctrl.Request{{NamespacedName: client.ObjectKeyFromObject(f.inv)}}, r.objectToInventoryMapFunc(t.Context(), current))
	rotation := verifyChange(user, true)

	require.NoError(t, c.Delete(t.Context(), current))
	replacement := secret.DeepCopy()
	replacement.UID = "recreated-creds"
	replacement.ResourceVersion = ""
	require.NoError(t, c.Create(t.Context(), replacement))
	verifyChange(rotation, true)
	assert.Equal(t, status["beta"], testInventoryStatus(loadInventory(t, c, f)).Hosts["beta"])
}

func TestInventoryToleratesPartialHostCheckFailure(t *testing.T) {
	for _, tolerate := range []bool{false, true} {
		t.Run(fmt.Sprint(tolerate), func(t *testing.T) {
			inventoryExecutorConfig(t)
			f := newInventoryFixture("a", "checked", "failed", "pending")
			req := f.machine("machine")
			f.infra.Spec.Tolerate = tolerate
			c := inventoryClient(interceptor.Funcs{}, f.objects...)
			r := &InventoryReconciler{Client: c}
			seedHostChecks(t, r, f, "checked", "failed")
			inv := loadInventory(t, c, f)
			failed := testInventoryStatus(inv).Hosts["failed"]
			failed.Reachable, failed.FailureReason = false, "HostCheckFailed"
			{
				state := testInventoryStatus(inv)
				state.Hosts["failed"] = failed
				setTestInventoryStatus(inv, state)
			}
			require.NoError(t, c.Update(t.Context(), inv))
			runInventory(t, r, f)
			inv = loadInventory(t, c, f)
			if tolerate {
				require.Len(t, testInventorySpec(inv).Bindings, 1)
				assert.Equal(t, req.infra.UID, testInventorySpec(inv).Bindings["checked"].KKMachineUID)
			} else {
				assert.Empty(t, testInventorySpec(inv).Bindings)
				assert.Equal(t, "HostCheckFailed", testInventoryStatus(inv).BlockedReason)
			}
			assert.Equal(t, "HostCheckFailed", testInventoryStatus(inv).Hosts["failed"].FailureReason)
			assert.False(t, testInventoryStatus(inv).Hosts["pending"].Reachable)
		})
	}
}
