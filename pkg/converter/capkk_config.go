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
	"bytes"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/Masterminds/semver/v3"
	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/yaml"

	"github.com/kubesphere/kubekey/v4/builtin"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

// CAPKKConfigInput combines one template's explicit overrides with the
// controller's authoritative Machine, Cluster, and host binding inputs.
type CAPKKConfigInput struct {
	Overrides map[string]any
	// ComponentTemplates holds legacy Machine template configs when assembling
	// cluster-wide CNI and storage settings. Overrides carries the cluster's
	// explicit choices for any settings on which templates disagree.
	ComponentTemplates map[string]map[string]any
	KubeVersion        string
	WorkDir            string
	// DefaultsDir contains Config YAML templates named v<major>.<minor>.yaml
	// or defaults.yaml. An empty path uses the CAPKK runtime configuration.
	DefaultsDir  string
	NodeName     string
	ProviderID   string
	ClusterName  string
	Roles        []string
	PodCIDRs     []string
	ServiceCIDRs []string
	EndpointType capkkinfrav1beta1.ControlPlaneEndpointType
	EndpointHost string
	EndpointPort int32
	// CRISocket is the socket from CABPK's nodeRegistration.criSocket.
	CRISocket string
	// LocalStorageOwnershipConflict names any existing legacy resources that
	// cannot be migrated to the Helm release without a change of ownership.
	LocalStorageOwnershipConflict string
}

// CAPKKConfigResult contains the effective variables and the applied legacy
// field mappings for migration preflight.
type CAPKKConfigResult struct {
	Config     map[string]any
	Migrations []CAPKKConfigMigration
}

// CAPKKConfigMigration records an explicit legacy value and its core consumer.
type CAPKKConfigMigration struct {
	From  string
	To    string
	Value any
}

const (
	// CAPKK control plane endpoint types map to the core Config enum values.
	capkkEndpointTypeVIP = "kube-vip"
	capkkEndpointTypeDNS = "dns"

	// CRI socket values accepted from CABPK nodeRegistration.criSocket.
	containerdSocket    = "unix:///var/run/containerd/containerd.sock"
	containerdRunSocket = "unix:///run/containerd/containerd.sock"
	criDockerdSocket    = "unix:///var/run/cri-dockerd.sock"
	dockerShimSocket    = "unix:///var/run/dockershim.sock"

	// Kubernetes version from which Docker clusters require cri-dockerd.
	criDockerdMinVersion = "v1.24.0"
)

var capkkLegacyFields = [][2]string{
	{"kube_version", "kubernetes.kube_version"},
	{"helm_version", "kubernetes.helm_version"},
	{"docker_version", "cri.docker_version"},
	{"crictl_version", "cri.crictl_version"},
	{"containerd_version", "cri.containerd_version"},
	{"runc_version", "cri.runc_version"},
	{"cridockerd_version", "cri.cridockerd_version"},
	{"dockercompose_version", "image_registry.dockercompose_version"},
	{"etcd_version", "etcd.etcd_version"},
	{"calico_version", "cni.calico_version"},
	{"cni_plugins_version", "cni.cni_plugins_version"},
	{"cilium_version", "cni.cilium_version"},
	{"flannel_version", "cni.flannel_version"},
	{"fannel_version", "cni.flannel_version"},
	{"nfs_provisioner_version", "storage_class.nfs_provisioner_version"},
	{"sc.local.enabled", "storage_class.local.enabled"},
	{"sc.local.default", "storage_class.local.default"},
	{"sc.local.path", "storage_class.local.path"},
	{"sc.nfs.enabled", "storage_class.nfs.enabled"},
	{"sc.nfs.default", "storage_class.nfs.default"},
	{"sc.nfs.server", "storage_class.nfs.server"},
	{"sc.nfs.path", "storage_class.nfs.path"},
}

