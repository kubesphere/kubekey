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
	"encoding/json"
	"reflect"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// inventoryHostsEqual reports whether both host maps contain the same host
// names and semantically equal JSON values. Comparing runtime.RawExtension
// values with reflect.DeepEqual also compares raw JSON bytes, which change when
// the API server reorders object keys. The configuration is still unchanged,
// so treating those byte differences as a change would reset the Inventory and
// recreate the host-check Playbook indefinitely.
func inventoryHostsEqual(a, b kkcorev1.InventoryHost) bool {
	if len(a) != len(b) {
		return false
	}

	for name, aHost := range a {
		bHost, ok := b[name]
		if !ok || !rawExtensionEqual(aHost, bHost) {
			return false
		}
	}

	return true
}

func rawExtensionEqual(a, b runtime.RawExtension) bool {
	aValue, err := rawExtensionValue(a)
	if err != nil {
		return false
	}
	bValue, err := rawExtensionValue(b)
	if err != nil {
		return false
	}

	return reflect.DeepEqual(aValue, bValue)
}

func rawExtensionValue(ext runtime.RawExtension) (any, error) {
	raw := ext.Raw
	if len(raw) == 0 {
		if ext.Object == nil {
			return nil, nil
		}

		var err error
		if raw, err = json.Marshal(ext.Object); err != nil {
			return nil, err
		}
	}

	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}

	return value, nil
}
