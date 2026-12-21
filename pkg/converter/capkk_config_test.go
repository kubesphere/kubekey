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
	"os"
	"path/filepath"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

func nodeConfigInput() CAPKKConfigInput {
	return CAPKKConfigInput{
		KubeVersion:  "v1.30.5",
		NodeName:     "node1",
		ClusterName:  "demo",
		EndpointType: capkkinfrav1beta1.ControlPlaneEndpointTypeVIP,
		EndpointHost: "192.0.2.10",
		EndpointPort: 7443,
		CRISocket:    containerdRunSocket,
	}
}

func TestConvertCAPKKConfigLegacyMappings(t *testing.T) {
	in := nodeConfigInput()
	in.Overrides = map[string]any{
		"kube_version": in.KubeVersion, "helm_version": "v3.15.3",
		"docker_version": "24.0.6", "crictl_version": "v1.30.1",
		"containerd_version": "v1.7.24", "runc_version": "v1.1.15",
		"cridockerd_version": "v0.3.15", "dockercompose_version": "v2.28.1",
		"etcd_version": "v3.5.17", "calico_version": "v3.29.1",
		"cni_plugins_version": "v1.5.1", "cilium_version": "1.16.1",
		"flannel_version": "v0.25.5", "fannel_version": "v0.25.5",
		"nfs_provisioner_version": "4.0.17",
		"image_registry":          map[string]any{"type": "harbor"},
		"cri":                     map[string]any{"docker_version": "24.0.6"},
		"sc": map[string]any{
			"local": map[string]any{"enabled": true, "default": false, "path": "/disks/local"},
			"nfs":   map[string]any{"enabled": true, "default": true, "server": "nfs.demo", "path": "/exports/demo"},
		},
		"cluster_network": map[string]any{
			"pods":     map[string]any{"cidrBlocks": []string{"fd00:10::/64", "10.244.0.0/16"}},
			"services": map[string]any{"cidrBlocks": []string{"fd00:20::/112", "10.96.0.0/12"}},
		},
		"binary_dir": "/capkk/kubekey",
	}
	got, err := ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	for path, want := range map[string]any{
		"kubernetes.kube_version": "v1.30.5", "kubernetes.helm_version": "v3.15.3",
		"cri.docker_version": "24.0.6", "cri.crictl_version": "v1.30.1",
		"cri.containerd_version": "v1.7.24", "cri.runc_version": "v1.1.15", "cri.cridockerd_version": "v0.3.15",
		"image_registry.dockercompose_version": "v2.28.1", "etcd.etcd_version": "v3.5.17",
		"cni.calico_version": "v3.29.1", "cni.cni_plugins_version": "v1.5.1",
		"cni.cilium_version": "1.16.1", "cni.flannel_version": "v0.25.5",
		"storage_class.nfs_provisioner_version": "4.0.17",
		"storage_class.local.enabled":           true, "storage_class.local.default": false, "storage_class.local.path": "/disks/local",
		"storage_class.nfs.enabled": true, "storage_class.nfs.default": true, "storage_class.nfs.server": "nfs.demo", "storage_class.nfs.path": "/exports/demo",
		"cni.pod_cidr": "fd00:10::/64,10.244.0.0/16", "cni.service_cidr": "fd00:20::/112,10.96.0.0/12",
		"kubernetes.sandbox_image.tag": "3.9", "storage_class.localpv_provisioner_version": "4.4.0",
		"binary_dir": "/capkk/kubekey", "cri.cri_socket": containerdRunSocket,
	} {
		require.Equal(t, want, configValue(got.Config, path), path)
	}
	for _, path := range []string{"docker_version", "flannel_version", "fannel_version", "sc", "cluster_network"} {
		require.NotContains(t, got.Config, path)
	}
	require.Contains(t, got.Migrations, CAPKKConfigMigration{
		From: "docker_version", To: "cri.docker_version", Value: "24.0.6",
	})
	require.NotEmpty(t, in.Overrides["sc"])
	require.Equal(t, "24.0.6", in.Overrides["docker_version"])
}

