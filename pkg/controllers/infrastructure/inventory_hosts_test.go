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
	"reflect"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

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
