package infrastructure

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/secret"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/yaml"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

const (
	componentCNI           = "cni"
	componentStorage       = "storage_class"
	componentIdentityLabel = "infrastructure.cluster.x-k8s.io/component-attempt"
	componentKubeconfigKey = "kubeconfig"
	componentTokenTTL      = core.ComponentDeadline
	componentPoll          = 15 * time.Second
	componentMaxRetries    = 3
)

// WorkloadClusterClientFactory is the controller-only connection to a workload API.
type WorkloadClusterClientFactory interface {
	Connect(context.Context, *clusterv1.Cluster) (*WorkloadClusterAccess, error)
}

type WorkloadClusterAccess struct {
	Client     ctrlclient.Client
	Kubernetes kubernetes.Interface
	Config     *rest.Config
}

type kubeconfigWorkloadFactory struct {
	reader ctrlclient.Reader
	scheme *runtime.Scheme
}

func (f kubeconfigWorkloadFactory) Connect(ctx context.Context, cluster *clusterv1.Cluster) (*WorkloadClusterAccess, error) {
	src := &corev1.Secret{}
	if err := f.reader.Get(ctx, ctrlclient.ObjectKey{Namespace: cluster.Namespace, Name: secret.Name(cluster.Name, secret.Kubeconfig)}, src); err != nil {
		return nil, err
	}
	owned := hasOwner(src, cluster)
	if !owned {
		if ref := cluster.Spec.ControlPlaneRef; refKind(ref, "controlplane.cluster.x-k8s.io", "KubeadmControlPlane") {
			cp, err := clusterReferencedObject(ctx, f.reader, cluster.Namespace, ref)
			if err != nil {
				return nil, err
			}
			owned = hasOwner(cp, cluster) && hasOwner(src, cp)
		}
	}
	if !owned || !src.DeletionTimestamp.IsZero() {
		return nil, errors.New("workload kubeconfig Secret ownership could not be verified")
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(src.Data[secret.KubeconfigDataName])
	if err != nil {
		return nil, errors.New("invalid workload kubeconfig")
	}
	server, err := url.Parse(cfg.Host)
	if err != nil || server.Scheme != "https" || server.User != nil || server.RawQuery != "" || server.Fragment != "" ||
		cfg.Insecure || len(cfg.CAData) == 0 || !strings.EqualFold(strings.TrimSuffix(server.Hostname(), "."), strings.TrimSuffix(cluster.Spec.ControlPlaneEndpoint.Host, ".")) ||
		(server.Port() != strconv.Itoa(int(cluster.Spec.ControlPlaneEndpoint.Port)) &&
			(server.Port() != "" || cluster.Spec.ControlPlaneEndpoint.Port != 443)) {
		return nil, errors.New("workload kubeconfig must use the verified HTTPS control plane endpoint and an embedded CA")
	}
	cfg.Timeout = 10 * time.Second
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("initialize workload Kubernetes client")
	}
	client, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: f.scheme})
	if err != nil {
		return nil, errors.New("initialize workload object client")
	}
	return &WorkloadClusterAccess{Client: client, Kubernetes: kube, Config: cfg}, nil
}

func (r *KKClusterReconciler) connectWorkload(ctx context.Context, cluster *clusterv1.Cluster) (*WorkloadClusterAccess, error) {
	factory := r.WorkloadFactory
	if factory == nil {
		factory = kubeconfigWorkloadFactory{reader: r.reader(), scheme: r.Scheme}
	}
	return factory.Connect(ctx, cluster)
}

func clusterReferencedObject(ctx context.Context, reader ctrlclient.Reader, namespace string, ref *corev1.ObjectReference) (*unstructured.Unstructured, error) {
	if ref == nil || ref.Name == "" || ref.Kind == "" || ref.Namespace != "" && ref.Namespace != namespace {
		return nil, errors.New("invalid same-namespace cluster reference")
	}
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gv.WithKind(ref.Kind))
	if err := reader.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: ref.Name}, obj); err != nil {
		return nil, err
	}
	if obj.GetUID() == "" || ref.UID != "" && ref.UID != obj.GetUID() {
		return nil, errors.Errorf("stale reference to %s %q", ref.Kind, ref.Name)
	}
	return obj, nil
}

type componentConfig struct {
	version, digest string
	values          map[string]any
}

func (r *KKClusterReconciler) clusterComponentConfigs(ctx context.Context, scope *clusterScope, machines []clusterMachine) (map[string]componentConfig, error) {
	version, err := r.componentKubeVersion(ctx, scope, machines)
	if err != nil {
		return nil, err
	}
	if version == "" {
		work, err := r.connectWorkload(ctx, scope.Cluster)
		if err != nil {
			return nil, nil
		}
		version, err = workloadVersion(ctx, work)
		if err != nil || version == "" {
			return nil, nil
		}
	}

	overrides := make(map[string]any)
	if components := scope.KKCluster.Spec.Components; components != nil {
		for name, raw := range map[string]*runtime.RawExtension{componentCNI: components.CNI, componentStorage: components.StorageClass} {
			if raw != nil {
				cfg, err := decodeComponentConfig(raw.Raw)
				if err != nil {
					return nil, errors.Wrapf(err, "invalid %s overrides", name)
				}
				overrides[name] = cfg
			}
		}
	}
	templates := make(map[string]map[string]any)
	if err := r.readComponentTemplates(ctx, scope, templates); err != nil {
		return nil, err
	}
	// The actual Machines carry the template revision used to create them.
	for _, pair := range machines {
		if pair.infra == nil || !pair.machine.DeletionTimestamp.IsZero() || len(pair.infra.Spec.Config.Raw) == 0 {
			continue
		}
		cfg, err := decodeComponentConfig(pair.infra.Spec.Config.Raw)
		if err != nil {
			return nil, errors.Wrapf(err, "invalid legacy config in KKMachine %q", pair.infra.Name)
		}
		templates["KKMachine/"+pair.infra.Name] = cfg
	}
	pods, services := []string(nil), []string(nil)
	if net := scope.Cluster.Spec.ClusterNetwork; net != nil {
		if net.Pods != nil {
			pods = net.Pods.CIDRBlocks
		}
		if net.Services != nil {
			services = net.Services.CIDRBlocks
		}
	}
	cfg, err := converter.ConvertAndMergeCAPKKConfig(converter.CAPKKConfigInput{
		KubeVersion: version, ClusterName: scope.Name, Overrides: overrides, ComponentTemplates: templates,
		// Shared config validation expects a node socket. Cluster components
		// only consume the CNI, storage, and artifact settings.
		PodCIDRs: pods, ServiceCIDRs: services, CRISocket: "unix:///run/containerd/containerd.sock",
	})
	if err != nil {
		return nil, err
	}
	desired := make(map[string]componentConfig)
	for _, name := range []string{componentCNI, componentStorage} {
		section, _, err := unstructured.NestedMap(cfg.Config, name)
		if err != nil {
			return nil, err
		}
		compVersion, err := componentVersion(name, section)
		if err != nil {
			return nil, err
		}
		if compVersion == "" {
			continue
		}
		values := map[string]any{name: section}
		for _, key := range []string{"image_registry", "download", "kubernetes"} {
			if val, ok := cfg.Config[key]; ok {
				values[key] = val
			}
		}
		digest, err := converter.ComputeComponentConfigDigest(name, compVersion, values)
		if err != nil {
			return nil, err
		}
		desired[name] = componentConfig{version: compVersion, digest: digest, values: values}
	}
	return desired, nil
}

