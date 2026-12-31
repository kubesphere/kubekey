# Upgrade Cluster (upgrade_cluster.yaml)

`upgrade_cluster.yaml` performs a rolling upgrade of an existing Kubernetes cluster. By default, only Kubernetes control plane and worker node binaries are upgraded; other components must be enabled explicitly through the `upgrade` switches.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  HPRE["hook/pre_install.yaml"]
  subgraph P3["Play 3 · all"]
    direction LR
    R3["defaults/cli"] --> R4["precheck"]
  end
  subgraph P4["Play 4 · localhost"]
    direction LR
    R5["certs/init"] --> R6["download"]
  end
  subgraph P5["Play 5 · etcd / k8s_cluster / image_registry / nfs"]
    direction LR
    R7["native"]
  end
  subgraph P6["Play 6 · etcd · serial 1 · upgrade.etcd & external"]
    direction LR
    R8["etcd/prepare"] --> R9["etcd/backup"] --> R10["etcd/upgrade"]
  end
  subgraph P7["Play 7 · k8s_cluster"]
    direction LR
    R11["cri/crictl or cri + cri/cridockerd"] --> R12["kubernetes/pre-kubernetes"]
  end
  subgraph P8["Play 8 · kube_control_plane · serial 1"]
    direction LR
    R13["kubernetes/upgrade-kubernetes"]
  end
  subgraph P9["Play 9 · kube_worker"]
    direction LR
    R14["kubernetes/upgrade-kubernetes"]
  end
  subgraph P10["Play 10 · kube_control_plane[0]"]
    direction LR
    R15["cni"] --> R16["storageclass"]
  end
  HPOST["hook/post_install.yaml"]
  P1 --> HPRE --> P3 --> P4 --> P5 --> P6 --> P7 --> P8 --> P9 --> P10 --> HPOST
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | import | `hook/pre_install.yaml` | Executes global, group, and host-specific pre-install scripts |
| 3 | all | `defaults/cli` → `precheck` | Loads defaults for the current hop and checks upgrade path, etcd version, and CRI compatibility |
| 4 | localhost | `certs/init` → `download` | Prepares certificates and downloads binaries/images for this hop |
| 5 | etcd / k8s_cluster / image_registry / nfs | `native` | OS-level initialization: repositories, NTP, DNS, hostname, network |
| 6 | etcd | `etcd/prepare` → `etcd/backup` → `etcd/upgrade` | `serial: 1`; when `upgrade.etcd=true` and external: leader backup, new binary distribution, and per-node restart with health check |
| 7 | `k8s_cluster` | `cri/crictl` / `cri` / `cri/cridockerd` → `kubernetes/pre-kubernetes` | `upgrade.cri=true` runs full `cri` upgrade; otherwise aligns `crictl` and adds `cri-dockerd` for Docker on K8s ≥ v1.24 |
| 8 | `kube_control_plane` | `kubernetes/upgrade-kubernetes` | `serial: 1`; first node `kubeadm upgrade apply`, others `upgrade node`; aligns CoreDNS / NodeLocalDNS and restarts kubelet |
| 9 | `kube_worker` | `kubernetes/upgrade-kubernetes` | Runs `kubeadm upgrade node` and restarts kubelet in parallel after API server becomes ready |
| 10 | `kube_control_plane[0]` | `cni` → `storageclass` | Runs only when `upgrade.cni=true` / `upgrade.storage_class=true` |
| 11 | import | `hook/post_install.yaml` | Backs up `kubeadm-config.yaml`, applies `security` when enabled, and runs post-install scripts |

### Role Responsibilities