func TestCAPKKConfigConflicts(t *testing.T) {
	for _, tt := range []struct {
		name string
		cfg  map[string]any
		a, b string
	}{
		{"old and new version", map[string]any{"docker_version": "24.0.6", "cri": map[string]any{"docker_version": "25.0.0"}}, "docker_version", "cri.docker_version"},
		{"flannel aliases", map[string]any{"flannel_version": "v0.25.2", "fannel_version": "v0.26.0"}, "flannel_version", "fannel_version"},
		{"flannel alias and canonical", map[string]any{"fannel_version": "v0.26.0", "cni": map[string]any{"flannel_version": "v0.27.0"}}, "fannel_version", "cni.flannel_version"},
		{"storage", map[string]any{"sc": map[string]any{"local": map[string]any{"default": true}}, "storage_class": map[string]any{"local": map[string]any{"default": false}}}, "sc.local.default", "storage_class.local.default"},
		{"network", map[string]any{
			"cluster_network": map[string]any{"service": map[string]any{"cidrBlocks": []string{"10.95.0.0/16"}}},
			"cni":             map[string]any{"service_cidr": "10.96.0.0/16"},
		}, "cluster_network.service.cidrBlocks", "cni.service_cidr"},
		{"machine version", map[string]any{"kube_version": "v1.29.0"}, "Machine kube_version", "kubernetes.kube_version"},
		{"bound node", map[string]any{"node_name": "other"}, "node_name", "bound node_name"},
		{"provider ID", map[string]any{"providerID": "kk://demo/other"}, "providerID", "bound providerID"},
		{"cluster name", map[string]any{"kubernetes": map[string]any{"cluster_name": "other"}}, "kubernetes.cluster_name", "Cluster cluster_name"},
		{"kubelet binding", map[string]any{"kubernetes": map[string]any{"kubelet": map[string]any{"extra_args": map[string]any{"provider-id": "kk://demo/other"}}}}, "kubernetes.kubelet.extra_args.provider-id", "bound providerID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := nodeConfigInput()
			in.Overrides = tt.cfg
			_, err := ConvertAndMergeCAPKKConfig(in)
			require.ErrorContains(t, err, "InvalidConfiguration")
			require.ErrorContains(t, err, tt.a)
			require.ErrorContains(t, err, tt.b)
		})
	}
}

func TestCAPKKConfigToolsAndAliases(t *testing.T) {
	in := nodeConfigInput()
	in.Overrides = map[string]any{"fannel_version": "v0.26.0", "ciliumcli_version": ""}
	got, err := ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	require.Equal(t, "v0.26.0", configValue(got.Config, "cni.flannel_version"))
	require.NotContains(t, got.Config, "fannel_version")

	for _, tt := range []struct {
		name, want string
		cfg        map[string]any
	}{
		{"standalone Compose", "image_registry.type", map[string]any{"dockercompose_version": "v2.28.1"}},
		{"disabled registry", "image_registry.dockercompose_version", map[string]any{"image_registry": map[string]any{"type": "disabled", "dockercompose_version": "v2.28.1"}}},
		{"unsupported registry", "image_registry.type", map[string]any{"image_registry": map[string]any{"type": "other"}, "dockercompose_version": "v2.28.1"}},
		{"Cilium CLI", "ciliumcli_version", map[string]any{"ciliumcli_version": "v0.16.9", "cilium_version": "1.16.1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in.Overrides = tt.cfg
			_, err := ConvertAndMergeCAPKKConfig(in)
			require.ErrorContains(t, err, "InvalidConfiguration")
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestCAPKKConfigLocalStorageImages(t *testing.T) {
	in := nodeConfigInput()
	local := map[string]any{
		"path": "/disks/local", "default": true,
		"provisioner_image": map[string]any{"registry": "registry.example:5000/private", "repository": "openebs/provisioner-localpv", "tag": "3.3.0"},
		"linux_utils_image": map[string]any{"registry": "second.example", "repository": "support/linux-utils", "tag": "custom-2"},
	}
	in.Overrides = map[string]any{"sc": map[string]any{"local": local}, "storage_class": map[string]any{
		"local": map[string]any{"values": "localpv:\n  image:\n    pullPolicy: Always\n    tag: 3.3.0\n"},
	}}
	got, err := ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)

	values := map[string]any{}
	require.NoError(t, yaml.Unmarshal([]byte(configValue(got.Config, "storage_class.local.values").(string)), &values))
	for _, tt := range []struct{ path, want string }{
		{"localpv.image", "registry.example:5000/private/openebs/provisioner-localpv:3.3.0"},
		{"helperPod.image", "second.example/support/linux-utils:custom-2"},
	} {
		image := configValue(values, tt.path).(map[string]any)
		rendered := image["registry"].(string) + "/" + image["repository"].(string) + ":" + image["tag"].(string)
		require.Equal(t, tt.want, rendered)
	}
	require.Equal(t, "Always", configValue(values, "localpv.image.pullPolicy"))
	require.Equal(t, "local", configValue(values, "hostpathClass.name"))
	require.Equal(t, "/disks/local", configValue(got.Config, "storage_class.local.path"))
	require.Equal(t, true, configValue(got.Config, "storage_class.local.default"))

	in.LocalStorageOwnershipConflict = "StorageClass/local and Deployment/openebs-localpv-provisioner"
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "manual ownership migration")
	require.ErrorContains(t, err, "StorageClass/local")
	in.LocalStorageOwnershipConflict = ""

	local["linux_utils_image"] = map[string]any{"repository": "private/linux-utils", "digest": "sha256:1"}
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "sc.local.linux_utils_image")
	local["linux_utils_image"] = map[string]any{"registry": "second.example", "repository": "support/linux-utils", "tag": 3}
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "sc.local.linux_utils_image.tag")
	local["linux_utils_image"] = map[string]any{"registry": "second.example", "repository": "support/linux-utils", "tag": "custom-2"}
	require.NoError(t, unstructured.SetNestedField(in.Overrides, "localpv:\n  image:\n    tag: latest\n", "storage_class", "local", "values"))
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "sc.local.provisioner_image.tag")
	require.ErrorContains(t, err, "storage_class.local.values.localpv.image.tag")
}