func workloadVersion(ctx context.Context, work *WorkloadClusterAccess) (string, error) {
	server, err := discovery.ToServerVersionInterfaceWithContext(work.Kubernetes.Discovery()).ServerVersionWithContext(ctx)
	if err != nil {
		return "", err
	}
	return server.GitVersion, nil
}

func (r *KKClusterReconciler) readComponentTemplates(ctx context.Context, scope *clusterScope, templates map[string]map[string]any) error {
	var refs []corev1.ObjectReference
	mds := &clusterv1.MachineDeploymentList{}
	if err := r.reader().List(ctx, mds, ctrlclient.InNamespace(scope.Namespace)); err != nil {
		return errors.Wrap(err, "list component configuration templates")
	}
	for _, md := range mds.Items {
		if md.Spec.ClusterName == scope.Name && md.DeletionTimestamp.IsZero() && hasOwner(&md, scope.Cluster) {
			refs = append(refs, md.Spec.Template.Spec.InfrastructureRef)
		}
	}
	if ref := scope.Cluster.Spec.ControlPlaneRef; refKind(ref, "controlplane.cluster.x-k8s.io", "KubeadmControlPlane") {
		cp, err := clusterReferencedObject(ctx, r.reader(), scope.Namespace, ref)
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		if cp != nil && hasOwner(cp, scope.Cluster) {
			data, found, err := unstructured.NestedMap(cp.Object, "spec", "machineTemplate", "infrastructureRef")
			if err != nil {
				return err
			}
			if found {
				var infra corev1.ObjectReference
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(data, &infra); err != nil {
					return errors.Wrap(err, "read control plane infrastructure template reference")
				}
				refs = append(refs, infra)
			}
		}
	}
	for _, ref := range refs {
		gvk := capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKMachineTemplate")
		if !refKind(&ref, gvk.Group, gvk.Kind) {
			continue
		}
		template := &capkkinfrav1beta1.KKMachineTemplate{}
		if ref.Name == "" || ref.Namespace != "" && ref.Namespace != scope.Namespace {
			return errors.New("invalid same-namespace KKMachineTemplate reference")
		}
		if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: ref.Name}, template); err != nil {
			return errors.Wrap(err, "read KKMachineTemplate component configuration")
		}
		if !objectRefMatches(&ref, template, gvk) {
			return errors.Errorf("stale reference to KKMachineTemplate %q", ref.Name)
		}
		if raw := template.Spec.Template.Spec.Config.Raw; len(raw) != 0 {
			cfg, err := decodeComponentConfig(raw)
			if err != nil {
				return errors.Wrapf(err, "invalid legacy config in KKMachineTemplate %q", ref.Name)
			}
			templates["KKMachineTemplate/"+ref.Name] = cfg
		}
	}
	return nil
}

func decodeComponentConfig(data []byte) (map[string]any, error) {
	var cfg map[string]any
	if err := yaml.UnmarshalStrict(data, &cfg); err != nil || cfg == nil {
		return nil, errors.New("configuration must be an object with unique keys")
	}
	return cfg, nil
}

func (r *KKClusterReconciler) componentKubeVersion(ctx context.Context, scope *clusterScope, machines []clusterMachine) (string, error) {
	if ref := scope.Cluster.Spec.ControlPlaneRef; refKind(ref, "controlplane.cluster.x-k8s.io", "KubeadmControlPlane") {
		cp, err := clusterReferencedObject(ctx, r.reader(), scope.Namespace, ref)
		if err != nil && !apierrors.IsNotFound(err) {
			return "", err
		}
		if cp != nil && hasOwner(cp, scope.Cluster) {
			version, _, err := unstructured.NestedString(cp.Object, "spec", "version")
			return version, err
		}
	}
	var cpVersion, otherVersion string
	for _, pair := range machines {
		m := pair.machine
		if pair.infra == nil || m.Spec.Version == nil || !m.DeletionTimestamp.IsZero() {
			continue
		}
		version := *m.Spec.Version
		if _, controlPlane := m.Labels[clusterv1.MachineControlPlaneLabel]; controlPlane && compareComponentVersions(version, cpVersion) > 0 {
			cpVersion = version
		}
		if compareComponentVersions(version, otherVersion) > 0 {
			otherVersion = version
		}
	}
	if cpVersion != "" {
		return cpVersion, nil
	}
	return otherVersion, nil
}

func componentVersion(name string, cfg map[string]any) (string, error) {
	if name == componentCNI {
		kind, _, err := unstructured.NestedString(cfg, "type")
		if err != nil || kind == "" || kind == "none" || kind == "other" {
			return "", err
		}
		version, _, err := unstructured.NestedString(cfg, kind+"_version")
		if err != nil || version == "" {
			return "", errors.Errorf("cni.%s_version must be set", kind)
		}
		return version, nil
	}
	var versions []string
	for _, backend := range []string{"local", "nfs"} {
		enabled, _, err := unstructured.NestedBool(cfg, backend, "enabled")
		if err != nil {
			return "", err
		}
		if enabled {
			field := "localpv_provisioner_version"
			if backend == "nfs" {
				field = "nfs_provisioner_version"
			}
			version, _, err := unstructured.NestedString(cfg, field)
			if err != nil || version == "" {
				return "", errors.Errorf("storage_class.%s must be set", field)
			}
			versions = append(versions, version)
		}
	}
	return strings.Join(versions, "+"), nil
}

type componentPermissions struct {
	namespace           string
	namespaced, cluster []rbacv1.PolicyRule
	flannel             bool
}

