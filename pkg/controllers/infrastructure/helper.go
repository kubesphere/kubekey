package infrastructure

import (
	"context"
	"path"
	"sort"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
	clusterannotations "sigs.k8s.io/cluster-api/util/annotations"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

const (
	defaultGroupWorker  = "kube_worker"
	defaultClusterGroup = "k8s_cluster"
)

func getControlPlaneGroupName() string {
	return _const.Getenv(_const.CapkkGroupControlPlane)
}

func getWorkerGroupName() string {
	return _const.Getenv(_const.CapkkGroupWorker)
}

// the cluster resource in kubernetes. only contains the single resource for cluster.
type clusterScope struct {
	client ctrlclient.Client

	reconcile.Request
	Cluster      *clusterv1beta1.Cluster
	ControlPlane *unstructured.Unstructured
	// MachineDeployment is the first deployment in name order for legacy callers.
	MachineDeployment  *clusterv1beta1.MachineDeployment
	MachineDeployments []clusterv1beta1.MachineDeployment
	KKCluster          *capkkinfrav1beta1.KKCluster
	// Optional
	Inventory       *kkcorev1.Inventory
	inventorySpec   *capkkinfrav1beta1.InventoryCAPKKSpec
	inventoryStatus *capkkinfrav1beta1.InventoryCAPKKStatus
	// Optional
	*ownerref.PatchHelper
}

func newClusterScope(ctx context.Context, client ctrlclient.Client, clusterReq reconcile.Request) (*clusterScope, error) {
	var scope = &clusterScope{
		client:            client,
		Request:           clusterReq,
		Cluster:           &clusterv1beta1.Cluster{},
		ControlPlane:      &unstructured.Unstructured{},
		MachineDeployment: &clusterv1beta1.MachineDeployment{},
		KKCluster:         &capkkinfrav1beta1.KKCluster{},
		Inventory:         &kkcorev1.Inventory{},
	}
	if err := client.Get(ctx, scope.NamespacedName, scope.Cluster); err != nil {
		return scope, errors.Wrapf(err, "get Cluster %q", scope.NamespacedName)
	}
	if ref := scope.Cluster.Spec.InfrastructureRef; ref != nil {
		if ref.Namespace != "" && ref.Namespace != scope.Namespace {
			return scope, errors.New("KKCluster reference crosses namespaces")
		}
		if err := client.Get(ctx, ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: ref.Name}, scope.KKCluster); err != nil {
			return scope, errors.Wrapf(err, "get KKCluster for %q", scope.NamespacedName)
		}
		if ref.UID != "" && ref.UID != scope.KKCluster.UID {
			return scope, errors.New("KKCluster reference UID does not match")
		}
	}
	if ref := scope.Cluster.Spec.ControlPlaneRef; ref != nil {
		if ref.Namespace != "" && ref.Namespace != scope.Namespace {
			return scope, errors.New("control plane reference crosses namespaces")
		}
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil {
			return scope, errors.Wrap(err, "parse control plane group version")
		}
		scope.ControlPlane.SetGroupVersionKind(gv.WithKind(ref.Kind))
		if err := client.Get(ctx, ctrlclient.ObjectKey{Namespace: scope.Namespace, Name: ref.Name}, scope.ControlPlane); err != nil &&
			!apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
			return scope, errors.Wrapf(err, "get control plane for %q", scope.NamespacedName)
		}
	}
	mds := &clusterv1beta1.MachineDeploymentList{}
	if err := ownerref.GetObjectListFromOwner(ctx, client, scope.Cluster, mds, ctrlclient.InNamespace(scope.Namespace)); err != nil {
		return scope, err
	}
	sort.Slice(mds.Items, func(i, j int) bool { return mds.Items[i].Name < mds.Items[j].Name })
	scope.MachineDeployments = mds.Items
	if len(mds.Items) != 0 {
		scope.MachineDeployment = &scope.MachineDeployments[0]
	}
	if scope.KKCluster.UID != "" {
		invs := &kkcorev1.InventoryList{}
		if err := ownerref.GetObjectListFromOwner(ctx, client, scope.KKCluster, invs, ctrlclient.InNamespace(scope.Namespace)); err != nil {
			return scope, err
		}
		switch len(invs.Items) {
		case 0:
		case 1:
			scope.Inventory = &invs.Items[0]
		default:
			return scope, errors.New("multiple Inventories belong to the same KKCluster")
		}
	}

	return scope, nil
}