| Role | Function |
|---|---|
| `etcd/prepare` / `etcd/backup` / `etcd/upgrade` | Gathers state, distributes packages, backs up on leader, restarts nodes sequentially and waits for health |
| `cri/crictl` | Checks and aligns crictl with `kube_version` |
| `cri` | Backs up config/binaries, distributes new binaries and registry TLS certs, updates systemd unit, and restarts the runtime |
| `cri/cridockerd` | Installs or upgrades cri-dockerd for Docker on K8s ≥ v1.24 |
| `kubernetes/pre-kubernetes` | Stages Kubernetes binaries, directories, CA/etcd/front-proxy certificates, and applies kubeadm patches |
| `kubernetes/upgrade-kubernetes` | Backs up configs and CoreDNS ConfigMap, syncs local kubeadm config, rewrites `kubeadm-flags.env`, runs kubeadm upgrade, aligns CoreDNS (Deployment + `kubeadm-config` `dns.imageTag`) and NodeLocalDNS, restarts and waits for kubelet |
| `cni` | Upgrades CNI by `cni.type`; Calico applies new CRDs first, then merges Helm values as `custom > old release > KubeKey defaults > new chart defaults` with `--reuse-values` |
| `storageclass` | Upgrades LocalPV or NFS provisioner according to `storage_class.*.enabled` |

## Upgrade Switches

The `upgrade` section in `config.yaml` controls whether optional components are upgraded together:

```yaml
upgrade:
  etcd: false         # Whether to upgrade the external etcd cluster
  cri: false          # Whether to upgrade the container runtime (docker/containerd)
  cni: false          # Whether to upgrade the CNI plugin
  storage_class: false # Whether to upgrade the StorageClass provisioner
```

You can also override them on the command line with `--all` or `--set upgrade.xxx=true`.

> **Note**: CoreDNS / NodeLocalDNS are upgraded together with Kubernetes and do not require a separate switch. `image_registry` and `nfs` are not supported for upgrade.

## Upgrade Parameters

Configuration parameters (`config.yaml`):

| Parameter | Description |
|-----------|-------------|
| `kubernetes.kube_version` | Target Kubernetes version. `kk upgrade cluster` steps through one minor at a time; per-hop component defaults come from `builtin/roles/defaults/vars/v1.<minor>.yaml` |
| `cluster_require.kube_upgrade_path` | Recommended patch version of each intermediate minor. Override a hop with `--set cluster_require.kube_upgrade_path.v1.24=v1.24.10` |
| `upgrade.kubernetes` | Set to `true` automatically by `kk upgrade cluster` to run the kubeadm upgrade |
| `upgrade.etcd` | Whether to upgrade the external etcd cluster (only effective when `etcd.deployment_type=external`) |
| `upgrade.cri` | Whether to upgrade the container runtime (docker/containerd). When `false`, only `crictl` (and `cri-dockerd` for Docker) follows `kube_version` |
| `upgrade.cni` | Whether to upgrade the CNI plugin |
| `upgrade.storage_class` | Whether to upgrade the StorageClass provisioner |
| `dns.coredns.image.tag` | Final CoreDNS target tag. On intermediate hops the effective tag is `min(hop default, this value)`; the final hop always reaches this value. Both the Deployment image and `ClusterConfiguration.dns.imageTag` in the `kubeadm-config` ConfigMap are aligned, keeping the running image registry prefix |
| `dns.nodelocaldns.enabled` / `dns.nodelocaldns.image.tag` | Whether to enable NodeLocalDNS and align its DaemonSet to this tag |
| `cri.cri_socket` | CRI endpoint written to `/var/lib/kubelet/kubeadm-flags.env` and read by kubeadm |
| `cni.type` / `cni.calico_version` / `cni.calico.values` | CNI type, Calico chart version, and custom Helm values (highest precedence) |
| `image_registry.*` | Image registry prefixes. CoreDNS / Calico upgrades replace only the tag and keep the running registry prefix |

Command-line parameters:

