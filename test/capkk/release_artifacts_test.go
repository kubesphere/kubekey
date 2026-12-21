package capkk

import (
	"bufio"
	"bytes"
	_ "crypto/sha256" // Register the algorithm used by OCI image digests.
	_ "crypto/sha512"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"
	"oras.land/oras-go/v2/registry"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	kubeadmv1 "sigs.k8s.io/cluster-api/bootstrap/kubeadm/api/v1beta1"
	"sigs.k8s.io/cluster-api/cmd/clusterctl/client/yamlprocessor"
	kubeadmcpv1beta1 "sigs.k8s.io/cluster-api/controlplane/kubeadm/api/v1beta1"
	"sigs.k8s.io/yaml"
)

const (
	repoRoot       = "../.."
	configDir      = repoRoot + "/config/capkk/"
	chartDir       = configDir + "chart"
	providerNS     = "capkk-system"
	capkkManager   = "capkk-controller-manager"
	kkManager      = "kk-controller-manager"
	capkkWebhook   = "capkk-webhook-service"
	caInjection    = "cert-manager.io/inject-ca-from"
	caSource       = "capkk-system/capkk-serving-cert"
	executorImage  = "EXECUTOR_IMAGE"
	containerdSock = "unix:///run/containerd/containerd.sock"
)

type manifest struct {
	metav1.TypeMeta
	Metadata metav1.ObjectMeta
	data     []byte
}

func readFiles(t *testing.T, paths ...string) map[string]manifest {
	t.Helper()
	objects := make(map[string]manifest)
	for _, path := range paths {
		for key, obj := range readManifests(t, path, readFile(t, path)) {
			if _, exists := objects[key]; exists {
				t.Fatalf("%s: duplicate %s", path, key)
			}
			objects[key] = obj
		}
	}
	return objects
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readManifests(t *testing.T, path string, data []byte) map[string]manifest {
	t.Helper()
	objects := make(map[string]manifest)
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for i := 1; ; i++ {
		raw, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s document %d: %v", path, i, err)
		}
		data, err := yaml.YAMLToJSONStrict(raw)
		if err != nil {
			t.Fatalf("%s document %d: %v", path, i, err)
		}
		if bytes.Equal(data, []byte("null")) {
			continue
		}
		var obj manifest
		if err := json.Unmarshal(data, &obj); err != nil || obj.APIVersion == "" || obj.Kind == "" || obj.Metadata.Name == "" {
			t.Fatalf("%s document %d: expected a Kubernetes object with apiVersion, kind and metadata.name (%v)", path, i, err)
		}
		key := obj.Kind + "/" + obj.Metadata.Name
		if _, exists := objects[key]; exists {
			t.Fatalf("%s: duplicate %s", path, key)
		}
		obj.data = data
		objects[key] = obj
	}
	if len(objects) == 0 {
		t.Fatalf("%s: no Kubernetes objects", path)
	}
	return objects
}