// ConvertAndMergeCAPKKConfig normalizes legacy input before applying the core
// version defaults, explicit overrides, and controller-managed fields.
func ConvertAndMergeCAPKKConfig(in CAPKKConfigInput) (*CAPKKConfigResult, error) {
	result, err := convertCAPKKConfig(in)
	if err != nil {
		return nil, errors.Wrap(err, capkkinfrav1beta1.KKMachineInvalidConfigurationReason)
	}

	return result, nil
}

func convertCAPKKConfig(in CAPKKConfigInput) (*CAPKKConfigResult, error) {
	version, err := semver.StrictNewVersion(strings.TrimPrefix(in.KubeVersion, "v"))
	if err != nil {
		return nil, errors.Wrapf(err, "invalid Machine kube_version %q", in.KubeVersion)
	}
	result := &CAPKKConfigResult{}
	overrides, err := result.normalizeOverrides(in.Overrides)
	if err != nil {
		return nil, err
	}
	if in.ProviderID == "" && in.ClusterName != "" && in.NodeName != "" {
		in.ProviderID = *_const.Host2ProviderID(in.ClusterName, in.NodeName)
	}
	if err := enforceCAPKKIdentity(overrides, in); err != nil {
		return nil, err
	}

	if in.DefaultsDir == "" || in.WorkDir == "" {
		runtimeCfg := _const.LoadCAPKKRuntimeConfig()
		if in.DefaultsDir == "" {
			in.DefaultsDir = runtimeCfg.DefaultsDir
		}
		if in.WorkDir == "" {
			in.WorkDir = runtimeCfg.WorkDir
		}
	}
	cfg, err := readCAPKKDefaults(in.KubeVersion, in.DefaultsDir)
	noDefaults := errors.Is(err, fs.ErrNotExist)
	if err != nil && !noDefaults {
		return nil, err
	}
	if noDefaults {
		cfg = make(map[string]any)
	}
	components, err := result.mergeComponentTemplates(in.ComponentTemplates, overrides, in)
	if err != nil {
		return nil, err
	}
	mergeConfig(cfg, components)
	mergeConfig(cfg, overrides)

	if err := applyCAPKKManagedConfig(cfg, in); err != nil {
		return nil, err
	}
	if err := validateCAPKKRegistry(cfg, overrides); err != nil {
		return nil, err
	}
	if in.LocalStorageOwnershipConflict != "" && configValue(cfg, "storage_class.local.enabled") == true {
		return nil, errors.Errorf("storage_class.local requires manual ownership migration for %s", in.LocalStorageOwnershipConflict)
	}
	if noDefaults {
		if err := validateExplicitCAPKKConfig(cfg, version); err != nil {
			return nil, errors.Wrapf(err, "no built-in defaults for Kubernetes %s", in.KubeVersion)
		}
	}
	if err := configureCAPKKCRI(cfg, overrides, in.CRISocket, version); err != nil {
		return nil, err
	}

	result.Config = cfg
	return result, nil
}

func readCAPKKDefaults(kubeVersion, dir string) (map[string]any, error) {
	if dir != "" {
		minor, err := builtin.MinorVersionKey(kubeVersion)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{minor + ".yaml", "defaults.yaml"} {
			path := filepath.Join(dir, name)
			data, err := os.ReadFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, errors.Wrap(err, "read CAPKK defaults")
			}
			tmpl, err := template.New(name).Parse(string(data))
			if err != nil {
				return nil, errors.Wrapf(err, "parse CAPKK defaults template %q", path)
			}
			var rendered bytes.Buffer
			if err := tmpl.Execute(&rendered, map[string]any{"kubernetes": map[string]any{"kube_version": kubeVersion}}); err != nil {
				return nil, errors.Wrapf(err, "render CAPKK defaults template %q", path)
			}

			return decodeCAPKKDefaults(rendered.Bytes(), path)
		}
	}

	data, err := builtin.RenderDefaultConfig(kubeVersion)
	if err != nil {
		return nil, err
	}

	return decodeCAPKKDefaults(data, "core version defaults")
}