func TestCAPKKManagedConfig(t *testing.T) {
	for _, tt := range []struct {
		name, host, typ string
	}{
		{"IPv4 VIP", "192.0.2.11", "kube-vip"},
		{"IPv6 VIP", "2001:db8::11", "kube-vip"},
		{"DNS", "api.demo.test", "dns"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := nodeConfigInput()
			in.EndpointHost = tt.host
			if tt.typ == "dns" {
				in.EndpointType = capkkinfrav1beta1.ControlPlaneEndpointTypeDNS
			}
			in.Roles = []string{"control-plane", "worker"}
			in.PodCIDRs = []string{"10.244.0.0/16", "fd00:10::/64"}
			in.ServiceCIDRs = []string{"10.96.0.0/12", "fd00:20::/112"}
			in.Overrides = map[string]any{
				"work_dir": "/override", "node_name": in.NodeName, "providerID": "kk://demo/node1",
				"kubernetes": map[string]any{
					"roles": []string{"worker"}, "cluster_name": in.ClusterName,
					"kubelet": map[string]any{"extra_args": map[string]any{
						"provider-id": "kk://demo/node1", "hostname-override": in.NodeName, "max-pods": "120",
					}},
					"control_plane_endpoint": map[string]any{"port": 6443},
				},
			}
			got, err := ConvertAndMergeCAPKKConfig(in)
			require.NoError(t, err)
			for path, value := range map[string]any{
				"work_dir": "/kubekey/", "node_name": in.NodeName, "provider_id": "kk://demo/node1",
				"kubernetes.cluster_name": "demo", "kubernetes.roles": []any{"control-plane", "worker"},
				"kubernetes.kubelet.extra_args.max-pods": "120",
				"kubernetes.control_plane_endpoint.type": tt.typ, "kubernetes.control_plane_endpoint.host": tt.host,
				"kubernetes.control_plane_endpoint.port": int64(7443),
				"cni.pod_cidr":                           "10.244.0.0/16,fd00:10::/64", "cni.service_cidr": "10.96.0.0/12,fd00:20::/112",
			} {
				require.Equal(t, value, configValue(got.Config, path), path)
			}
			require.Nil(t, configValue(got.Config, "providerID"))
			require.Nil(t, configValue(got.Config, "kubernetes.kubelet.extra_args.provider-id"))
			require.Nil(t, configValue(got.Config, "kubernetes.kubelet.extra_args.hostname-override"))
			if tt.typ == "dns" {
				require.Nil(t, configValue(got.Config, "kubernetes.control_plane_endpoint.kube_vip"))
			} else {
				for path, value := range map[string]string{"address": tt.host, "env.port": "7443", "env.lb_port": "7443", "image.tag": "v0.7.2"} {
					require.Equal(t, value, configValue(got.Config, "kubernetes.control_plane_endpoint.kube_vip."+path))
				}
				if tt.name == "IPv6 VIP" {
					// The shared kube-vip role defaults derive vip_cidr from address.
					require.Nil(t, configValue(got.Config, "kubernetes.control_plane_endpoint.kube_vip.env.vip_cidr"))
				}
			}
		})
	}
}