func componentPolicy(name string, cfg componentConfig) (componentPermissions, error) {
	write := []string{"get", "create", "update", "patch", "delete"}
	rule := func(group string, resources ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: resources, Verbs: write}
	}
	release := rule("", "configmaps")
	release.Verbs = append(slices.Clone(write), "list")
	p := componentPermissions{namespaced: []rbacv1.PolicyRule{release, rule("", "serviceaccounts")}}
	addRBAC := func(role string) {
		// Kubernetes' RBAC escalation checks still apply to role and binding
		// writes. The executor receives neither bind nor escalate.
		for _, resource := range []string{"clusterroles", "clusterrolebindings"} {
			existing := rule(rbacv1.GroupName, resource)
			existing.Verbs = []string{"get", "update", "patch", "delete"}
			existing.ResourceNames = []string{role}
			create := rule(rbacv1.GroupName, resource)
			create.Verbs = []string{"create"}
			p.cluster = append(p.cluster, existing, create)
		}
	}
	if name == componentCNI {
		cfgMap, _, _ := unstructured.NestedMap(cfg.values, componentCNI)
		if multi, _, _ := unstructured.NestedString(cfgMap, "multi_cni"); multi != "" && multi != "none" {
			return p, errors.New("multi_cni has no scoped component access profile")
		}
		switch cfgMap["type"] {
		case "flannel":
			if !slices.Contains([]string{"v0.27.4", "v0.28.9"}, cfg.version) {
				return p, errors.Errorf("no scoped Flannel access profile for version %q", cfg.version)
			}
			p.namespace, p.flannel = "kube-flannel", true
			p.namespaced = append(p.namespaced, rule("apps", "daemonsets"))
			p.cluster = append(p.cluster,
				rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}},
				rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", "list", "watch"}},
				rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes/status"}, Verbs: []string{"patch", "update"}})
			addRBAC("flannel")
		case "calico":
			if !slices.Contains([]string{"v3.25.2", "v3.26.5", "v3.28.5", "v3.29.7", "v3.30.7", "v3.31.7", "v3.32.2"}, cfg.version) {
				return p, errors.Errorf("no scoped Calico access profile for version %q", cfg.version)
			}
			p.namespace = "tigera-operator"
			p.namespaced = append(p.namespaced, rule("apps", "deployments"), rule(rbacv1.GroupName, "roles", "rolebindings"))
			p.cluster = append(p.cluster, rule("operator.tigera.io", "installations", "apiservers"),
				rbacv1.PolicyRule{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"},
					Verbs: []string{"get", "list", "watch", "create", "patch", "update"}})
			addRBAC("tigera-operator")
		default:
			return p, errors.New("CNI type has no scoped component access profile")
		}
	} else {
		if cfg.version != "4.4.0" || cfg.values[componentStorage] == nil {
			return p, errors.Errorf("no scoped storage access profile for version %q", cfg.version)
		}
		local, _, _ := unstructured.NestedBool(cfg.values, componentStorage, "local", "enabled")
		if !local {
			return p, errors.New("storage backend has no scoped component access profile")
		}
		p.namespace = "kube-system"
		p.namespaced = append(p.namespaced, rule("apps", "deployments"), rule(rbacv1.GroupName, "roles", "rolebindings"))
		p.cluster = append(p.cluster, rule("storage.k8s.io", "storageclasses"))
		addRBAC("localpv-provisioner")
	}
	return p, nil
}

func componentAttemptName(kk *capkkinfrav1beta1.KKCluster, component, digest string, attempt int32) string {
	hash := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%s/%d", kk.UID, component, digest, attempt))
	return fmt.Sprintf("capkk-%x", hash[:16])
}

func componentPlaybook(kk *capkkinfrav1beta1.KKCluster, component string, op capkkinfrav1beta1.ComponentOperationStatus, cfg componentConfig) (*kkcorev1.Playbook, error) {
	values := make(map[string]any, len(cfg.values)+5)
	for k, v := range cfg.values {
		values[k] = v
	}
	values["capkk_component"] = component
	values["capkk_component_version"] = cfg.version
	runtimeCfg := _const.LoadCAPKKRuntimeConfig()
	values["capkk_workcluster_kubeconfig"] = path.Join(runtimeCfg.KubeconfigPath, componentKubeconfigKey)
	values["capkk_helm_driver"] = "configmap"
	values["component_name"] = component
	values["operation_id"] = op.OperationID
	values["component_digest"] = op.InputDigest
	values["component_kubeconfig"] = values["capkk_workcluster_kubeconfig"]
	values[_const.Workdir] = runtimeCfg.WorkDir
	values["binary_dir"], values["capkk_binary_dir"] = runtimeCfg.BinaryDir, runtimeCfg.BinaryDir
	cfgData, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	name := op.PlaybookName
	pb := &kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kk.Namespace,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(kk, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKCluster"))}},
		Spec: kkcorev1.PlaybookSpec{
			Playbook:           _const.CAPKKPlaybookClusterComponents,
			Project:            kkcorev1.PlaybookProject{Addr: runtimeCfg.ProjectDir},
			Config:             kkcorev1.Config{Spec: runtime.RawExtension{Raw: cfgData}},
			ServiceAccountName: name,
			Volumes: []corev1.Volume{{Name: "workload-kubeconfig", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: name, Items: []corev1.KeyToPath{{Key: componentKubeconfigKey, Path: componentKubeconfigKey}}, DefaultMode: ptr.To[int32](0400),
			}}}},
			VolumeMounts: []corev1.VolumeMount{{Name: "workload-kubeconfig", MountPath: runtimeCfg.KubeconfigPath, ReadOnly: true}},
		},
	}
	for _, mount := range []struct{ name, path, claim string }{
		{"project", runtimeCfg.ProjectDir, _const.Getenv(_const.CapkkVolumeProject)},
		{"artifacts", runtimeCfg.BinaryDir, _const.Getenv(_const.CapkkVolumeBinary)},
	} {
		if mount.claim != "" {
			pb.Spec.Volumes = append(pb.Spec.Volumes, corev1.Volume{Name: mount.name, VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: mount.claim, ReadOnly: true},
			}})
			pb.Spec.VolumeMounts = append(pb.Spec.VolumeMounts, corev1.VolumeMount{Name: mount.name, MountPath: mount.path, ReadOnly: true})
		}
	}
	meta := &capkkinfrav1beta1.PlaybookCAPKKMetadata{
		OwnerKind: "KKCluster", OwnerName: kk.Name, OwnerUID: kk.UID, OperationID: op.OperationID, Action: component,
		InputDigest: op.InputDigest, Attempt: op.Attempt, TargetHost: _const.VariableLocalHost, StrictSingleTarget: true,
	}
	return pb, setManagedMetadata(pb, meta)
}

func matchesComponentPlaybook(pb *kkcorev1.Playbook, kk *capkkinfrav1beta1.KKCluster, name string, op capkkinfrav1beta1.ComponentOperationStatus) bool {
	m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	return pb.UID != "" && (op.PlaybookUID == "" || pb.UID == op.PlaybookUID) &&
		pb.Name == op.PlaybookName && kkcorev1.SourceOf(pb) == kkcorev1.SourceCapkk && ownerref.HasControllerOwner(pb, kk) &&
		m != nil && m.OwnerKind == "KKCluster" && m.OwnerName == kk.Name && m.OwnerUID == kk.UID &&
		m.OperationID == op.OperationID && m.Action == name && m.Attempt == op.Attempt && m.InputDigest == op.InputDigest
}

const componentExpiresAt = "infrastructure.cluster.x-k8s.io/token-expires-at"