func decodeObject[T any](t *testing.T, objects map[string]manifest, key, apiVersion string) T {
	t.Helper()
	obj, exists := objects[key]
	if !exists || obj.APIVersion != apiVersion {
		t.Fatalf("expected %s with apiVersion %s", key, apiVersion)
	}
	var out T
	decoder := json.NewDecoder(bytes.NewReader(obj.data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return out
}

func TestCAPKKReleaseManifests(t *testing.T) {
	t.Run("single distribution", func(t *testing.T) {
		if _, err := os.Lstat(repoRoot + "/config/kubekey"); !os.IsNotExist(err) {
			t.Fatalf("expected the standalone KubeKey chart to be removed, stat returned %v", err)
		}
		var chart struct {
			Name       string `json:"name"`
			Version    string `json:"version"`
			AppVersion string `json:"appVersion"`
		}
		if err := yaml.Unmarshal(readFile(t, chartDir+"/Chart.yaml"), &chart); err != nil {
			t.Fatal(err)
		}
		if chart.Name != "capkk" || chart.Version == "" || chart.AppVersion == "" {
			t.Fatalf("expected a versioned capkk chart, got %+v", chart)
		}
	})
	t.Run("checked-in manifests", func(t *testing.T) {
		objects := readFiles(t, providerManifestPaths...)
		checkDeployments(t, objects, false)
		checkConfigMap(t, objects)
		checkRBAC(t, objects)
		checkWebhooks(t, objects, false)
		checkCRDs(t, objects, "", "")
	})
	t.Run("kustomization", func(t *testing.T) {
		var config struct {
			Namespace string   `json:"namespace"`
			Resources []string `json:"resources"`
		}
		if err := yaml.Unmarshal(readFile(t, configDir+"kustomization.yaml"), &config); err != nil {
			t.Fatal(err)
		}
		if config.Namespace != providerNS {
			t.Errorf("provider namespace must be %s", providerNS)
		}
		for _, path := range []string{"deployment/" + capkkManager + ".yaml", "deployment/" + kkManager + ".yaml",
			"rbac/" + capkkManager + "-role.yaml", "rbac/" + kkManager + "-role.yaml", "rbac/serviceaccount.yaml",
			"webhook/manifests.yaml", "webhook/issuer.yaml", "configmap.yaml"} {
			if !slices.Contains(config.Resources, path) {
				t.Errorf("kustomization is missing %s", path)
			}
		}
	})
	t.Run("kustomize build", func(t *testing.T) {
		var objects map[string]manifest
		if _, err := exec.LookPath("kustomize"); err == nil {
			objects = renderManifests(t, "kustomize", "build", configDir)
		} else if _, err := exec.LookPath("kubectl"); err == nil {
			objects = renderManifests(t, "kubectl", "kustomize", configDir)
		} else {
			t.Skip("kustomize and kubectl are unavailable")
		}
		checkDeployments(t, objects, false)
		checkConfigMap(t, objects)
		checkRBAC(t, objects)
		checkWebhooks(t, objects, true)
		checkCRDs(t, objects, providerNS, caSource)
	})
	t.Run("helm chart", checkHelmChart)
	t.Run("metadata", checkMetadata)
	t.Run("project sources", checkProjectSources)
	t.Run("templates", checkClusterTemplates)
	if path := os.Getenv("CAPKK_VERIFY_COMPONENTS"); path != "" {
		t.Run("rendered components", func(t *testing.T) {
			objects := readFiles(t, path)
			checkDeployments(t, objects, true)
			checkConfigMap(t, objects)
			checkRBAC(t, objects)
			checkWebhooks(t, objects, true)
			checkCRDs(t, objects, "", "")
		})
	}
}

var providerManifestPaths = []string{
	configDir + "deployment/" + capkkManager + ".yaml",
	configDir + "deployment/" + kkManager + ".yaml",
	configDir + "configmap.yaml",
	configDir + "rbac/" + capkkManager + "-role.yaml",
	configDir + "rbac/" + kkManager + "-role.yaml",
	configDir + "rbac/serviceaccount.yaml",
	configDir + "webhook/manifests.yaml",
	configDir + "webhook/issuer.yaml",
	configDir + "crds/infrastructure.cluster.x-k8s.io_kkclusters.yaml",
	configDir + "crds/infrastructure.cluster.x-k8s.io_kkmachines.yaml",
	configDir + "crds/infrastructure.cluster.x-k8s.io_kkmachinetemplates.yaml",
	configDir + "crds/kubekey.kubesphere.io_inventories.yaml",
	configDir + "crds/kubekey.kubesphere.io_playbooks.yaml",
}

func renderManifests(t *testing.T, command string, args ...string) map[string]manifest {
	t.Helper()
	out, err := exec.Command(command, args...).Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("%s %v: %v\n%s", command, args, exit, exit.Stderr)
	}
	if err != nil {
		t.Fatal(err)
	}
	return readManifests(t, command, out)
}

func checkHelmChart(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is unavailable")
	}
	objects := renderManifests(t, "helm", "template", "capkk", chartDir, "--namespace", providerNS)
	checkDeployments(t, objects, true)
	checkConfigMap(t, objects)
	checkRBAC(t, objects)
	checkWebhooks(t, objects, true)
	checkCRDs(t, objects, providerNS, caSource)
	if _, exists := objects["ConfigMap/capkk-defaults"]; exists {
		t.Error("capkk-defaults should be created only when overrides are configured")
	}
	for _, name := range []string{"Issuer/capkk-selfsigned-issuer", "Certificate/capkk-serving-cert"} {
		if obj := objects[name]; obj.APIVersion != "cert-manager.io/v1" || obj.Metadata.Namespace != providerNS {
			t.Errorf("%s: expected cert-manager.io/v1 in %s", name, providerNS)
		}
	}

	t.Run("values overrides", func(t *testing.T) {
		const ns = "capkk-custom"
		const defaults = "kind: Config\nspec:\n  cri:\n    container_manager: containerd\n"
		objects := renderManifests(t, "helm", "template", "capkk", chartDir, "--namespace", ns,
			"--set", "webhook.certManager.enabled=false,rbac.create=false,capkkControllerManager.serviceAccount.create=false",
			"--set", "capkkControllerManager.serviceAccount.name=custom-capkk,capkkControllerManager.replicas=2",
			"--set", "capkkConfig.workDir=/custom/work,executor.image.tag=v4.1.0",
			"--set-string", "defaultsOverrides.defaults\\.yaml="+defaults,
			"--set-string", "webhook.caBundle=Y2E=")
		cfg := decodeObject[corev1.ConfigMap](t, objects, "ConfigMap/capkk-config", "v1")
		overrides := decodeObject[corev1.ConfigMap](t, objects, "ConfigMap/capkk-defaults", "v1")
		if cfg.Namespace != ns || !strings.Contains(cfg.Data["config.yaml"], "workDir: /custom/work") ||
			overrides.Namespace != ns || overrides.Data["defaults.yaml"] != defaults {
			t.Error("Helm did not render the runtime configuration and defaults overrides")
		}
		deploy := decodeObject[appsv1.Deployment](t, objects, "Deployment/"+capkkManager, appsv1.SchemeGroupVersion.String())
		if deploy.Namespace != ns || deploy.Spec.Template.Spec.ServiceAccountName != "custom-capkk" ||
			ptr.Deref(deploy.Spec.Replicas, 0) != 2 {
			t.Error("Helm did not use the custom CAPKK ServiceAccount and replica count")
		}
		for _, key := range []string{"Issuer/capkk-selfsigned-issuer", "Certificate/capkk-serving-cert",
			"ServiceAccount/custom-capkk", "ClusterRole/" + capkkManager, "ClusterRole/" + kkManager,
			"ClusterRoleBinding/" + capkkManager, "Role/" + kkManager + "-leader-election"} {
			if _, exists := objects[key]; exists {
				t.Errorf("Helm rendered disabled object %s", key)
			}
		}
		validation := decodeObject[admissionv1.ValidatingWebhookConfiguration](t, objects, "ValidatingWebhookConfiguration/validate-capkk", admissionv1.SchemeGroupVersion.String())
		if validation.Annotations[caInjection] != "" {
			t.Error("external webhook certificates should omit the cert-manager injection annotation")
		}
		for _, hook := range validation.Webhooks {
			if hook.ClientConfig.Service == nil || hook.ClientConfig.Service.Namespace != ns ||
				string(hook.ClientConfig.CABundle) != "ca" {
				t.Errorf("%s: expected the external CA and service in %s", hook.Name, ns)
			}
		}
		checkCRDs(t, objects, ns, "")
	})
}