func (p *clusterScope) newPatchHelper(obj ...ctrlclient.Object) error {
	helper, err := ownerref.NewPatchHelper(p.client, obj...)
	if err != nil {
		return err
	}
	p.PatchHelper = helper

	return nil
}

func (p *clusterScope) isPaused() bool {
	return isMachinePaused(p.Cluster, p.KKCluster, nil)
}

func isMachinePaused(cluster *clusterv1beta1.Cluster, kkcluster *capkkinfrav1beta1.KKCluster, machine *capkkinfrav1beta1.KKMachine) bool {
	return cluster != nil && (cluster.Spec.Paused || clusterannotations.HasPaused(cluster)) ||
		kkcluster != nil && clusterannotations.HasPaused(kkcluster) ||
		machine != nil && clusterannotations.HasPaused(machine)
}

type executionMounts struct {
	playbook   string
	ssh        *capkkinfrav1beta1.InventoryHostSecretRef
	legacySSH  bool
	bootstrap  string
	kubeconfig string
}

// A caller without operation inputs receives only the shared project and artifact mounts.
func (p *clusterScope) getVolumeMounts(_ context.Context, forOperation ...executionMounts) ([]corev1.Volume, []corev1.VolumeMount) {
	cfg := _const.LoadCAPKKRuntimeConfig()
	volumeMounts := make([]corev1.VolumeMount, 0)
	volumes := make([]corev1.Volume, 0)

	if binaryPVC := _const.Getenv(_const.CapkkVolumeBinary); binaryPVC != "" {
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      "kubekey",
			MountPath: cfg.BinaryDir,
		})
		volumes = append(volumes, corev1.Volume{
			Name: "kubekey",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: binaryPVC,
				},
			},
		})
	}
	if projectPVC := _const.Getenv(_const.CapkkVolumeProject); projectPVC != "" {
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      "project",
			MountPath: cfg.ProjectDir,
			ReadOnly:  true,
		})
		volumes = append(volumes, corev1.Volume{
			Name: "project",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: projectPVC,
				},
			},
		})
	}
	if workdirPVC := _const.Getenv(_const.CapkkVolumeWorkdir); workdirPVC != "" && len(forOperation) == 0 {
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      "workdir",
			MountPath: cfg.WorkDir,
		})
		volumes = append(volumes, corev1.Volume{
			Name: "workdir",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: workdirPVC,
				},
			},
		})
	}

	if len(forOperation) == 0 {
		return volumes, volumeMounts
	}
	addSecret := func(name, path, secretName string, items []corev1.KeyToPath) {
		if secretName == "" {
			return
		}
		volumes = append(volumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: secretName, DefaultMode: ptr.To[int32](0400), Items: items,
			}},
		})
		volumeMounts = append(volumeMounts, corev1.VolumeMount{Name: name, MountPath: path, ReadOnly: true})
	}
	addSSH := func(m executionMounts) {
		if m.ssh == nil {
			return
		}
		dir := converter.CAPKKHostSecretMountDir(m.ssh.Name)
		if m.legacySSH {
			dir = _const.CAPKKLegacySSHDir
		}
		if key := m.ssh.PrivateKeyKey; key != "" {
			addSecret("ssh", dir, m.ssh.Name, []corev1.KeyToPath{{Key: key, Path: key}})
		}
	}
	m := forOperation[0]
	switch m.playbook {
	case _const.CAPKKPlaybookHostCheck, _const.CAPKKPlaybookDeleteNode:
		addSSH(m)
	case _const.CAPKKPlaybookAddNode:
		addSSH(m)
		addSecret("cloud-config", cfg.CloudConfigPath, m.bootstrap, []corev1.KeyToPath{{Key: "value", Path: "value"}})
		// The bundled playbook resolves cloud-config/value under cloud_config_dir.
		if bundledPath := path.Join(path.Dir(cfg.CloudConfigPath), "cloud-config"); m.bootstrap != "" && bundledPath != path.Clean(cfg.CloudConfigPath) {
			volumeMounts = append(volumeMounts, corev1.VolumeMount{Name: "cloud-config", MountPath: bundledPath, ReadOnly: true})
		}
	case _const.CAPKKPlaybookClusterComponents:
		if m.kubeconfig != p.Name+"-kubeconfig" {
			addSecret("kubeconfig", path.Dir(cfg.KubeconfigPath), m.kubeconfig,
				[]corev1.KeyToPath{{Key: componentKubeconfigKey, Path: path.Base(cfg.KubeconfigPath)}})
		}
	}

	return volumes, volumeMounts
}