// PrepareComponentAccess prepares isolated, revocable credentials for a
// persisted Playbook attempt. Only the short-lived kubeconfig leaves CAPKK.
func (r *KKClusterReconciler) PrepareComponentAccess(ctx context.Context, work *WorkloadClusterAccess, pb *kkcorev1.Playbook, cfg componentConfig, op *capkkinfrav1beta1.ComponentOperationStatus) error {
	attempt, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if err != nil {
		return err
	}
	if attempt == nil {
		return errAttemptIdentity
	}
	policy, err := componentPolicy(attempt.Action, cfg)
	if err != nil {
		return err
	}
	if err := prepareComponentNamespace(ctx, work.Client, policy); err != nil {
		return err
	}
	if attempt.Action == componentStorage {
		sc := &storagev1.StorageClass{}
		if err := work.Client.Get(ctx, ctrlclient.ObjectKey{Name: "openebs-hostpath"}, sc); err == nil {
			if sc.Annotations["meta.helm.sh/release-name"] != "localpv-provisioner" ||
				sc.Annotations["meta.helm.sh/release-namespace"] != policy.namespace || sc.Labels["app.kubernetes.io/managed-by"] != "Helm" {
				return errors.New("storage_class.local requires manual ownership migration for StorageClass openebs-hostpath")
			}
		} else if !apierrors.IsNotFound(err) {
			return err
		}
	}

	name := pb.Name
	meta := metav1.ObjectMeta{Name: name, Namespace: policy.namespace}
	global := metav1.ObjectMeta{Name: name}
	subject := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: policy.namespace}}
	roleRef := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name}
	clusterRoleRef := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
	workObjects := []ctrlclient.Object{
		&corev1.ServiceAccount{ObjectMeta: meta, AutomountServiceAccountToken: ptr.To(false)},
		&rbacv1.Role{ObjectMeta: meta, Rules: policy.namespaced},
		&rbacv1.RoleBinding{ObjectMeta: meta, Subjects: subject, RoleRef: roleRef},
		&rbacv1.ClusterRole{ObjectMeta: global, Rules: policy.cluster},
		&rbacv1.ClusterRoleBinding{ObjectMeta: global, Subjects: subject, RoleRef: clusterRoleRef},
	}
	for _, obj := range workObjects {
		if err := ensureComponentResource(ctx, work.Client, work.Client, obj, pb, op, "workload"); err != nil {
			return err
		}
	}

	mgmt := metav1.ObjectMeta{Name: name, Namespace: pb.Namespace}
	mgmtObjects := []ctrlclient.Object{
		&corev1.ServiceAccount{ObjectMeta: mgmt},
		&rbacv1.Role{ObjectMeta: mgmt, Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, Resources: []string{"playbooks"}, ResourceNames: []string{name}, Verbs: []string{"get"}},
			{APIGroups: []string{kkcorev1.SchemeGroupVersion.Group}, Resources: []string{"playbooks/status"}, ResourceNames: []string{name}, Verbs: []string{"get", "patch", "update"}},
		}},
		&rbacv1.RoleBinding{ObjectMeta: mgmt, Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: pb.Namespace}}, RoleRef: roleRef},
	}
	for _, obj := range mgmtObjects {
		if err := ensureComponentResource(ctx, r.Client, r.reader(), obj, pb, op, "management"); err != nil {
			return err
		}
	}

	tmp := &corev1.Secret{ObjectMeta: mgmt, Type: corev1.SecretTypeOpaque, Immutable: ptr.To(true)}
	err = r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(tmp), tmp)
	if err == nil {
		if err := recordComponentResource(r.Client, tmp, pb, op, "management"); err != nil {
			return err
		}
		return validateComponentSecret(tmp)
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	token, err := work.Kubernetes.CoreV1().ServiceAccounts(policy.namespace).CreateToken(ctx, name, &authv1.TokenRequest{
		Spec: authv1.TokenRequestSpec{ExpirationSeconds: ptr.To(int64(componentTokenTTL / time.Second))},
	}, metav1.CreateOptions{})
	if err != nil {
		logWorkloadError(ctx, err, "TokenRequest")
		return errors.New("workload TokenRequest failed")
	}
	if token.Status.Token == "" || !time.Now().Add(time.Minute).Before(token.Status.ExpirationTimestamp.Time) ||
		token.Status.ExpirationTimestamp.After(time.Now().Add(componentTokenTTL+time.Minute)) {
		return errors.New("workload TokenRequest returned an invalid token lifetime")
	}
	kubeconfig := clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"workload": {Server: work.Config.Host, CertificateAuthorityData: work.Config.CAData, TLSServerName: work.Config.ServerName}},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"component": {Token: token.Status.Token}},
		Contexts:       map[string]*clientcmdapi.Context{"component": {Cluster: "workload", AuthInfo: "component", Namespace: policy.namespace}},
		CurrentContext: "component",
	}
	data, err := clientcmd.Write(kubeconfig)
	if err != nil {
		return errors.New("serialize scoped component kubeconfig")
	}
	tmp = &corev1.Secret{ObjectMeta: mgmt, Type: corev1.SecretTypeOpaque, Immutable: ptr.To(true), Data: map[string][]byte{componentKubeconfigKey: data}}
	tmp.Annotations = map[string]string{componentExpiresAt: token.Status.ExpirationTimestamp.Format(time.RFC3339)}
	return ensureComponentResource(ctx, r.Client, r.reader(), tmp, pb, op, "management")
}

func prepareComponentNamespace(ctx context.Context, client ctrlclient.Client, policy componentPermissions) error {
	ns := &corev1.Namespace{}
	err := client.Get(ctx, ctrlclient.ObjectKey{Name: policy.namespace}, ns)
	if apierrors.IsNotFound(err) && policy.namespace != "kube-system" {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: policy.namespace}}
		if policy.flannel {
			ns.Labels = map[string]string{"pod-security.kubernetes.io/enforce": "privileged"}
		}
		return ctrlclient.IgnoreAlreadyExists(client.Create(ctx, ns))
	}
	if err != nil {
		return err
	}
	if !ns.DeletionTimestamp.IsZero() || policy.flannel && ns.Labels["pod-security.kubernetes.io/enforce"] != "privileged" {
		return errors.Errorf("component namespace %q is terminating or has an incompatible pod security policy", ns.Name)
	}
	return nil
}