func checkCRDs(t *testing.T, objects map[string]manifest, conversionNS, ca string) {
	t.Helper()
	const api = "apiextensions.k8s.io/v1"
	for _, resource := range []string{"inventories", "playbooks"} {
		crd := decodeObject[apiextensionsv1.CustomResourceDefinition](t, objects,
			"CustomResourceDefinition/"+resource+".kubekey.kubesphere.io", api)
		for _, version := range crd.Spec.Versions {
			if version.Schema == nil || version.Schema.OpenAPIV3Schema == nil {
				t.Fatalf("%s %s: expected an OpenAPI schema", crd.Name, version.Name)
			}
			for parent, fields := range map[string][]string{
				"spec":   {"capkk", "managed"},
				"status": {"capkk", "dispatch", "execution"},
			} {
				properties := version.Schema.OpenAPIV3Schema.Properties[parent].Properties
				for _, field := range fields {
					if _, exists := properties[field]; exists {
						t.Errorf("%s %s: unexpected CAPKK field %s.%s", crd.Name, version.Name, parent, field)
					}
				}
			}
		}
	}
	for _, resource := range []string{"kkclusters", "kkmachines", "kkmachinetemplates"} {
		crd := decodeObject[apiextensionsv1.CustomResourceDefinition](t, objects,
			"CustomResourceDefinition/"+resource+".infrastructure.cluster.x-k8s.io", api)
		if conversionNS == "" {
			continue
		}
		conversion := crd.Spec.Conversion
		if conversion == nil || conversion.Strategy != apiextensionsv1.WebhookConverter ||
			conversion.Webhook == nil || conversion.Webhook.ClientConfig == nil {
			t.Fatalf("%s: expected webhook conversion", crd.Name)
		}
		service := conversion.Webhook.ClientConfig.Service
		if service == nil || service.Namespace != conversionNS || service.Name != capkkWebhook ||
			ptr.Deref(service.Path, "") != "/convert" || crd.Annotations[caInjection] != ca {
			t.Errorf("%s: expected conversion via %s/%s and CA annotation %q", crd.Name, conversionNS, capkkWebhook, ca)
		}
	}
}

func checkDeployments(t *testing.T, objects map[string]manifest, rendered bool) {
	t.Helper()
	for _, name := range []string{capkkManager, kkManager} {
		deployment := decodeObject[appsv1.Deployment](t, objects, "Deployment/"+name, appsv1.SchemeGroupVersion.String())
		pod := deployment.Spec.Template.Spec
		if pod.ServiceAccountName != name {
			t.Errorf("%s: serviceAccountName = %q, want %q", name, pod.ServiceAccountName, name)
		}
		configMaps := map[string]string{
			"capkk-config":   "/etc/capkk/config",
			"capkk-defaults": "/etc/capkk/defaults",
		}
		settings := make(map[string]string)
		for _, container := range pod.Containers {
			for _, env := range container.Env {
				if env.Name == "EXECUTOR_CLUSTERROLE" {
					t.Errorf("%s/%s: obsolete %s", name, container.Name, env.Name)
				}
				if container.Name != "controller-manager" {
					continue
				}
				if _, exists := settings[env.Name]; exists {
					t.Errorf("%s: duplicate %s", name, env.Name)
				}
				settings[env.Name] = env.Value
			}
			if container.Name == "controller-manager" &&
				(!slices.Contains(container.Command, "--leader-election") ||
					!slices.Contains(container.Command, "--leader-election-id="+leaseName(name))) {
				t.Errorf("%s: expected leader election with Lease %s", name, leaseName(name))
			}
			if container.Name != "controller-manager" {
				continue
			}
			for configMap, path := range configMaps {
				mounted := slices.ContainsFunc(container.VolumeMounts, func(mount corev1.VolumeMount) bool {
					return mount.Name == configMap && mount.MountPath == path && mount.ReadOnly && mount.SubPath == ""
				})
				volume := slices.ContainsFunc(pod.Volumes, func(volume corev1.Volume) bool {
					return volume.Name == configMap && volume.ConfigMap != nil && volume.ConfigMap.Name == configMap &&
						ptr.Deref(volume.ConfigMap.Optional, false) == (configMap == "capkk-defaults")
				})
				if !mounted || !volume {
					t.Errorf("%s: expected read-only %s ConfigMap at %s", name, configMap, path)
				}
			}
		}
		if settings["CAPKK_CONFIG_FILE"] != "/etc/capkk/config/config.yaml" {
			t.Errorf("%s: expected CAPKK_CONFIG_FILE to point at mounted config.yaml", name)
		}
		for _, env := range []string{executorImage, "EXECUTOR_IMAGE_PULLPOLICY", "EXECUTOR_VERBOSE"} {
			value, exists := settings[env]
			if !exists {
				t.Errorf("%s: %s is missing", name, env)
				continue
			}
			if rendered && env == executorImage && !pinnedImage(value) {
				t.Errorf("%s: %s must be a rendered image with an explicit non-latest tag or digest, got %q", name, env, value)
			}
		}
	}
}

