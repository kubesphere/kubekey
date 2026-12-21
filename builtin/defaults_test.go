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

package builtin_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/kubesphere/kubekey/v4/builtin"
)

func TestMinorVersionKey(t *testing.T) {
	for input, want := range map[string]string{
		"v1.9.0":              "v1.9",
		"v1.23.15":            "v1.23",
		"v1.37.0":             "v1.37",
		"v1.37.0-rc.1+custom": "v1.37",
		"v2.100.7":            "v2.100",
	} {
		t.Run(input, func(t *testing.T) {
			key, err := builtin.MinorVersionKey(input)
			require.NoError(t, err)
			require.Equal(t, want, key)
		})
	}
}

func TestRenderDefaultConfig(t *testing.T) {
	for version, helm := range map[string]string{"v1.23.15": "v3.8.2", "v1.37.0": "v3.18.5", "v1.37.0-rc.1+custom": "v3.18.5"} {
		t.Run(version, func(t *testing.T) {
			data, err := builtin.RenderDefaultConfig(version)
			require.NoError(t, err)
			var cfg struct {
				Kind string
				Spec struct {
					Kubernetes struct {
						Version string `json:"kube_version"`
						Helm    string `json:"helm_version"`
					}
				}
			}
			require.NoError(t, yaml.Unmarshal(data, &cfg))
			require.Equal(t, "Config", cfg.Kind)
			require.Equal(t, version, cfg.Spec.Kubernetes.Version)
			require.Equal(t, helm, cfg.Spec.Kubernetes.Helm)
		})
	}

	for _, version := range []string{"", "v1", "abc", "v1.37", "v1.37.patch", "v1.037.0"} {
		t.Run("malformed="+version, func(t *testing.T) {
			_, err := builtin.MinorVersionKey(version)
			require.ErrorContains(t, err, "invalid Kubernetes version")
			_, err = builtin.RenderDefaultConfig(version)
			require.ErrorContains(t, err, "invalid Kubernetes version")
		})
	}

	for _, version := range []string{"v1.9.0", "v1.10.0"} {
		t.Run("unsupported="+version, func(t *testing.T) {
			_, err := builtin.RenderDefaultConfig(version)
			require.ErrorContains(t, err, "unsupported Kubernetes version")
			require.ErrorContains(t, err, version)
		})
	}
}