func ensureComponentResource(ctx context.Context, client ctrlclient.Client, reader ctrlclient.Reader, want ctrlclient.Object, pb *kkcorev1.Playbook, op *capkkinfrav1beta1.ComponentOperationStatus, cluster string) error {
	want.SetLabels(map[string]string{componentIdentityLabel: pb.Name})
	if cluster == "management" {
		want.SetOwnerReferences(pb.OwnerReferences)
	}
	obj := want.DeepCopyObject().(ctrlclient.Object)
	key := ctrlclient.ObjectKeyFromObject(want)
	if err := reader.Get(ctx, key, obj); apierrors.IsNotFound(err) {
		if err := client.Create(ctx, obj); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := recordComponentResource(client, obj, pb, op, cluster); err != nil {
		return err
	}
	var equal bool
	switch expected := want.(type) {
	case *corev1.ServiceAccount:
		actual := obj.(*corev1.ServiceAccount)
		equal = reflect.DeepEqual(expected.AutomountServiceAccountToken, actual.AutomountServiceAccountToken) &&
			len(actual.ImagePullSecrets) == 0 && len(actual.Secrets) == 0
	case *rbacv1.Role:
		equal = reflect.DeepEqual(expected.Rules, obj.(*rbacv1.Role).Rules)
	case *rbacv1.ClusterRole:
		actual := obj.(*rbacv1.ClusterRole)
		equal = actual.AggregationRule == nil && reflect.DeepEqual(expected.Rules, actual.Rules)
	case *rbacv1.RoleBinding:
		actual := obj.(*rbacv1.RoleBinding)
		equal = expected.RoleRef == actual.RoleRef && reflect.DeepEqual(expected.Subjects, actual.Subjects)
	case *rbacv1.ClusterRoleBinding:
		actual := obj.(*rbacv1.ClusterRoleBinding)
		equal = expected.RoleRef == actual.RoleRef && reflect.DeepEqual(expected.Subjects, actual.Subjects)
	case *corev1.Secret:
		return validateComponentSecret(obj.(*corev1.Secret))
	}
	if !equal {
		return errors.Errorf("authorization resource %q differs from the expected attempt configuration", key)
	}
	return nil
}

func validateComponentSecret(obj *corev1.Secret) error {
	expires, err := time.Parse(time.RFC3339, obj.Annotations[componentExpiresAt])
	if err != nil || !expires.After(time.Now().Add(time.Minute)) || !ptr.Deref(obj.Immutable, false) ||
		obj.Type != corev1.SecretTypeOpaque || len(obj.Data) != 1 || len(obj.Data[componentKubeconfigKey]) == 0 {
		return errors.New("scoped component kubeconfig is invalid or approaching expiry")
	}
	return nil
}

func matchesComponentResource(obj ctrlclient.Object, pb *kkcorev1.Playbook, cluster string) bool {
	switch obj.GetLabels()[componentIdentityLabel] {
	case pb.Name:
		if cluster != managementCluster {
			return true
		}
		owner, expected := metav1.GetControllerOfNoCopy(obj), metav1.GetControllerOfNoCopy(pb)
		return owner != nil && expected != nil && owner.UID == expected.UID && owner.Name == expected.Name &&
			owner.Kind == expected.Kind && inAPIGroup(owner.APIVersion, capkkinfrav1beta1.SchemeGroupVersion.Group)
	case string(pb.UID):
		return pb.UID != "" && (cluster != managementCluster || ownerref.HasControllerOwner(obj, pb))
	default:
		return false
	}
}

func recordComponentResource(client ctrlclient.Client, obj ctrlclient.Object, pb *kkcorev1.Playbook, op *capkkinfrav1beta1.ComponentOperationStatus, cluster string) error {
	if obj.GetUID() == "" || !matchesComponentResource(obj, pb, cluster) || !obj.GetDeletionTimestamp().IsZero() {
		return errors.Errorf("authorization resource %q has unexpected ownership", ctrlclient.ObjectKeyFromObject(obj))
	}
	gvk, err := apiutil.GVKForObject(obj, client.Scheme())
	if err != nil {
		return err
	}
	ref := capkkinfrav1beta1.PendingRevocationRef{OperationID: op.OperationID, Attempt: op.Attempt, PlaybookUID: pb.UID,
		Cluster: cluster, APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind, Namespace: obj.GetNamespace(), Name: obj.GetName(), UID: obj.GetUID()}
	for _, existing := range op.PendingRevocations {
		if existing.Cluster == ref.Cluster && existing.Kind == ref.Kind && existing.Name == ref.Name && existing.Namespace == ref.Namespace {
			if existing != ref {
				return errors.New("authorization resource identity changed during the attempt")
			}
			return nil
		}
	}
	op.PendingRevocations = append(op.PendingRevocations, ref)
	return nil
}

func (r *KKClusterReconciler) revokeComponentAccess(ctx context.Context, scope *clusterScope, op *capkkinfrav1beta1.ComponentOperationStatus) error {
	var work *WorkloadClusterAccess
	var errs []error
	var remaining []capkkinfrav1beta1.PendingRevocationRef
	// Remove grants before deleting the token and the identities they authorize.
	refs := slices.Clone(op.PendingRevocations)
	slices.SortStableFunc(refs, func(a, b capkkinfrav1beta1.PendingRevocationRef) int {
		order := func(kind string) int {
			switch kind {
			case "RoleBinding", "ClusterRoleBinding":
				return 0
			case "Secret":
				return 1
			case "ServiceAccount":
				return 2
			default:
				return 3
			}
		}
		return order(a.Kind) - order(b.Kind)
	})
	for _, ref := range refs {
		client, reader := r.Client, r.reader()
		var err error
		switch ref.Cluster {
		case "workload":
			if work == nil {
				work, err = r.connectWorkload(ctx, scope.Cluster)
			}
			if err == nil {
				client, reader = work.Client, work.Client
			}
		case "management":
		default:
			err = errors.New("unknown revocation cluster")
		}
		if err == nil {
			err = revokeComponentResource(ctx, client, reader, scope.KKCluster, op, ref)
		}
		if err != nil {
			remaining = append(remaining, ref)
			errs = append(errs, err)
		}
	}
	op.PendingRevocations = remaining
	return errors.Join(errs...)
}

func revokeComponentResource(ctx context.Context, client ctrlclient.Client, reader ctrlclient.Reader, kk *capkkinfrav1beta1.KKCluster, op *capkkinfrav1beta1.ComponentOperationStatus, ref capkkinfrav1beta1.PendingRevocationRef) error {
	if ref.UID == "" || ref.PlaybookUID != op.PlaybookUID || ref.OperationID != op.OperationID ||
		ref.Attempt != op.Attempt || ref.Name != op.PlaybookName {
		return errors.New("component revocation identity could not be verified")
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind))
	if err := reader.Get(ctx, ctrlclient.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, obj); err != nil {
		return ctrlclient.IgnoreNotFound(err)
	}
	if obj.GetUID() != ref.UID {
		// The old resource has gone. A same-name replacement is independent.
		return nil
	}
	if label := obj.GetLabels()[componentIdentityLabel]; label != op.PlaybookName && (ref.PlaybookUID == "" || label != string(ref.PlaybookUID)) {
		return errors.New("authorization resource no longer carries the attempt identity")
	}
	if ref.Cluster == "management" {
		owner := metav1.GetControllerOfNoCopy(obj)
		if !ownerref.HasControllerOwner(obj, kk) && (owner == nil || owner.Kind != "Playbook" || owner.Name != ref.Name || owner.UID != ref.PlaybookUID ||
			!inAPIGroup(owner.APIVersion, kkcorev1.SchemeGroupVersion.Group)) {
			return errors.New("management authorization resource owner changed")
		}
	}
	rv := obj.GetResourceVersion()
	if err := client.Delete(ctx, obj, ctrlclient.Preconditions{UID: &ref.UID, ResourceVersion: &rv}); ctrlclient.IgnoreNotFound(err) != nil {
		return err
	}
	err := reader.Get(ctx, ctrlclient.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, obj)
	if err == nil && obj.GetUID() == ref.UID {
		return errors.New("component authorization is still terminating")
	}
	return ctrlclient.IgnoreNotFound(err)
}