func checkConfigMap(t *testing.T, objects map[string]manifest) {
	t.Helper()
	config := decodeObject[corev1.ConfigMap](t, objects, "ConfigMap/capkk-config", "v1")
	var paths map[string]string
	if err := yaml.UnmarshalStrict([]byte(config.Data["config.yaml"]), &paths); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"projectDir", "binaryDir", "workDir", "cloudConfigPath", "kubeconfigPath", "defaultsDir"} {
		if !strings.HasPrefix(paths[key], "/") {
			t.Errorf("capkk-config: expected an absolute %s path", key)
		}
	}
}

func pinnedImage(value string) bool {
	named, _, _ := strings.Cut(value, "@")
	if !strings.Contains(named, "/") {
		value = "docker.io/library/" + value
	}
	image, err := registry.ParseReference(value)
	if err != nil || image.Reference == "" {
		return false
	}
	switch filepath.Base(image.Repository) {
	case "executor-image", "capkk-executor-image", "kk-executor-image", "placeholder", "replace-me":
		return false
	}
	// ParseReference drops the tag when a digest is also present.
	_, tag, _ := strings.Cut(filepath.Base(named), ":")
	return !strings.EqualFold(tag, "latest")
}

func leaseName(manager string) string {
	return "controller-leader-election-" + strings.TrimSuffix(manager, "-controller-manager")
}

func checkRBAC(t *testing.T, objects map[string]manifest) {
	t.Helper()
	rbacAPI := rbacv1.SchemeGroupVersion.String()
	for _, name := range []string{capkkManager, kkManager} {
		account := decodeObject[corev1.ServiceAccount](t, objects, "ServiceAccount/"+name, "v1")
		if account.Namespace != providerNS {
			t.Errorf("%s: expected ServiceAccount in %s", name, providerNS)
		}
		subject := rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: providerNS}
		clusterBinding := decodeObject[rbacv1.ClusterRoleBinding](t, objects, "ClusterRoleBinding/"+name, rbacAPI)
		if !slices.Equal(clusterBinding.Subjects, []rbacv1.Subject{subject}) ||
			clusterBinding.RoleRef != (rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}) {
			t.Errorf("%s: expected a dedicated ClusterRoleBinding", name)
		}
		clusterRole := decodeObject[rbacv1.ClusterRole](t, objects, "ClusterRole/"+name, rbacAPI)
		if len(clusterRole.Rules) == 0 || clusterRole.AggregationRule != nil {
			t.Errorf("%s: expected explicit ClusterRole rules", name)
		}
		for _, rule := range clusterRole.Rules {
			for _, field := range [][]string{rule.APIGroups, rule.Resources, rule.ResourceNames, rule.Verbs, rule.NonResourceURLs} {
				if slices.ContainsFunc(field, func(value string) bool { return strings.Contains(value, "*") }) {
					t.Errorf("%s: wildcard in ClusterRole rule %+v", name, rule)
				}
			}
			if slices.Contains(rule.APIGroups, "coordination.k8s.io") && slices.Contains(rule.Resources, "leases") {
				t.Errorf("%s: Lease permissions must be namespaced", name)
			}
		}

		roleName := name + "-leader-election"
		role := decodeObject[rbacv1.Role](t, objects, "Role/"+roleName, rbacAPI)
		binding := decodeObject[rbacv1.RoleBinding](t, objects, "RoleBinding/"+roleName, rbacAPI)
		if role.Namespace != providerNS || binding.Namespace != providerNS ||
			!slices.Equal(binding.Subjects, []rbacv1.Subject{subject}) ||
			binding.RoleRef != (rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: roleName}) {
			t.Errorf("%s: expected a dedicated leader-election Role and RoleBinding in %s", name, providerNS)
		}
		unrestricted, named := []string{}, []string{}
		for _, rule := range role.Rules {
			if !slices.Equal(rule.APIGroups, []string{"coordination.k8s.io"}) ||
				!slices.Equal(rule.Resources, []string{"leases"}) || len(rule.NonResourceURLs) != 0 {
				t.Errorf("%s: unexpected leader-election rule %+v", roleName, rule)
			}
			switch {
			case len(rule.ResourceNames) == 0:
				unrestricted = append(unrestricted, rule.Verbs...)
			case slices.Equal(rule.ResourceNames, []string{leaseName(name)}):
				named = append(named, rule.Verbs...)
			default:
				t.Errorf("%s: expected only Lease name %s", roleName, leaseName(name))
			}
		}
		slices.Sort(named)
		if !slices.Equal(unrestricted, []string{"create"}) || !slices.Equal(named, []string{"get", "update"}) {
			t.Errorf("%s: expected Lease create and get/update restricted to %s", roleName, leaseName(name))
		}
	}
}