func TestCAPKKCRISocket(t *testing.T) {
	for _, tt := range []struct {
		name, version, manager, socket string
		wantError                      bool
	}{
		{"containerd var run", "v1.30.5", "containerd", containerdSocket, false},
		{"containerd run", "v1.30.5", "containerd", containerdRunSocket, false},
		{"containerd mismatch", "v1.30.5", "containerd", criDockerdSocket, true},
		{"containerd absent", "v1.30.5", "containerd", "", false},
		{"docker modern", "v1.24.0", "docker", criDockerdSocket, false},
		{"docker prerelease", "v1.24.0-rc.1", "docker", dockerShimSocket, false},
		{"docker modern mismatch", "v1.24.0", "docker", dockerShimSocket, true},
		{"docker older", "v1.23.17", "docker", dockerShimSocket, false},
		{"docker older implied", "v1.23.17", "docker", "", false},
		{"docker older mismatch", "v1.23.17", "docker", criDockerdSocket, true},
		{"invalid CRI", "v1.30.5", "invalid", containerdSocket, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := nodeConfigInput()
			in.KubeVersion, in.CRISocket = tt.version, tt.socket
			in.Overrides = map[string]any{"cri": map[string]any{"container_manager": tt.manager}}
			got, err := ConvertAndMergeCAPKKConfig(in)
			if tt.wantError {
				require.ErrorContains(t, err, "InvalidConfiguration")
				require.ErrorContains(t, err, "cri.container_manager")
				require.ErrorContains(t, err, "nodeRegistration.criSocket")
				return
			}
			require.NoError(t, err)
			if tt.socket == "" {
				require.Nil(t, configValue(got.Config, "cri.cri_socket"))
				return
			}
			require.Equal(t, tt.socket, configValue(got.Config, "cri.cri_socket"))
		})
	}
	in := nodeConfigInput()
	in.Overrides = map[string]any{"cri": map[string]any{"cri_socket": criDockerdSocket}}
	_, err := ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "cri.cri_socket")
	require.ErrorContains(t, err, "nodeRegistration.criSocket")
	require.NoError(t, unstructured.SetNestedField(in.Overrides, containerdSocket, "cri", "cri_socket"))
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
}

func TestCAPKKConfigVersionWithoutBuiltInDefaults(t *testing.T) {
	in := nodeConfigInput()
	in.KubeVersion = "v1.99.2"
	_, err := ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "InvalidConfiguration")
	require.ErrorContains(t, err, "no built-in defaults for Kubernetes v1.99.2")
	require.ErrorContains(t, err, "cri.container_manager")

	in.Overrides = map[string]any{
		"kubernetes": map[string]any{"helm_version": "v3.14.0", "sandbox_image": map[string]any{"tag": "3.9"},
			"control_plane_endpoint": map[string]any{"kube_vip": map[string]any{"image": map[string]any{"tag": "v0.7.2"}}}},
		"cri": map[string]any{"container_manager": "containerd", "crictl_version": "v1.30.0", "runc_version": "v1.2.0"},
		"cni": map[string]any{"type": "flannel", "cni_plugins_version": "v1.6.0", "flannel_version": "v0.26.0"},
	}
	in.PodCIDRs, in.ServiceCIDRs = []string{"10.244.0.0/16"}, []string{"10.96.0.0/12"}
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "cri.containerd_version")
	require.NoError(t, unstructured.SetNestedField(in.Overrides, "v1.7.24", "cri", "containerd_version"))
	got, err := ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	require.Equal(t, in.KubeVersion, configValue(got.Config, "kubernetes.kube_version"))
	require.Equal(t, "v0.26.0", configValue(got.Config, "cni.flannel_version"))

	in.KubeVersion = "unknown"
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "Machine kube_version")
}