| Parameter | Description |
|-----------|-------------|
| `-i, --inventory` | Path to the inventory file defining node connection information |
| `-c, --config` | Path to the config file defining key cluster configuration |
| `--with-kubernetes` | Specifies the target Kubernetes version. Defaults to `kubernetes.kube_version` in config |
| `--all` | Enables all optional component upgrades (etcd, cri, cni, storage_class) |
| `--set` | Overrides a value in config. Format: `--set key=val` or `--set k1=v1,k2=v2` |
| `-a, --artifact` | Path to the offline package, used in air-gapped environments |

## pre_hook

The `pre_hook` allows users to execute scripts on corresponding nodes before the upgrade.

Execution flow:
1. Copy local scripts to remote nodes at `/etc/kubekey/scripts/pre_install_{{ .inventory_hostname }}.sh`
2. Set script file permissions to `0755`
3. Iterate over all `pre_install_*.sh` files in `/etc/kubekey/scripts/` on each remote node and execute them

> **work_dir**: working directory, defaults to the current command execution directory.  
> **inventory_hostname**: the host name defined in the `inventory.yaml` file.

## precheck

The `precheck` phase verifies that the cluster meets the upgrade requirements.

**os_precheck**: OS checks, including:
- **Hostname check**: Verify the hostname format is valid
- **OS version check**: Verify the OS is in the supported distribution list
- **Architecture check**: Verify the system architecture is amd64 or arm64
- **Memory check**: Verify control plane and worker node memory meets the minimum requirement
- **Kernel version check**: Verify the kernel version meets the minimum requirement

**kubernetes_precheck**: Kubernetes-related checks, including:
- **KubeVIP check**: When using `kube-vip` for the control plane endpoint, verify the address is valid and not already in use
- **Kubernetes version check**: Verify the target Kubernetes version meets the minimum requirement
- **Upgrade path check**: In upgrade scenarios, require the installed version to be lower than the target version

**etcd_precheck**: etcd cluster checks, including:
- **Deployment type validation**: Validate `internal` or `external`
- **Version validation**: When `upgrade.etcd=true`, the target version must not be lower than the installed version and must satisfy the minimum etcd version for the target Kubernetes version
- **Disk IO performance check**: Use `fio` to test WAL fsync latency on the etcd data disk

**cri_precheck**: Container runtime checks, including:
- **Container manager check** (run on localhost): Verify the configured container manager is supported (`docker` or `containerd`)
- **Target containerd version check** (run on localhost): When upgrading CRI, verify the target containerd version meets the minimum requirement
- **Installed containerd version check** (run on `k8s_cluster` nodes): When not upgrading CRI, verify the installed containerd version on each node meets the target Kubernetes requirement
- **Docker live-restore check** (run on `k8s_cluster` nodes): When `upgrade.cri=true` and Docker is used, check whether `live-restore` is enabled in `/etc/docker/daemon.json`; print a warning if not

**network_precheck**: Network connectivity checks, including:
- Network interface, CIDR format, dual-stack support, network plugin, address space, etc.

## init

The `init` phase prepares the resources required for the upgrade on `localhost`:
- Load version-specific default variables based on the target Kubernetes version
- Generate or update certificates
- Download binaries and image manifests for Kubernetes, etcd, CRI, CNI, etc.

## upgrade

The `upgrade` phase performs the actual upgrade on each node group in order.

### native

Perform OS-level initialization for nodes in the `etcd`, `k8s_cluster`, `image_registry`, and `nfs` groups, including repository, NTP, DNS, and hostname configuration.

### etcd

Only executed when `upgrade.etcd=true` and `etcd.deployment_type=external`:
- Back up etcd data on the leader node
- Distribute the new etcd binaries
- Restart etcd nodes one by one (`serial: 1`) and wait for health

### cri

Upgrade the container runtime for nodes in the `k8s_cluster` group:
- Perform a full upgrade when `upgrade.cri=true` or the node does not yet have a CRI installed
- Back up the original configuration and binaries
- Sync new binaries, image registry certificates, and systemd service files
- Restart the container runtime service

### kubernetes