func decodeCAPKKDefaults(data []byte, source string) (map[string]any, error) {
	var base struct {
		metav1.TypeMeta `json:",inline"`
		Spec            map[string]any `json:"spec"`
	}
	if err := yaml.UnmarshalStrict(data, &base); err != nil {
		return nil, errors.Wrapf(err, "decode %s", source)
	}
	if base.Spec == nil {
		return nil, errors.Errorf("missing spec in %s", source)
	}

	return base.Spec, nil
}

func (r *CAPKKConfigResult) normalizeOverrides(input map[string]any) (map[string]any, error) {
	cfg := make(map[string]any)
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, errors.Wrap(err, "encode template overrides")
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, errors.Wrap(err, "decode template overrides")
		}
	}
	if err := r.migrateOverrides(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (r *CAPKKConfigResult) migrateOverrides(cfg map[string]any) error {
	if value, ok := cfg["ciliumcli_version"]; ok && value != nil && value != "" {
		return errors.Errorf("ciliumcli_version %q has no equivalent tool version in core", value)
	}
	delete(cfg, "ciliumcli_version")

	sources := make(map[string]string)
	for _, fields := range capkkLegacyFields {
		src, dst := fields[0], fields[1]
		value, found, err := unstructured.NestedFieldNoCopy(cfg, strings.Split(src, ".")...)
		if err != nil {
			return errors.Wrapf(err, "read legacy field %s", src)
		}
		if !found {
			continue
		}
		if from, ok := sources[dst]; ok && !equalConfigValues(value, configValue(cfg, dst)) {
			return errors.Errorf("conflicting fields %s and %s (both map to %s)", from, src, dst)
		}
		if err := r.migrate(cfg, src, dst, value, value); err != nil {
			return err
		}
		sources[dst] = src
		unstructured.RemoveNestedField(cfg, strings.Split(src, ".")...)
	}

	if err := r.migrateLocalStorage(cfg); err != nil {
		return err
	}
	if err := r.migrateClusterNetwork(cfg); err != nil {
		return err
	}

	return nil
}

func (r *CAPKKConfigResult) migrate(cfg map[string]any, src, dst string, old, value any) error {
	fields := strings.Split(dst, ".")
	current, found, err := unstructured.NestedFieldNoCopy(cfg, fields...)
	if err != nil {
		return errors.Wrapf(err, "migrate %s to %s", src, dst)
	}
	if found && !equalConfigValues(current, value) {
		return errors.Errorf("conflicting fields %s and %s", src, dst)
	}
	if err := unstructured.SetNestedField(cfg, value, fields...); err != nil {
		return errors.Wrapf(err, "migrate %s to %s", src, dst)
	}
	r.Migrations = append(r.Migrations, CAPKKConfigMigration{From: src, To: dst, Value: old})

	return nil
}

func (r *CAPKKConfigResult) migrateClusterNetwork(cfg map[string]any) error {
	if cfg["cluster_network"] == nil {
		delete(cfg, "cluster_network")
		return nil
	}
	network, ok := cfg["cluster_network"].(map[string]any)
	if !ok {
		return errors.New("cluster_network must be an object")
	}
	for _, field := range [][2]string{{"pods", "pod_cidr"}, {"service", "service_cidr"}, {"services", "service_cidr"}} {
		if network[field[0]] == nil {
			continue
		}
		src, dst := "cluster_network."+field[0]+".cidrBlocks", "cni."+field[1]
		cidrs, _, err := unstructured.NestedStringSlice(network, field[0], "cidrBlocks")
		if err != nil {
			return errors.Wrapf(err, "read legacy field %s", src)
		}
		if len(cidrs) == 0 {
			return errors.Errorf("%s must contain at least one CIDR", src)
		}
		var old []any
		for _, cidr := range cidrs {
			old = append(old, cidr)
		}
		if err := r.migrate(cfg, src, dst, old, strings.Join(cidrs, ",")); err != nil {
			return err
		}
	}
	delete(cfg, "cluster_network")

	return nil
}

func applyCAPKKManagedConfig(cfg map[string]any, in CAPKKConfigInput) error {
	managed := map[string]any{
		_const.Workdir:            in.WorkDir,
		"kubernetes.kube_version": in.KubeVersion,
	}
	for field, value := range map[string]string{
		"node_name": in.NodeName, "provider_id": in.ProviderID, "kubernetes.cluster_name": in.ClusterName,
		"cni.pod_cidr": strings.Join(in.PodCIDRs, ","), "cni.service_cidr": strings.Join(in.ServiceCIDRs, ","),
	} {
		if value != "" {
			managed[field] = value
		}
	}
	if in.Roles != nil {
		roles := make([]any, len(in.Roles))
		for i, role := range in.Roles {
			roles[i] = role
		}
		managed["kubernetes.roles"] = roles
	}

	const endpoint = "kubernetes.control_plane_endpoint"
	if in.EndpointType != "" || in.EndpointHost != "" || in.EndpointPort != 0 {
		if in.EndpointHost == "" || in.EndpointPort < 1 || in.EndpointPort > 65535 {
			return errors.New("kubernetes.control_plane_endpoint requires a host and a port in 1-65535")
		}
		managed[endpoint+".host"] = in.EndpointHost
		managed[endpoint+".port"] = int64(in.EndpointPort)
		endpointType, err := CAPKKControlPlaneEndpointType(in.EndpointType)
		if err != nil {
			return err
		}
		managed[endpoint+".type"] = endpointType
		switch endpointType {
		case capkkEndpointTypeVIP:
			ip, err := netip.ParseAddr(in.EndpointHost)
			if err != nil || ip.Zone() != "" {
				return errors.New("kubernetes.control_plane_endpoint.kube_vip.address must be an IP literal")
			}
			managed[endpoint+".kube_vip.address"] = in.EndpointHost
			port := strconv.FormatInt(int64(in.EndpointPort), 10)
			managed[endpoint+".kube_vip.env.port"] = port
			managed[endpoint+".kube_vip.env.lb_port"] = port
		case capkkEndpointTypeDNS:
			unstructured.RemoveNestedField(cfg, "kubernetes", "control_plane_endpoint", "kube_vip")
		default:
			return errors.Errorf("unsupported kubernetes.control_plane_endpoint.type %q", in.EndpointType)
		}
	}
	for field, value := range managed {
		if err := unstructured.SetNestedField(cfg, value, strings.Split(field, ".")...); err != nil {
			return errors.Wrapf(err, "apply controller-managed field %s", field)
		}
	}
	return nil
}

func enforceCAPKKIdentity(cfg map[string]any, in CAPKKConfigInput) error {
	for _, check := range []struct {
		field, source, value string
		remove               bool
	}{
		{"kubernetes.kube_version", "Machine kube_version", in.KubeVersion, false},
		{"node_name", "bound node_name", in.NodeName, false},
		{"kubernetes.kubelet.extra_args.hostname-override", "bound node_name", in.NodeName, true},
		{"kubernetes.cluster_name", "Cluster cluster_name", in.ClusterName, false},
		{"provider_id", "bound providerID", in.ProviderID, false},
		{"providerID", "bound providerID", in.ProviderID, true},
		{"kubernetes.provider_id", "bound providerID", in.ProviderID, true},
		{"kubernetes.providerID", "bound providerID", in.ProviderID, true},
		{"kubernetes.kubelet.extra_args.provider-id", "bound providerID", in.ProviderID, true},
	} {
		fields := strings.Split(check.field, ".")
		value, found, err := unstructured.NestedFieldNoCopy(cfg, fields...)
		if err != nil {
			return errors.Wrapf(err, "read %s", check.field)
		}
		if found && value != check.value {
			return errors.Errorf("conflicting fields %s and %s", check.field, check.source)
		}
		if found && check.remove {
			unstructured.RemoveNestedField(cfg, fields...)
		}
	}
	return nil
}

func validateCAPKKRegistry(cfg, explicit map[string]any) error {
	const field = "image_registry.dockercompose_version"
	value, found, err := unstructured.NestedFieldNoCopy(explicit, "image_registry", "dockercompose_version")
	if err != nil {
		return errors.Wrapf(err, "read %s", field)
	}
	if !found {
		return nil
	}
	if version, ok := value.(string); !ok || version == "" {
		return errors.Errorf("%s requires a non-empty version", field)
	}
	switch configValue(cfg, "image_registry.type") {
	case "harbor", "docker-registry":
		return nil
	default:
		return errors.Errorf("%s has no consumer unless image_registry.type is harbor or docker-registry", field)
	}
}

// CAPKKControlPlaneEndpointType maps a CAPKK control plane endpoint type to
// the core config value used by the shared playbooks.
func CAPKKControlPlaneEndpointType(endpointType capkkinfrav1beta1.ControlPlaneEndpointType) (string, error) {
	switch endpointType {
	case "", capkkinfrav1beta1.ControlPlaneEndpointTypeVIP, capkkinfrav1beta1.ControlPlaneEndpointType(capkkEndpointTypeVIP):
		return capkkEndpointTypeVIP, nil
	case capkkinfrav1beta1.ControlPlaneEndpointTypeDNS:
		return capkkEndpointTypeDNS, nil
	default:
		return "", errors.Errorf("unsupported kubernetes.control_plane_endpoint.type %q", endpointType)
	}
}

// CAPKKSupportedCRISockets returns every kubeadm nodeRegistration.criSocket
// value accepted as an explicit socket, including an omitted socket.
func CAPKKSupportedCRISockets() []string {
	return []string{"", containerdSocket, containerdRunSocket, criDockerdSocket, dockerShimSocket}
}

// IsCAPKKSupportedCRISocket reports whether socket is a recognized kubeadm
// nodeRegistration.criSocket value.
func IsCAPKKSupportedCRISocket(socket string) bool {
	return slices.Contains(CAPKKSupportedCRISockets(), socket)
}

func allowedCAPKKCRISockets(manager string, version *semver.Version) ([]string, error) {
	switch manager {
	case "containerd":
		return []string{containerdSocket, containerdRunSocket, ""}, nil
	case "docker":
		if usesCRIDockerd(version) {
			return []string{criDockerdSocket, ""}, nil
		}
		return []string{dockerShimSocket, ""}, nil
	default:
		return nil, errors.Errorf("unsupported cri.container_manager %q for CABPK nodeRegistration.criSocket", manager)
	}
}

func configureCAPKKCRI(cfg, overrides map[string]any, socket string, version *semver.Version) error {
	manager, _ := configValue(cfg, "cri.container_manager").(string)
	allowed, err := allowedCAPKKCRISockets(manager, version)
	if err != nil {
		return err
	}

	socketAllowed := func(socket string) bool {
		return slices.Contains(allowed, socket)
	}
	if !socketAllowed(socket) {
		return errors.Errorf("CABPK nodeRegistration.criSocket %q conflicts with cri.container_manager %q (expected one of %q)",
			socket, manager, allowed)
	}
	if value, found, err := unstructured.NestedFieldNoCopy(overrides, "cri", "cri_socket"); err != nil {
		return errors.Wrap(err, "read cri.cri_socket")
	} else if found {
		explicit, ok := value.(string)
		if !ok || !socketAllowed(explicit) {
			return errors.Errorf("cri.cri_socket conflicts with CABPK nodeRegistration.criSocket %q and cri.container_manager %q", socket, manager)
		}
		if socket == "" {
			socket = explicit
		}
	}
	// An omitted socket is resolved by the shared CRI role defaults from
	// cri.container_manager and kubernetes.kube_version.
	if socket != "" {
		if err := unstructured.SetNestedField(cfg, socket, "cri", "cri_socket"); err != nil {
			return errors.Wrap(err, "set cri.cri_socket")
		}
	}
	return nil
}

func usesCRIDockerd(version *semver.Version) bool {
	return version.Compare(semver.MustParse(criDockerdMinVersion)) >= 0
}

func validateExplicitCAPKKConfig(cfg map[string]any, version *semver.Version) error {
	required := []string{"kubernetes.helm_version", "kubernetes.sandbox_image.tag", "cri.crictl_version",
		"cni.type", "cni.cni_plugins_version", "cni.pod_cidr", "cni.service_cidr"}
	switch configValue(cfg, "cri.container_manager") {
	case "containerd":
		required = append(required, "cri.containerd_version", "cri.runc_version")
	case "docker":
		required = append(required, "cri.docker_version")
		if usesCRIDockerd(version) {
			required = append(required, "cri.cridockerd_version")
		}
	default:
		return errors.New("explicit configuration requires cri.container_manager to be containerd or docker")
	}
	switch plugin := configValue(cfg, "cni.type"); plugin {
	case "calico", "cilium", "flannel", "kubeovn":
		required = append(required, "cni."+plugin.(string)+"_version")
	case nil, "", "other":
	default:
		return errors.Errorf("unsupported cni.type %v", plugin)
	}
	switch configValue(cfg, "image_registry.type") {
	case "harbor":
		required = append(required, "image_registry.harbor_version", "image_registry.dockercompose_version")
	case "docker-registry":
		required = append(required, "image_registry.docker_registry_version", "image_registry.dockercompose_version")
	case nil, "":
	default:
		return errors.New("explicit configuration has an unsupported image_registry.type")
	}
	if configValue(cfg, "kubernetes.control_plane_endpoint.type") == capkkEndpointTypeVIP {
		required = append(required, "kubernetes.control_plane_endpoint.kube_vip.image.tag")
	}
	if configValue(cfg, "storage_class.local.enabled") == true {
		required = append(required, "storage_class.localpv_provisioner_version")
	}
	if configValue(cfg, "storage_class.nfs.enabled") == true {
		required = append(required, "storage_class.nfs_provisioner_version", "storage_class.nfs.server", "storage_class.nfs.path")
	}

	var missing []string
	for _, field := range required {
		if value, ok := configValue(cfg, field).(string); !ok || strings.TrimSpace(value) == "" {
			missing = append(missing, field)
		}
	}
	if len(missing) != 0 {
		return errors.Errorf("explicit configuration is missing fields: %s", strings.Join(missing, ", "))
	}
	for _, field := range []string{"cni.pod_cidr", "cni.service_cidr"} {
		for _, cidr := range strings.Split(configValue(cfg, field).(string), ",") {
			if _, err := netip.ParsePrefix(cidr); err != nil {
				return errors.Wrapf(err, "invalid %s", field)
			}
		}
	}

	return nil
}

func configValue(cfg map[string]any, field string) any {
	value, _, _ := unstructured.NestedFieldNoCopy(cfg, strings.Split(field, ".")...)
	return value
}

// mergeConfig overlays JSON objects recursively and replaces scalar and list
// values, including explicit empty values and false.
func mergeConfig(dst, src map[string]any) {
	for key, value := range src {
		child, isMap := value.(map[string]any)
		if !isMap {
			dst[key] = value
			continue
		}
		target, ok := dst[key].(map[string]any)
		if !ok {
			target = make(map[string]any)
			dst[key] = target
		}
		mergeConfig(target, child)
	}
}

func equalConfigValues(a, b any) bool {
	// JSON encoding compares numbers consistently across YAML and unstructured
	// numeric types and sorts object keys.
	first, err := json.Marshal(a)
	if err != nil {
		return false
	}
	second, err := json.Marshal(b)

	return err == nil && string(first) == string(second)
}
