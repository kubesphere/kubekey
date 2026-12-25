# Cluster API Provider KubeKey (CAPKK)

CAPKK provisions Kubernetes on an inventory of SSH-accessible Linux hosts. Cluster API (CAPI) owns the Cluster and Machine lifecycle. Kubeadm Control Plane (KCP) and the Kubeadm Bootstrap Provider (CABPK) produce the control-plane and worker bootstrap configuration. CAPKK claims hosts, delivers bootstrap data, manages declared cluster components, and verifies host cleanup.

## Provider deployment

The [CAPKK Helm chart](../../../config/capkk/chart/) installs both `capkk-controller-manager` and `kk-controller-manager` with dedicated ServiceAccounts. The same two managers ship in the `clusterctl` release artifact built from [the CAPKK Kustomization](../../../config/capkk/kustomization.yaml). Choose one installation method per management cluster. See [Install the provider](cluster-templates.md#install-the-provider).

Use controller images from the same release with source filtering enabled. CAPKK adds `kubekey.kubesphere.io/source: capkk` to the Inventory and Playbook resources it creates. The CAPKK release's KubeKey controller watches and reconciles only resources with that source annotation, leaving objects belonging to other drivers to those drivers. The shared Inventory and Playbook CRD schemas match upstream KubeKey. CAPKK stores its metadata and host bindings in `infrastructure.cluster.x-k8s.io/*` annotations.

Both managers read runtime paths from `capkk-config` and can read version defaults from `capkk-defaults`. See [Configure runtime paths and version defaults](operations-and-recovery.md#configure-runtime-paths-and-version-defaults).

## Compatibility

The Kubernetes ranges below are upstream CAPI compatibility limits. Use the selected CAPKK release's tested matrix for the exact Kubernetes patch releases, runtime, component versions, Linux distribution, and architecture.

| CAPKK series | CAPI contract | Management Kubernetes | Workload Kubernetes |
| --- | --- | --- | --- |
| 3.0 and 4.0 | Historical `v1beta1` | For CAPI 1.9.2, v1.28–v1.32 | For CAPI 1.9.2, v1.26–v1.32 |
| 4.1 | `v1beta2` release series | For the CAPI 1.15.x candidate, v1.34–v1.37 | For the CAPI 1.15.x candidate, v1.32–v1.37 |

Sources for the upstream ranges are the [CAPI 1.9 version matrix](https://release-1-9.cluster-api.sigs.k8s.io/reference/versions) and the [CAPI version matrix](https://cluster-api.sigs.k8s.io/reference/versions).

This source tree pins Go 1.26.0 and `sigs.k8s.io/cluster-api v1.9.2` in both Go modules. Use the upstream `clusterctl` binary for your CAPI release. Building the v1.9.2 CLI against this workspace's Kubernetes libraries fails in the upstream topology and conversion packages. The 4.1 metadata entry is the release target for the v1beta2 migration. Before publishing 4.1, validate the CAPI 1.15.x dependency combination in both modules and verify CRD contract labels, served versions, conversion in both directions, and the controller build tags `clusterapi` and `builtin`. Verify `clusterctl`, CAPI core, CABPK, and KCP together. The example manifests use v1beta1 API objects and require those versions to remain served by the chosen provider set.

The container build targets `linux/amd64` and `linux/arm64`. Confirm image and artifact coverage for every architecture in the management and workload clusters. Treat Kubernetes v1.23.15 as legacy migration input.

## Offline installations

Mirror the pinned manager and executor images, including the image for each architecture. Stage the CAPI, CABPK, KCP, cert-manager, and workload artifacts ahead of time. The host bundle must cover the selected Kubernetes binaries, runtime, OS packages, CNI binaries, component charts and images, and exact image references used by kubeadm. Verify checksums and confirm registry reachability from both clusters before dispatch.

Set `CAPKK_VOLUME_BINARY` on the CAPKK manager to the PVC name available in the executor's namespace. The executor mounts it at `/capkk/kubekey/`. Configure node templates to use the local bundle with `capkk_offline: true` and add any custom kubeadm image references via `capkk_offline_images`. Stage component chart dependencies separately and test a complete install with external egress disabled. See [Offline installation artifacts](../installation/offline.md).

## Guides

- [Cluster templates and upgrades](cluster-templates.md)
- [Credentials and security](credentials-and-security.md)
- [Operations, recovery, and management-cluster migration](operations-and-recovery.md)