func checkWebhooks(t *testing.T, objects map[string]manifest, rendered bool) {
	t.Helper()
	for serviceName, manager := range map[string]string{capkkWebhook: capkkManager, "kk-webhook-service": kkManager} {
		service := decodeObject[corev1.Service](t, objects, "Service/"+serviceName, "v1")
		if service.Namespace != providerNS || service.Spec.Selector["app"] != manager ||
			!slices.ContainsFunc(service.Spec.Ports, func(port corev1.ServicePort) bool {
				return port.Port == 443 && port.TargetPort.IntValue() == 9443
			}) {
			t.Errorf("%s: expected port 443 to route to %s on port 9443", serviceName, manager)
		}
	}
	api := admissionv1.SchemeGroupVersion.String()
	mutating := decodeObject[admissionv1.MutatingWebhookConfiguration](t, objects, "MutatingWebhookConfiguration/default-capkk", api)
	validating := decodeObject[admissionv1.ValidatingWebhookConfiguration](t, objects, "ValidatingWebhookConfiguration/validate-capkk", api)
	if rendered {
		for _, metadata := range []metav1.ObjectMeta{mutating.ObjectMeta, validating.ObjectMeta} {
			if metadata.Annotations[caInjection] != caSource {
				t.Errorf("%s: expected %s: %s", metadata.Name, caInjection, caSource)
			}
		}
	}

	checkRoute := func(name string, client admissionv1.WebhookClientConfig, failure *admissionv1.FailurePolicyType, service string) {
		if client.URL != nil || client.Service == nil || client.Service.Name != service || client.Service.Namespace != providerNS {
			t.Errorf("%s: expected admission service %s/%s", name, providerNS, service)
		}
		if failure == nil || *failure != admissionv1.Fail {
			t.Errorf("%s: expected failurePolicy: Fail", name)
		}
	}
	if len(mutating.Webhooks) == 0 {
		t.Error("default-capkk: expected mutating webhooks")
	}
	for _, hook := range mutating.Webhooks {
		service := capkkWebhook
		// The generic manager registers this mutator in its builtin build.
		if hook.Name == "default.playbook.kubekey.kubesphere.io" {
			service = "kk-webhook-service"
		}
		checkRoute(hook.Name, hook.ClientConfig, hook.FailurePolicy, service)
	}
	required := map[string][]admissionv1.OperationType{
		"playbooks/status": {admissionv1.Update},
		"playbooks":        {admissionv1.Create, admissionv1.Update},
		"inventories":      {admissionv1.Create, admissionv1.Update},
	}
	paths := map[string]string{
		"playbooks/status": "/validate-kubekey-kubesphere-io-v1-playbook-status",
		"playbooks":        "/validate-kubekey-kubesphere-io-v1-playbook",
		"inventories":      "/validate-kubekey-kubesphere-io-v1-inventory",
	}
	for _, hook := range validating.Webhooks {
		checkRoute(hook.Name, hook.ClientConfig, hook.FailurePolicy, capkkWebhook)
		for _, rule := range hook.Rules {
			if !slices.Contains(rule.APIGroups, "kubekey.kubesphere.io") || !slices.Contains(rule.APIVersions, "v1") {
				continue
			}
			for _, resource := range rule.Resources {
				path, checked := paths[resource]
				if !checked {
					continue
				}
				service := hook.ClientConfig.Service
				if service == nil || service.Path == nil || *service.Path != path {
					t.Errorf("%s: expected validation path %s for %s", hook.Name, path, resource)
				}
				ops := slices.DeleteFunc(required[resource], func(op admissionv1.OperationType) bool {
					return slices.Contains(rule.Operations, op)
				})
				if len(ops) == 0 {
					delete(required, resource)
				} else {
					required[resource] = ops
				}
			}
		}
	}
	if len(required) != 0 {
		t.Errorf("validate-capkk: missing admission rules for %v", slices.Sorted(maps.Keys(required)))
	}
}