1. **pre-kubernetes**: Sync Kubernetes binaries, create directories, synchronize CA / etcd / front-proxy certificates, and apply kubeadm patches.
2. **control plane** (`serial: 1`): Upgrade control plane nodes one by one. On the first node:
   - Back up `/etc/kubernetes/kubeadm-config.yaml`, the `kubeadm` / `kubelet` / `kubectl` binaries, and the `coredns` ConfigMap
   - Re-sync the local kubeadm config file from the `ClusterConfiguration` in the cluster's `kubeadm-config` ConfigMap
   - Rewrite `/var/lib/kubelet/kubeadm-flags.env` with the configured `cri.cri_socket`
   - The first control plane node runs `kubeadm upgrade apply <target> --yes --ignore-preflight-errors=all` (v1.30+ omits `--config` and reads the live ConfigMap); remaining control plane nodes run `kubeadm upgrade node`
   - Align CoreDNS: update both the Deployment image and `ClusterConfiguration.dns.imageTag` in the `kubeadm-config` ConfigMap to this hop's effective tag. On intermediate hops it is `min(hop default, dns.coredns.image.tag)`; the final hop always reaches `dns.coredns.image.tag`. The running image registry prefix is preserved
   - When `dns.nodelocaldns.enabled=true`, align the NodeLocalDNS DaemonSet image to `dns.nodelocaldns.image.tag`
   - Restart kubelet
3. **worker**: Wait for the API server to become ready, then upgrade all worker nodes in parallel by running `kubeadm upgrade node` and restarting kubelet.

### cni / storage_class

Executed on `kube_control_plane[0]`:
- Upgrade the CNI plugin when `upgrade.cni=true`. Calico upgrade steps: explicitly apply the new chart's CRDs (from the chart's `crds/` for versions < v3.32, or from the dedicated CRD chart for v3.32+), extract the new chart's `values.yaml`, export the existing release's values, then run `helm upgrade` with `--reuse-values`. Helm values precedence is `custom values > old release values > KubeKey defaults > new chart defaults`, so keys introduced by a newer chart are populated while existing customizations are preserved.
- Upgrade the StorageClass provisioner when `upgrade.storage_class=true`

## post_hook

The `post_hook` phase executes after the upgrade completes:
1. If security enhancement is enabled (`.security_enhancement=true`), run the `security` role
2. Copy and execute `/etc/kubekey/scripts/post_install_*.sh` scripts

> **work_dir**: working directory, defaults to the current command execution directory.  
> **inventory_hostname**: the host name defined in the `inventory.yaml` file.

## Upgrade Risk Notes

### Worker Nodes Are Upgraded in Parallel

The worker node upgrade play in `upgrade_cluster.yaml` **does not use `serial: 1`**, so all worker nodes are upgraded **in parallel** by default. The playbook also does not automatically run `kubectl drain` or `cordon`.

This means:
- Multiple workers may become `NotReady` at the same time;
- If workload replicas are insufficient or concentrated on certain nodes, services may become briefly unavailable;
- If you need a rolling upgrade, manually `drain` nodes beforehand or control concurrency yourself.

### Upgrading CRI Together (`upgrade.cri=true`)

When `upgrade.cri=true`, the container runtime service is restarted:

- **containerd**: Restarting the containerd daemon usually does not terminate existing containers (containerd reattaches to the shims after restart), but the node will briefly become `NotReady`.
- **Docker**: Whether containers are interrupted depends on whether `live-restore` is enabled:
  - With `live-restore` enabled, restarting dockerd does not interrupt running containers.
  - Without `live-restore`, restarting dockerd may stop running containers.

Therefore, when using Docker with `upgrade.cri=true`, the precheck will inspect `/etc/docker/daemon.json` on each `k8s_cluster` node and print a warning if `live-restore` is not enabled. It is recommended to enable `live-restore` before the upgrade, or ensure that critical workload replicas are distributed across multiple worker nodes.