// Recover resource identities when preparation failed, including a Create
// whose response was lost before the controller could record its UID.
func (r *KKClusterReconciler) recoverComponentAccess(ctx context.Context, scope *clusterScope, pb *kkcorev1.Playbook, op *capkkinfrav1beta1.ComponentOperationStatus) error {
	identity := strings.Split(op.OperationID, "/")
	if len(identity) != 3 || identity[0] != pb.Name ||
		!slices.Contains([]string{"kube-flannel", "tigera-operator", "kube-system"}, identity[2]) {
		return errors.New("cannot recover component authorization without a persisted attempt identity")
	}
	work, err := r.connectWorkload(ctx, scope.Cluster)
	if err != nil {
		return errors.Join(errors.New("workload API is unavailable for authorization recovery"), r.revokeComponentAccess(ctx, scope, op))
	}
	for _, target := range []struct {
		cluster, namespace string
		client             ctrlclient.Client
		reader             ctrlclient.Reader
		objects            []ctrlclient.Object
	}{
		{"workload", identity[2], work.Client, work.Client, []ctrlclient.Object{
			&corev1.ServiceAccount{}, &rbacv1.Role{}, &rbacv1.RoleBinding{}, &rbacv1.ClusterRole{}, &rbacv1.ClusterRoleBinding{},
		}},
		{"management", pb.Namespace, r.Client, r.reader(), []ctrlclient.Object{
			&corev1.ServiceAccount{}, &rbacv1.Role{}, &rbacv1.RoleBinding{}, &corev1.Secret{},
		}},
	} {
		for _, obj := range target.objects {
			key := ctrlclient.ObjectKey{Namespace: target.namespace, Name: pb.Name}
			switch obj.(type) {
			case *rbacv1.ClusterRole, *rbacv1.ClusterRoleBinding:
				key.Namespace = ""
			}
			if err := target.reader.Get(ctx, key, obj); apierrors.IsNotFound(err) {
				continue
			} else if err != nil {
				return err
			}
			if !matchesComponentResource(obj, pb, target.cluster) {
				continue
			}
			if err := recordComponentResource(target.client, obj, pb, op, target.cluster); err != nil {
				return err
			}
		}
	}
	switch op.Phase {
	case "AccessFailed":
		op.Phase = "Failed"
	case "AccessCancelled":
		op.Phase = "Cancelled"
	}
	return nil
}

func (r *KKClusterReconciler) reconcileClusterComponents(ctx context.Context, scope *clusterScope, desired map[string]componentConfig, paused bool) (time.Duration, error) {
	status := &scope.KKCluster.Status
	if status.Components == nil {
		status.Components = make(map[string]capkkinfrav1beta1.ComponentOperationStatus)
	}
	var errs []error
	var issues []string
	var delay time.Duration
	var failed bool
	for _, name := range []string{componentCNI, componentStorage} {
		op, recorded := status.Components[name]
		cfg, wanted := desired[name]
		if !recorded && !wanted {
			continue
		}
		if desired != nil {
			op.DesiredVersion, op.DesiredDigest = cfg.version, cfg.digest
		}
		// Storage workloads need a functional pod network. CNI itself has no
		// dependency on Machine or Node readiness.
		start := !paused && scope.KKCluster.DeletionTimestamp.IsZero() && wanted
		if name == componentStorage && desired[componentCNI].digest != "" {
			start = start && status.Components[componentCNI].AppliedDigest == desired[componentCNI].digest
		}
		next, err := r.reconcileComponent(ctx, scope, name, cfg, &op, start)
		status.Components[name] = op
		if err != nil {
			errs = append(errs, errors.Wrapf(err, "reconcile %s component", name))
		}
		if next > 0 && (delay == 0 || next < delay) {
			delay = next
		}
		if op.FailureReason != "" {
			issues = append(issues, name+": "+op.FailureReason+": "+op.FailureMessage)
			failed = true
		} else if op.PlaybookName != "" || op.DesiredDigest != op.AppliedDigest && op.DesiredDigest != "" {
			issues = append(issues, name+": pending")
		}
	}
	condition := capkkinfrav1beta1.KKClusterComponentsReadyCondition
	switch {
	case failed:
		conditions.MarkFalse(scope.KKCluster, condition, capkkinfrav1beta1.KKClusterComponentsFailedReason, clusterv1.ConditionSeverityError, "%s", strings.Join(issues, "; "))
	case len(errs) != 0:
		conditions.MarkUnknown(scope.KKCluster, condition, "ComponentReadFailed", "Could not verify component operation state")
	case len(issues) != 0:
		conditions.MarkFalse(scope.KKCluster, condition, "WaitingForComponents", clusterv1.ConditionSeverityInfo, "%s", strings.Join(issues, "; "))
	case desired != nil:
		conditions.MarkTrue(scope.KKCluster, condition)
	}
	return delay, errors.Join(errs...)
}

func (r *KKClusterReconciler) reconcileComponent(ctx context.Context, scope *clusterScope, name string, cfg componentConfig, op *capkkinfrav1beta1.ComponentOperationStatus, start bool) (time.Duration, error) {
	if op.PlaybookName == "" {
		if !start || op.AppliedDigest == cfg.digest || op.Phase == "Unconfirmed" || len(op.PendingRevocations) != 0 {
			return 0, nil
		}
		if op.InputDigest != cfg.digest {
			op.RetryCount, op.NextRetryAt = 0, nil
		}
		if op.RetryCount >= componentMaxRetries {
			return 0, nil
		}
		if op.NextRetryAt != nil && time.Now().Before(op.NextRetryAt.Time) {
			return time.Until(op.NextRetryAt.Time), nil
		}
		policy, err := componentPolicy(name, cfg)
		if err != nil {
			op.InputDigest = cfg.digest
			op.RetryCount = componentMaxRetries
			op.FailureReason, op.FailureMessage = "UnsupportedComponentAccess", err.Error()
			return 0, nil
		}
		op.Attempt++
		op.PlaybookName = componentAttemptName(scope.KKCluster, name, cfg.digest, op.Attempt)
		op.OperationID = strings.Join([]string{op.PlaybookName, cfg.version, policy.namespace}, "/")
		op.PlaybookUID, op.InputDigest, op.Phase = "", cfg.digest, "Preparing"
		op.FailureReason, op.FailureMessage = "", ""
		return componentPoll, nil // Persist the intent before creating resources.
	}

	pb := &kkcorev1.Playbook{}
	key := ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: op.PlaybookName}
	err := r.reader().Get(ctx, key, pb)
	if apierrors.IsNotFound(err) {
		return r.prepareComponent(ctx, scope, name, cfg, op, start)
	}
	if err != nil {
		return 0, err
	}
	if !matchesComponentPlaybook(pb, scope.KKCluster, name, *op) {
		componentUnconfirmed(op, "Playbook identity differs from the persisted attempt")
		return componentPoll, r.revokeComponentAccess(ctx, scope, op)
	}
	if op.PlaybookUID == "" {
		recordComponentPlaybook(op, pb)
		return componentPoll, nil
	}
	if op.Phase == "Succeeded" || op.Phase == "Failed" || op.Phase == "Cancelled" || op.Phase == "Unconfirmed" {
		return r.finishComponent(ctx, scope, pb, op)
	}
	return r.observeComponent(ctx, scope, pb, op)
}