func checkMetadata(t *testing.T) {
	var metadata struct {
		APIVersion    string `json:"apiVersion"`
		Kind          string `json:"kind"`
		ReleaseSeries []struct {
			Major    int    `json:"major"`
			Minor    int    `json:"minor"`
			Contract string `json:"contract"`
		} `json:"releaseSeries"`
	}
	path := configDir + "release/metadata.yaml"
	if err := yaml.UnmarshalStrict(readFile(t, path), &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.APIVersion != "clusterctl.cluster.x-k8s.io/v1alpha3" || metadata.Kind != "Metadata" {
		t.Fatalf("%s: expected clusterctl Metadata", path)
	}
	series := make(map[string]string)
	for _, release := range metadata.ReleaseSeries {
		key := fmt.Sprintf("%d.%d", release.Major, release.Minor)
		if _, exists := series[key]; exists {
			t.Fatalf("%s: duplicate release series %s", path, key)
		}
		series[key] = release.Contract
	}
	for key, contract := range map[string]string{"3.0": "v1beta1", "4.0": "v1beta1", "4.1": "v1beta2"} {
		if series[key] != contract {
			t.Errorf("%s: series %s has contract %q, want %s", path, key, series[key], contract)
		}
	}
}

func checkProjectSources(t *testing.T) {
	for _, dir := range []string{"pkg/controllers/infrastructure/versions", "builtin/capkk", "builtin/roles/capkk", "builtin/playbooks/capkk/roles"} {
		if _, err := os.Lstat(filepath.Join(repoRoot, dir)); os.IsNotExist(err) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		for _, path := range projectFiles(t, dir) {
			t.Errorf("legacy CAPKK file: %s/%s", dir, path)
		}
	}
	want := []string{
		"add_node.yaml", "cluster_components.yaml", "delete_node.yaml",
		"host_check.yaml", "vars/main.yaml",
	}
	if files := projectFiles(t, "builtin/playbooks/capkk"); !slices.Equal(files, want) {
		t.Errorf("builtin/playbooks/capkk: found %v, want %v", files, want)
	}
}

func projectFiles(t *testing.T, dir string) []string {
	t.Helper()
	root := filepath.Join(repoRoot, dir)
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func checkClusterTemplates(t *testing.T) {
	for _, tc := range []struct {
		file              string
		controlPlane, mds int
	}{
		{"cluster-template.yaml", 1, 1},
		{"cluster-template-ha.yaml", 3, 2},
	} {
		t.Run(tc.file, func(t *testing.T) {
			path := configDir + "release/" + tc.file
			source := readFile(t, path)
			for _, custom := range []bool{false, true} {
				name, host, port, version, socket := "example", "192.0.2.100", 6443, "v1.32.0", containerdSock
				endpointType := "kube-vip"
				values := map[string]string{}
				label := "defaults"
				if custom {
					label = "overrides"
					name, host, port, version, socket = "rendered", "198.51.100.100", 7443, "v1.31.0", "unix:///var/run/containerd/containerd.sock"
					values["CONTROL_PLANE_ENDPOINT_PORT"] = "7443"
					values["CRI_SOCKET"] = socket
					endpointType = string(capkkinfrav1beta1.ControlPlaneEndpointTypeVIP)
					values["CONTROL_PLANE_ENDPOINT_TYPE"] = endpointType
					inventory := make([]capkkinfrav1beta1.InventoryHost, tc.controlPlane+tc.mds)
					for i := range inventory {
						inventory[i] = capkkinfrav1beta1.InventoryHost{
							Name: fmt.Sprintf("node-%d", i),
							Connector: capkkinfrav1beta1.InventoryHostConnector{
								Type: "ssh", Host: fmt.Sprintf("198.51.100.%d", i+10), Port: 22, User: "ubuntu",
								SecretRef: &capkkinfrav1beta1.InventoryHostSecretRef{Name: fmt.Sprintf("node-%d-ssh", i), PasswordKey: "password"},
							},
						}
					}
					var err error
					raw, err := json.Marshal(inventory)
					if err != nil {
						t.Fatal(err)
					}
					values["INVENTORY_HOSTS"] = string(raw)
				}
				values["CLUSTER_NAME"], values["CONTROL_PLANE_ENDPOINT_HOST"], values["KUBERNETES_VERSION"] = name, host, version
				t.Run(label, func(t *testing.T) {
					rendered, err := yamlprocessor.NewSimpleProcessor().Process(source, func(variable string) (string, error) {
						if value, ok := values[variable]; ok {
							return value, nil
						}
						return "", fmt.Errorf("%s is unset", variable)
					})
					if err != nil {
						t.Fatal(err)
					}
					if bytes.Contains(rendered, []byte("${")) {
						t.Fatal("rendered template contains unresolved variables")
					}
					objects := readManifests(t, path, rendered)
					checkClusterTemplate(t, objects, name, version, socket,
						clusterv1.APIEndpoint{Host: host, Port: int32(port)}, endpointType, tc.controlPlane, tc.mds)
				})
			}
		})
	}
}

func checkClusterTemplate(t *testing.T, objects map[string]manifest, name, version, socket string, endpoint clusterv1.APIEndpoint, endpointType string, cpCount, mdCount int) {
	t.Helper()
	clusterAPI := clusterv1.GroupVersion.String()
	infraAPI := capkkinfrav1beta1.SchemeGroupVersion.String()
	cpAPI := kubeadmcpv1beta1.GroupVersion.String()
	bootstrapAPI := kubeadmv1.GroupVersion.String()
	cluster := decodeObject[clusterv1.Cluster](t, objects, "Cluster/"+name, clusterAPI)
	infra := decodeObject[capkkinfrav1beta1.KKCluster](t, objects, "KKCluster/"+name, infraAPI)
	cp := decodeObject[kubeadmcpv1beta1.KubeadmControlPlane](t, objects, "KubeadmControlPlane/"+name+"-control-plane", cpAPI)
	clusterNS := cluster.Namespace
	checkRef := func(ref *corev1.ObjectReference, api, kind, target string) {
		t.Helper()
		obj, exists := objects[kind+"/"+target]
		if ref == nil || ref.APIVersion != api || ref.Kind != kind || ref.Name != target ||
			!exists || obj.APIVersion != api || obj.Metadata.Namespace != clusterNS ||
			ref.Namespace != "" && ref.Namespace != clusterNS {
			t.Errorf("expected a reference to %s %s/%s in the Cluster namespace, got %+v", api, kind, target, ref)
		}
	}
	checkRef(cluster.Spec.InfrastructureRef, infraAPI, "KKCluster", infra.Name)
	checkRef(cluster.Spec.ControlPlaneRef, cpAPI, "KubeadmControlPlane", cp.Name)
	checkRef(&cp.Spec.MachineTemplate.InfrastructureRef, infraAPI, "KKMachineTemplate", cp.Name)
	if _, err := netip.ParseAddr(endpoint.Host); err != nil || cluster.Spec.ControlPlaneEndpoint != endpoint ||
		infra.Spec.ControlPlaneEndpoint != endpoint || string(infra.Spec.ControlPlaneEndpointType) != endpointType {
		t.Errorf("expected endpoint %v on the Cluster and KKCluster with type %q", endpoint, endpointType)
	}
	if cp.Spec.Replicas == nil || int(*cp.Spec.Replicas) != cpCount || cp.Spec.Version != version {
		t.Errorf("%s: expected %d control planes on %s", cp.Name, cpCount, version)
	}
	kubeadm := cp.Spec.KubeadmConfigSpec
	if kubeadm.InitConfiguration == nil || kubeadm.JoinConfiguration == nil ||
		kubeadm.InitConfiguration.NodeRegistration.CRISocket != socket ||
		kubeadm.JoinConfiguration.NodeRegistration.CRISocket != socket {
		t.Errorf("%s: expected %s in init and join configurations", cp.Name, socket)
	}
	checkMachineTemplate(t, objects, cp.Name, "control-plane")

	if len(infra.Spec.InventoryHosts) < cpCount+mdCount {
		t.Errorf("%s: inventory has fewer hosts than replicas", name)
	}
	names, addresses, secrets := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, host := range infra.Spec.InventoryHosts {
		conn := host.Connector
		if len(validation.IsDNS1123Subdomain(host.Name)) != 0 || names[host.Name] || addresses[conn.Host] ||
			conn.Type != "ssh" || conn.Host == "" || conn.Port != 22 || conn.User == "" || conn.Password != "" || conn.PrivateKey != "" {
			t.Errorf("%s: expected a unique SSH target on port 22 with no inline credentials", host.Name)
		}
		ref := conn.SecretRef
		if ref == nil || len(validation.IsDNS1123Subdomain(ref.Name)) != 0 || secrets[ref.Name] ||
			(ref.PasswordKey == "") == (ref.PrivateKeyKey == "") ||
			len(validation.IsConfigMapKey(ref.PasswordKey+ref.PrivateKeyKey)) != 0 {
			t.Errorf("%s: expected a per-host, same-namespace Secret reference with one credential key", host.Name)
		} else {
			secrets[ref.Name] = true
		}
		names[host.Name], addresses[conn.Host] = true, true
	}
	checkComponents(t, infra)

	selectors := make([]metav1.LabelSelector, mdCount)
	mdLabels := make([]labels.Set, mdCount)
	for i := range mdCount {
		mdName := fmt.Sprintf("%s-md-%d", name, i)
		md := decodeObject[clusterv1.MachineDeployment](t, objects, "MachineDeployment/"+mdName, clusterAPI)
		if md.Namespace != clusterNS || md.Spec.ClusterName != name || md.Spec.Template.Spec.ClusterName != name ||
			md.Spec.Replicas == nil || *md.Spec.Replicas != 1 || md.Spec.Template.Spec.Version == nil || *md.Spec.Template.Spec.Version != version {
			t.Errorf("%s: expected one worker on %s in Cluster %s", mdName, version, name)
		}
		checkRef(&md.Spec.Template.Spec.InfrastructureRef, infraAPI, "KKMachineTemplate", mdName)
		checkRef(md.Spec.Template.Spec.Bootstrap.ConfigRef, bootstrapAPI, "KubeadmConfigTemplate", mdName)
		checkMachineTemplate(t, objects, mdName, "worker")
		bootstrap := decodeObject[kubeadmv1.KubeadmConfigTemplate](t, objects, "KubeadmConfigTemplate/"+mdName, bootstrapAPI)
		join := bootstrap.Spec.Template.Spec.JoinConfiguration
		if join == nil || join.NodeRegistration.CRISocket != socket {
			t.Fatalf("%s: expected %s in worker join configuration", mdName, socket)
		}
		if i == 1 && !slices.ContainsFunc(join.NodeRegistration.Taints, func(taint corev1.Taint) bool {
			return taint.Key == "dedicated" && taint.Value == "workloads" && taint.Effect == corev1.TaintEffectNoSchedule
		}) {
			t.Errorf("%s: missing the dedicated workload taint", mdName)
		}
		selectors[i], mdLabels[i] = md.Spec.Selector, md.Spec.Template.Labels
	}
	for i, selector := range selectors {
		checkPoolSelector(t, selector, mdLabels, i)
	}
	expectedObjects := 4 + 3*mdCount
	if mdCount == 2 {
		mhc := decodeObject[clusterv1.MachineHealthCheck](t, objects, "MachineHealthCheck/"+name+"-md-0", clusterAPI)
		//nolint:staticcheck // v1beta1 MachineHealthCheck template validates maxUnhealthy.
		if mhc.Spec.ClusterName != name || mhc.Namespace != clusterNS || mhc.Spec.MaxUnhealthy == nil ||
			mhc.Spec.MaxUnhealthy.IntValue() != 1 || len(mhc.Spec.UnhealthyConditions) != 2 {
			t.Error("expected a MachineHealthCheck scoped to the Cluster with one allowed unhealthy machine")
		}
		checkPoolSelector(t, mhc.Spec.Selector, mdLabels, 0)
		expectedObjects++
	}
	if len(objects) != expectedObjects {
		t.Errorf("expected %d template objects, found %d", expectedObjects, len(objects))
	}
}

func checkPoolSelector(t *testing.T, selector metav1.LabelSelector, pools []labels.Set, index int) {
	t.Helper()
	sel, err := metav1.LabelSelectorAsSelector(&selector)
	if err != nil || sel.Empty() {
		t.Fatalf("expected a non-empty Machine selector for worker pool %d, got %v", index, err)
	}
	for i, pool := range pools {
		if sel.Matches(pool) != (i == index) {
			t.Errorf("selector for worker pool %d matched pool %d incorrectly", index, i)
		}
	}
}

func checkMachineTemplate(t *testing.T, objects map[string]manifest, name, role string) {
	t.Helper()
	machine := decodeObject[capkkinfrav1beta1.KKMachineTemplate](t, objects, "KKMachineTemplate/"+name, capkkinfrav1beta1.SchemeGroupVersion.String())
	spec := machine.Spec.Template.Spec
	var config map[string]json.RawMessage
	var cri struct {
		Manager string `json:"container_manager"`
	}
	if err := json.Unmarshal(spec.Config.Raw, &config); err != nil || len(config) != 1 {
		t.Fatalf("%s: expected only CRI configuration at machine scope", name)
	}
	if err := json.Unmarshal(config["cri"], &cri); err != nil || cri.Manager != "containerd" || !slices.Equal(spec.Roles, []string{role}) {
		t.Errorf("%s: expected the %s role and containerd runtime", name, role)
	}
}

func checkComponents(t *testing.T, infra capkkinfrav1beta1.KKCluster) {
	t.Helper()
	components := infra.Spec.Components
	if components == nil || components.CNI == nil || components.StorageClass == nil || components.NodeLabelPolicy == nil {
		t.Fatal("expected CNI, StorageClass and nodeLabelPolicy at KKCluster scope")
	}
	var cni struct {
		Type string `json:"type"`
	}
	var storage struct {
		Local struct {
			Enabled bool `json:"enabled"`
			Default bool `json:"default"`
		} `json:"local"`
	}
	if err := json.Unmarshal(components.CNI.Raw, &cni); err != nil || cni.Type != "calico" {
		t.Errorf("expected calico CNI, got %s", components.CNI.Raw)
	}
	if err := json.Unmarshal(components.StorageClass.Raw, &storage); err != nil || !storage.Local.Enabled || !storage.Local.Default {
		t.Errorf("expected the default local StorageClass, got %s", components.StorageClass.Raw)
	}
	if components.NodeLabelPolicy.RemoveControlPlaneTaintForWorkers {
		t.Error("expected the node label policy to retain the control-plane taint")
	}
}

func TestCAPKKReleaseVerificationScript(t *testing.T) {
	run := func(t *testing.T, path, wantError string) {
		t.Helper()
		args := []string{}
		if path != "" {
			args = append(args, path)
		}
		cmd := exec.Command(filepath.Join(repoRoot, "hack/verify-capkk-release.sh"), args...)
		out, err := cmd.CombinedOutput()
		if wantError == "" && err != nil {
			t.Fatalf("verifier failed: %v\n%s", err, out)
		}
		if wantError != "" && (err == nil || !strings.Contains(string(out), wantError)) {
			t.Fatalf("expected verifier to reject %q: %v\n%s", wantError, err, out)
		}
	}
	t.Run("checked-in manifests", func(t *testing.T) {
		run(t, "", "")
	})
	t.Run("rendered manifests", func(t *testing.T) {
		run(t, renderedComponents(t, "", nil, ""), "")
	})
	for _, manager := range []string{capkkManager, kkManager} {
		for _, tc := range []struct {
			name  string
			image *string
		}{
			{"missing image", nil},
			{"empty image", ptr.To("")},
			{"placeholder image", ptr.To("executor-image:v4.1.0")},
			{"unsubstituted image", ptr.To("${KK_EXECUTOR_IMG}:${TAG}")},
			{"latest image", ptr.To("registry.example.org/kubekey/executor:latest")},
		} {
			t.Run(manager+"/"+tc.name, func(t *testing.T) {
				run(t, renderedComponents(t, manager, tc.image, ""), manager+": EXECUTOR_IMAGE")
			})
		}
	}
	t.Run("missing validating webhook CA injection", func(t *testing.T) {
		run(t, renderedComponents(t, "", nil, "validate-capkk"), "validate-capkk: expected "+caInjection)
	})
	t.Run("missing mutating webhook CA injection", func(t *testing.T) {
		run(t, renderedComponents(t, "", nil, "default-capkk"), "default-capkk: expected "+caInjection)
	})
}

func renderedComponents(t *testing.T, manager string, override *string, omitCA string) string {
	t.Helper()
	objects := readFiles(t, providerManifestPaths...)
	var output bytes.Buffer
	for _, key := range slices.Sorted(maps.Keys(objects)) {
		var obj any
		switch key {
		case "Deployment/" + capkkManager, "Deployment/" + kkManager:
			deploy := decodeObject[appsv1.Deployment](t, objects, key, appsv1.SchemeGroupVersion.String())
			for i := range deploy.Spec.Template.Spec.Containers {
				container := &deploy.Spec.Template.Spec.Containers[i]
				if container.Name != "controller-manager" {
					continue
				}
				for j, env := range container.Env {
					if env.Name != executorImage {
						continue
					}
					switch {
					case deploy.Name != manager:
						container.Env[j].Value = "registry.example.org/kubekey/executor:v4.1.0"
					case override == nil:
						container.Env = slices.Delete(container.Env, j, j+1)
					default:
						container.Env[j].Value = *override
					}
					break
				}
			}
			obj = deploy
		case "MutatingWebhookConfiguration/default-capkk":
			mutating := decodeObject[admissionv1.MutatingWebhookConfiguration](t, objects, key, admissionv1.SchemeGroupVersion.String())
			if omitCA != mutating.Name {
				mutating.Annotations = map[string]string{caInjection: caSource}
			} else {
				delete(mutating.Annotations, caInjection)
			}
			obj = mutating
		case "ValidatingWebhookConfiguration/validate-capkk":
			validating := decodeObject[admissionv1.ValidatingWebhookConfiguration](t, objects, key, admissionv1.SchemeGroupVersion.String())
			if omitCA != validating.Name {
				validating.Annotations = map[string]string{caInjection: caSource}
			} else {
				delete(validating.Annotations, caInjection)
			}
			obj = validating
		default:
			obj = json.RawMessage(objects[key].data)
		}
		doc, err := yaml.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		output.WriteString("---\n")
		output.Write(doc)
	}
	path := filepath.Join(t.TempDir(), "infrastructure-components.yaml")
	if err := os.WriteFile(path, output.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