func TestCAPKKConfigMountedDefaults(t *testing.T) {
	dir, explicitDir := t.TempDir(), t.TempDir()
	runtimeConfig := filepath.Join(dir, "runtime.yaml")
	t.Setenv("CAPKK_CONFIG_FILE", runtimeConfig)
	require.NoError(t, os.WriteFile(runtimeConfig, []byte("defaultsDir: "+dir+"\nworkDir: /mounted/work\n"), 0o600))

	in := nodeConfigInput()
	got, err := ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	require.NotEmpty(t, configValue(got.Config, "kubernetes.helm_version"))
	require.Equal(t, "/mounted/work", configValue(got.Config, _const.Workdir))
	require.Nil(t, configValue(got.Config, "mounted_version"))

	const defaults = `apiVersion: kubekey.kubesphere.io/v1
kind: Config
spec:
  mounted_version: "{{ .kubernetes.kube_version }}"
  cri:
    container_manager: containerd
  kubernetes:
    helm_version: v3.15.5
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "defaults.yaml"), []byte(defaults+"  source: generic\n"), 0o600))
	got, err = ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	require.Equal(t, "generic", configValue(got.Config, "source"))
	require.Equal(t, in.KubeVersion, configValue(got.Config, "mounted_version"))

	minor := filepath.Join(dir, "v1.30.yaml")
	require.NoError(t, os.WriteFile(minor, []byte(defaults+"  source: minor\n"), 0o600))
	got, err = ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	require.Equal(t, "minor", configValue(got.Config, "source"))
	require.Equal(t, "v3.15.5", configValue(got.Config, "kubernetes.helm_version"))

	explicit := in
	explicit.DefaultsDir = explicitDir
	explicit.WorkDir = "/explicit/work"
	explicit.Overrides = map[string]any{"helm_version": "v3.16.0"}
	require.NoError(t, os.WriteFile(filepath.Join(explicitDir, "defaults.yaml"), []byte(defaults+"  source: explicit\n"), 0o600))
	got, err = ConvertAndMergeCAPKKConfig(explicit)
	require.NoError(t, err)
	require.Equal(t, "explicit", configValue(got.Config, "source"))
	require.Equal(t, "v3.16.0", configValue(got.Config, "kubernetes.helm_version"))
	require.Equal(t, "/explicit/work", configValue(got.Config, _const.Workdir))

	require.NoError(t, os.WriteFile(minor, []byte("spec: ["), 0o600))
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "v1.30.yaml")
}

func TestCAPKKLegacyComponentTemplateConsistency(t *testing.T) {
	in := nodeConfigInput()
	in.ComponentTemplates = map[string]map[string]any{
		"blue": {
			"calico_version": "v3.29.1", "cni_plugins_version": "v1.6.0",
			"sc":             map[string]any{"local": map[string]any{"path": "/disks/local"}},
			"docker_version": "24.0.0",
		},
		"green": {
			"cni":            map[string]any{"calico_version": "v3.29.2"},
			"sc":             map[string]any{"local": map[string]any{"path": "/disks/green"}},
			"docker_version": "25.0.0",
		},
	}

	_, err := ConvertAndMergeCAPKKConfig(in)
	for _, field := range []string{"blue", "green", "cni.calico_version"} {
		require.ErrorContains(t, err, field)
	}
	in.Overrides = map[string]any{"cni": map[string]any{"calico_version": "v3.29.3"}}
	_, err = ConvertAndMergeCAPKKConfig(in)
	require.ErrorContains(t, err, "storage_class.local.path")
	in.Overrides["storage_class"] = map[string]any{"local": map[string]any{"path": "/disks/cluster"}}

	got, err := ConvertAndMergeCAPKKConfig(in)
	require.NoError(t, err)
	require.Equal(t, "v3.29.3", configValue(got.Config, "cni.calico_version"))
	require.Equal(t, "v1.6.0", configValue(got.Config, "cni.cni_plugins_version"))
	require.Equal(t, "/disks/cluster", configValue(got.Config, "storage_class.local.path"))
	require.Nil(t, configValue(got.Config, "cri.docker_version"))
}