func recordComponentPlaybook(op *capkkinfrav1beta1.ComponentOperationStatus, pb *kkcorev1.Playbook) {
	op.PlaybookUID, op.Phase = pb.UID, "Running"
	for i := range op.PendingRevocations {
		op.PendingRevocations[i].PlaybookUID = pb.UID
	}
}

func (r *KKClusterReconciler) prepareComponent(ctx context.Context, scope *clusterScope, name string, cfg componentConfig,
	op *capkkinfrav1beta1.ComponentOperationStatus, start bool,
) (time.Duration, error) {
	identity := &kkcorev1.Playbook{ObjectMeta: metav1.ObjectMeta{Name: op.PlaybookName, Namespace: scope.Namespace, UID: op.PlaybookUID,
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(scope.KKCluster, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKCluster"))}}}
	stopping := !scope.Cluster.DeletionTimestamp.IsZero() || !scope.KKCluster.DeletionTimestamp.IsZero() || cfg.digest != "" && cfg.digest != op.InputDigest
	switch op.Phase {
	case "AccessFailed", "AccessCancelled":
		return componentPoll, r.recoverComponentAccess(ctx, scope, identity, op)
	case "Succeeded", "Failed", "Cancelled", "Unconfirmed":
		return r.finishComponent(ctx, scope, nil, op)
	}
	if op.PlaybookUID != "" {
		componentUnconfirmed(op, "The active Playbook disappeared")
		return componentPoll, nil
	}
	if stopping || !start && (op.Phase == "Prepared" || op.Phase == "Authorizing") {
		if op.Phase == "Authorizing" {
			op.Phase = "AccessCancelled"
		} else {
			op.Phase = "Cancelled"
		}
		return componentPoll, nil
	}
	if !start {
		return 0, nil
	}
	if err := executorpod.ValidateExecutorPodConfig(executorpod.LoadExecutorPodConfig()); err != nil {
		op.FailureReason, op.FailureMessage = "InvalidExecutorConfiguration", err.Error()
		return componentPoll, nil
	}
	if err := r.checkComponentAdmission(ctx); err != nil {
		op.FailureReason, op.FailureMessage = "AdmissionUnavailable", err.Error()
		return componentPoll, nil
	}
	if err := r.checkComponentOwner(ctx, scope, name, *op); err != nil {
		return componentPoll, err
	}
	want, err := componentPlaybook(scope.KKCluster, name, *op, cfg)
	if err != nil {
		return componentPoll, err
	}
	if err := validateAttemptMounts(want); err != nil {
		return componentPoll, err
	}
	if op.Phase == "Prepared" {
		if err := r.checkPreparedComponent(ctx, want, *op); err != nil {
			componentFailed(op, "ComponentCredentialUnavailable", err.Error())
			return componentPoll, nil
		}
		if err := r.checkComponentOwner(ctx, scope, name, *op); err != nil {
			return componentPoll, err
		}
		if err := r.Create(ctx, want); err != nil {
			return componentPoll, ctrlclient.IgnoreAlreadyExists(err)
		}
		recordComponentPlaybook(op, want)
		op.Phase = "Running"
		return componentPoll, nil
	}
	if op.Phase != "Authorizing" {
		op.Phase = "Authorizing"
		return componentPoll, nil
	}
	work, err := r.connectWorkload(ctx, scope.Cluster)
	if err == nil {
		_, err = workloadVersion(ctx, work)
	}
	if err != nil {
		logWorkloadError(ctx, err, "API readiness")
		op.FailureReason, op.FailureMessage = "WaitingForWorkloadAPI", "Workload Kubernetes API is unavailable"
		return componentPoll, nil
	}
	if err := r.PrepareComponentAccess(ctx, work, want, cfg, op); err != nil {
		logWorkloadError(ctx, err, "component access")
		componentFailed(op, "PrepareComponentAccessFailed", err.Error())
		op.Phase = "AccessFailed"
		return componentPoll, nil
	}
	op.Phase, op.FailureReason, op.FailureMessage = "Prepared", "", ""
	return componentPoll, nil
}

func (r *KKClusterReconciler) checkPreparedComponent(ctx context.Context, pb *kkcorev1.Playbook, op capkkinfrav1beta1.ComponentOperationStatus) error {
	var account, kubeconfig bool
	for _, ref := range op.PendingRevocations {
		if ref.Cluster != managementCluster {
			continue
		}
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind))
		if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, obj); err != nil {
			return err
		}
		if obj.GetUID() != ref.UID || !matchesComponentResource(obj, pb, managementCluster) || !obj.GetDeletionTimestamp().IsZero() {
			return errAttemptIdentity
		}
		switch ref.Kind {
		case "ServiceAccount":
			account = true
		case "Secret":
			tmp := &corev1.Secret{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, tmp); err != nil {
				return err
			}
			if err := validateComponentSecret(tmp); err != nil {
				return err
			}
			kubeconfig = true
		}
	}
	if !account || !kubeconfig {
		return errors.New("component authorization is incomplete")
	}
	return nil
}

func componentFailed(op *capkkinfrav1beta1.ComponentOperationStatus, reason, message string) {
	op.Phase, op.FailureReason, op.FailureMessage = "Failed", reason, message
	op.RetryCount++
	next := metav1.NewTime(time.Now().Add(componentPoll * time.Duration(1<<min(op.RetryCount-1, componentMaxRetries-1))))
	op.NextRetryAt = &next
}

func componentUnconfirmed(op *capkkinfrav1beta1.ComponentOperationStatus, message string) {
	op.Phase, op.FailureReason, op.FailureMessage = "Unconfirmed", "ComponentResultUnconfirmed", message
}

func (r *KKClusterReconciler) finishComponent(ctx context.Context, scope *clusterScope, pb *kkcorev1.Playbook, op *capkkinfrav1beta1.ComponentOperationStatus) (time.Duration, error) {
	var pod *corev1.Pod
	if pb != nil {
		if err := closeAttempt(ctx, r.Client, pb, op.Phase); err != nil {
			return componentPoll, err
		}
		var err error
		pod, err = readAttemptPod(ctx, r.reader(), pb)
		if err != nil {
			return componentPoll, errors.Join(err, r.revokeComponentAccess(ctx, scope, op))
		}
	}
	hadRevocations := len(op.PendingRevocations) != 0
	revokeErr := r.revokeComponentAccess(ctx, scope, op)
	if revokeErr != nil {
		logWorkloadError(ctx, revokeErr, "revoke component access")
		op.FailureReason, op.FailureMessage = "ComponentRevocationPending", "Could not revoke all temporary credentials"
	} else if op.FailureReason == "ComponentRevocationPending" {
		op.FailureReason, op.FailureMessage = "", ""
		if op.Phase == "Failed" {
			op.FailureReason, op.FailureMessage = "ComponentAttemptFailed", "Last component attempt failed"
		}
	}
	if pod != nil {
		if pod.DeletionTimestamp.IsZero() {
			return componentPoll, ctrlclient.IgnoreNotFound(r.Delete(ctx, pod, ctrlclient.Preconditions{UID: &pod.UID}))
		}
		return componentPoll, nil
	}
	if pb != nil {
		if _, creating := pb.Annotations[core.PlaybookPodCreatingAnnotation]; creating {
			return componentPoll, nil
		}
	}
	if hadRevocations || revokeErr != nil {
		return componentPoll, nil // Persist cleanup before removing the Playbook's protection.
	}
	if pb != nil && controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer) {
		before := pb.DeepCopy()
		controllerutil.RemoveFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer)
		if err := r.Patch(ctx, pb, ctrlclient.MergeFromWithOptions(before, ctrlclient.MergeFromWithOptimisticLock{})); err != nil {
			return 0, err
		}
	}
	if op.Phase != "Unconfirmed" || !scope.KKCluster.DeletionTimestamp.IsZero() || !scope.Cluster.DeletionTimestamp.IsZero() {
		op.PlaybookName, op.PlaybookUID = "", ""
		return componentPoll, nil
	}
	return 0, nil
}

func (r *KKClusterReconciler) observeComponent(ctx context.Context, scope *clusterScope, pb *kkcorev1.Playbook,
	op *capkkinfrav1beta1.ComponentOperationStatus,
) (time.Duration, error) {
	pod, err := readAttemptPod(ctx, r.reader(), pb)
	if err != nil {
		return componentPoll, err
	}
	expired := dispatchTimedOut(pb, time.Now(), componentTokenTTL)
	if terminalPlaybook(pb) && (pod == nil || podExited(pod) || expired) {
		if pb.Status.Phase == kkcorev1.PlaybookPhaseSucceeded && verifiedComponentResult(pb, op) {
			identity := strings.Split(op.OperationID, "/")
			now := metav1.Now()
			op.AppliedDigest, op.AppliedVersion, op.LastVerifiedAt = op.InputDigest, identity[1], &now
			op.Phase, op.FailureReason, op.FailureMessage = "Succeeded", "", ""
			op.RetryCount, op.NextRetryAt = 0, nil
		} else if !executionStarted(pb, pod) && pb.Status.FailureReason == "TransientFailure" {
			componentFailed(op, "ComponentExecutionFailed", "Executor failed before starting component changes")
		} else {
			componentUnconfirmed(op, "The executor did not report a verified component result")
		}
		return componentPoll, nil
	}
	if !pb.DeletionTimestamp.IsZero() || !scope.KKCluster.DeletionTimestamp.IsZero() ||
		!scope.Cluster.DeletionTimestamp.IsZero() || expired || pb.Annotations[dispatchCancelledAnnotation] != "" ||
		pod == nil && pb.Status.Phase == kkcorev1.PlaybookPhaseRunning {
		componentUnconfirmed(op, "Executor stopped without a verified component result")
		return componentPoll, nil
	}
	return componentPoll, nil
}

func verifiedComponentResult(pb *kkcorev1.Playbook, op *capkkinfrav1beta1.ComponentOperationStatus) bool {
	meta, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	identity := strings.Split(op.OperationID, "/")
	if err != nil || meta == nil || len(identity) != 3 || identity[0] != pb.Name || identity[1] == "" {
		return false
	}
	var res struct {
		OperationID string `json:"operationID"`
		Component   string `json:"component"`
		Version     string `json:"version"`
		Digest      string `json:"digest"`
		Verified    bool   `json:"verified"`
	}
	return json.Unmarshal(pb.Status.Result.Raw, &res) == nil && res.Verified && pb.Status.Statistics.Failed == 0 &&
		res.OperationID == op.OperationID && res.Component == meta.Action && res.Digest == op.InputDigest && res.Version == identity[1]
}

func (r *KKClusterReconciler) checkComponentOwner(ctx context.Context, scope *clusterScope, name string, op capkkinfrav1beta1.ComponentOperationStatus) error {
	cluster := &clusterv1.Cluster{}
	kk := &capkkinfrav1beta1.KKCluster{}
	if err := r.reader().Get(ctx, scope.NamespacedName, cluster); err != nil {
		return err
	}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(scope.KKCluster), kk); err != nil {
		return err
	}
	current := kk.Status.Components[name]
	if cluster.UID != scope.Cluster.UID || kk.UID != scope.KKCluster.UID || !clusterOwnsKKCluster(cluster, kk) ||
		clusterPaused(cluster, kk) || !cluster.DeletionTimestamp.IsZero() || !kk.DeletionTimestamp.IsZero() ||
		cluster.Generation != scope.Cluster.Generation || kk.Generation != scope.KKCluster.Generation ||
		current.OperationID != op.OperationID || current.Attempt != op.Attempt || current.InputDigest != op.InputDigest ||
		current.PlaybookUID != op.PlaybookUID || current.Phase != op.Phase {
		return errors.New("cluster ownership, pause state, or component operation changed")
	}
	return nil
}

func (r *KKClusterReconciler) checkComponentAdmission(ctx context.Context) error {
	cfg := &admissionv1.ValidatingWebhookConfiguration{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKey{Name: "validate-capkk"}, cfg); err != nil {
		return errors.New("managed Playbook status admission configuration is unavailable")
	}
	for _, hook := range cfg.Webhooks {
		service := hook.ClientConfig.Service
		if hook.Name != "status.playbook.capkk.kubesphere.io" || ptr.Deref(hook.FailurePolicy, admissionv1.Fail) != admissionv1.Fail ||
			service == nil || service.Name != "capkk-webhook-service" || service.Namespace != "capkk-system" ||
			ptr.Deref(service.Path, "") != "/validate-kubekey-kubesphere-io-v1-playbook-status" ||
			hook.ClientConfig.URL != nil || len(hook.ClientConfig.CABundle) == 0 || len(hook.MatchConditions) != 0 ||
			!slices.Contains(hook.AdmissionReviewVersions, "v1") || !emptySelector(hook.NamespaceSelector) || !emptySelector(hook.ObjectSelector) {
			continue
		}
		for _, rule := range hook.Rules {
			if slices.Contains(rule.Operations, admissionv1.Update) &&
				slices.Contains(rule.APIGroups, kkcorev1.SchemeGroupVersion.Group) &&
				slices.Contains(rule.APIVersions, kkcorev1.SchemeGroupVersion.Version) &&
				slices.Contains(rule.Resources, "playbooks/status") && ptr.Deref(rule.Scope, admissionv1.AllScopes) != admissionv1.ClusterScope {
				return nil
			}
		}
	}
	return errors.New("managed Playbook status admission rule does not match CAPKK")
}

func emptySelector(s *metav1.LabelSelector) bool {
	return s == nil || len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0
}

func compareComponentVersions(a, b string) int {
	av, err := semver.StrictNewVersion(strings.TrimPrefix(a, "v"))
	if err != nil {
		return -1
	}
	bv, err := semver.StrictNewVersion(strings.TrimPrefix(b, "v"))
	if err != nil {
		return 1
	}
	return av.Compare(bv)
}
