# Create Cluster (create_cluster.yaml)

`create_cluster.yaml` deploys a Kubernetes cluster from scratch: hooks, prechecks, resource preparation, OS initialization, etcd, image registry, container runtime, Kubernetes, and cluster add-ons.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  HPRE["hook/pre_install.yaml<br/>Pre-install scripts"]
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
  subgraph P6["Play 6 · etcd · external"]
    direction LR
    R8["etcd/prepare"] --> R9["etcd/install"]
  end
  subgraph P7["Play 7 · image_registry"]
    direction LR
    R10["cri/docker"] --> R11["image-registry"]
  end
  subgraph P8["Play 8 · localhost"]
    direction LR
    R12["image-registry/push"]
  end
  subgraph P9["Play 9 · k8s_cluster"]
    direction LR
    R13["cri"] --> R14["kubernetes/pre-kubernetes"] --> R15["kubernetes/init-kubernetes"] --> R16["kubernetes/join-kubernetes"] --> R17["kubernetes/certs"]
  end
  subgraph P10["Play 10 · kube_control_plane[0]"]
    direction LR
    R18["cni"] --> R19["storageclass"]
  end
  HPOST["hook/post_install.yaml<br/>Security and post scripts"]
  P1 --> HPRE --> P3 --> P4 --> P5 --> P6 --> P7 --> P8 --> P9 --> P10 --> HPOST
```

![architecture](../../images/architecture.png)

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Adds the sudo secure path required by subsequent roles |
| 2 | import | `hook/pre_install.yaml` | Copies and runs global, group (`pre_install_groups`), and host-specific pre-install scripts in order |
| 3 | all | `defaults/cli` → `precheck` | Loads version-specific defaults, detects OS/architecture/service state, and runs installation prechecks |
| 4 | localhost | `certs/init` → `download` | Generates CA and component certificates; downloads binaries, images, and Helm charts |
| 5 | etcd / k8s_cluster / image_registry / nfs | `native` | OS-level initialization: multipath, disks, repositories, NFS, NTP, network, hostname, and local DNS |
| 6 | etcd | `etcd/prepare` → `etcd/install` | Only when `etcd.deployment_type=external`: prepares and deploys the external etcd cluster |
| 7 | image_registry | `cri/docker` → `image-registry` | Installs Docker/Compose and deploys Harbor or docker-registry (with optional Keepalived VIP) |
| 8 | localhost | `image-registry/push` | Pushes cluster images when `image_registry` group and `image_registry.type` are configured |
| 9 | k8s_cluster | `cri` → `kubernetes/pre-kubernetes` → `kubernetes/init-kubernetes` → `kubernetes/join-kubernetes` → `kubernetes/certs` | Installs CRI and kubeadm/kubelet; `kubeadm init` on the init node and `join` on others; deploys certificate renewal when `kubernetes.certs.renew` is set; post_tasks apply custom labels/taints |
| 10 | `kube_control_plane[0]` | `cni` → `storageclass` | Installs the CNI plugin (Calico/Cilium/Flannel/Kube-OVN/Multus/Spiderpool) and StorageClass provisioner on the first control plane node |
| 11 | import | `hook/post_install.yaml` | Runs `security` when enabled, backs up `kubeadm-config.yaml`, and executes post-install scripts |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` | Adds sudo secure_path so privileged commands work |
| `defaults/cli` | Resets temp directory, loads version defaults, probes OS/architecture and K8s/etcd service status, selects the init node; depends on `defaults` |
| `precheck` | Dispatches 12 check sub-roles by tag; see [precheck.md](precheck.md) |
| `certs/init` | Generates the root CA plus Kubernetes, etcd, image registry, and Harbor signing certificates/keys |
| `download` | Extracts offline artifacts and downloads binaries and images for the detected architectures |
| `native` | OS initialization aggregate: `native/multipath`, `native/storage`, `native/repository`, `native/nfs`, `native/ntp`, `native/network`, `native/init`, `native/dns` |
| `etcd/prepare` / `etcd/install` | Gathers membership/version, distributes packages and certificates, installs and starts etcd |
| `cri/docker` | Installs Docker binaries, registry TLS certificates, systemd unit, and starts Docker and containerd |
| `image-registry` | Depends on `image-registry/docker-compose`, `image-registry/keepalived` (HA VIP), and `image-registry/harbor` or `image-registry/docker-registry` |
| `image-registry/push` | Ensures the Harbor project exists and pushes offline images to the private registry |
| `cri` | Depends on `cri/crictl`, `cri/docker` or `cri/containerd`; adds `cri/cridockerd` for Docker on K8s ≥ v1.24 |
| `kubernetes/pre-kubernetes` | Stages Kubernetes binaries, kubelet configuration, kube-vip, and certificates |
| `kubernetes/init-kubernetes` | Runs `kubeadm init` on the init node, distributes kubeconfig, and configures control plane endpoint DNS |
| `kubernetes/join-kubernetes` | Generates join config, runs `kubeadm join`, distributes kubeconfig, and applies node annotations |
| `kubernetes/certs` | Generates the certificate renewal script and deploys/enables the systemd service and timer |
| `cni` | Depends on `cni/calico`, `cni/cilium`, `cni/flannel`, `cni/kubeovn` by `cni.type`, plus `cni/multi-cni/multus` or `spiderpool` by `cni.multi_cni` |
| `storageclass` | Depends on `storageclass/local` or `storageclass/nfs` according to `storage_class.*.enabled` |

## pre_hook

The `pre_hook` allows users to execute scripts on corresponding nodes before creating the cluster.

Execution flow:
1. If `pre_install.sh` exists in `scripts_dir`, copy it to all remote nodes at `/etc/kubekey/scripts/pre_install.sh`
2. For each group listed in `pre_install_groups` (in order), if the current host belongs to that group and `{{ .scripts_dir }}/{{ group }}/pre_install.sh` exists, copy it to `/etc/kubekey/scripts/pre_install_group_{{ group }}.sh`
3. Copy the host-specific script `pre_install_{{ .inventory_hostname }}.sh` to `/etc/kubekey/scripts/pre_install_{{ .inventory_hostname }}.sh` if it exists
4. Set script file permissions to 0755
5. Execute `/etc/kubekey/scripts/pre_install.sh` first if it exists
6. Execute the copied group scripts in the order defined by `pre_install_groups`
7. Execute `/etc/kubekey/scripts/pre_install_{{ .inventory_hostname }}.sh` last if it exists

> **scripts_dir**: scripts directory, defaults to the configured `scripts_dir` or the working directory.  
> **inventory_hostname**: the host name defined in the `inventory.yaml` file.  
> **pre_install_groups**: ordered list of inventory group names used to determine which group scripts to run and in what order. A host only runs scripts for groups it belongs to.

## precheck

The `precheck` phase verifies that cluster nodes meet the installation requirements.

**os_precheck**: OS checks, including:
- **Hostname check**: Verify that the hostname format is valid (contains only lowercase letters, digits, '.', or '-', and must start and end with a letter or digit)
- **OS version check**: Verify that the current OS is in the supported OS distribution list, unless unsupported distributions are allowed
- **Architecture check**: Verify that the system architecture is supported (amd64 or arm64)
- **Memory check**:
  - Master nodes: verify memory meets the minimum master node requirement
  - Worker nodes: verify memory meets the minimum worker node requirement
- **Kernel version check**: Verify that the kernel version meets the minimum requirement
**kubernetes_precheck**: Kubernetes-related checks, including:
- **IP address check**: Verify that the node defines either `internal_ipv4` or `internal_ipv6` (both cannot be empty)
- **KubeVIP check**: When using `kube-vip` type for the control plane endpoint, verify that the kube-vip address is valid and not already in use
- **Kubernetes version check**: Verify that the Kubernetes version meets the minimum version requirement
- **Existing Kubernetes check**: Verify whether Kubernetes is already installed on the node; if so, check whether the version matches the configured `kube_version`
**network_precheck**: Network connectivity checks, including:
- **Network interface check**: Verify that the configured IPv4 or IPv6 network interface exists on the node
- **CIDR configuration check**: Verify that Pod CIDR and Service CIDR formats are correct (supports dual-stack format: `ipv4_cidr/ipv6_cidr` or `ipv4_cidr,ipv6_cidr`)
- **Dual-stack support check**: When dual-stack networking is configured, verify that the Kubernetes version supports it (v1.20.0+)
- **Network plugin check**: Verify that the configured network plugin is in the supported list
- **Network address space check**: Ensure that available network address space on the node is sufficient to accommodate the configured maximum Pod count
**etcd_precheck**: etcd cluster checks, including:
- **Deployment type validation**: Validate the etcd deployment type (`internal` or `external`); in `external` mode, ensure that the etcd group is not empty and that the node count is odd
- **Disk IO performance check**: Use the `fio` tool to test write latency on the etcd data disk, ensuring that disk sync latency (e.g., WAL fsync) meets cluster requirements
- **Existing etcd check**: Detect whether etcd is already installed on the current host
**cri_precheck**: Container runtime checks, including:
- **Container manager check**: Verify that the configured container manager is in the supported list (`docker` or `containerd`)
- **containerd version check**: When using `containerd` as the container manager, verify that the containerd version meets the minimum version requirement
**nfs_precheck**: NFS storage checks, including:
- **NFS server count check**: Verify that there is only one NFS server node in the cluster, ensuring uniqueness of the NFS service deployment
**image_registry_precheck**: Image registry checks, including:
- **Required software check**: Verify that both `docker_version` and `dockercompose_version` are configured and not empty. The image registry is installed via docker-compose; missing required software will cause installation failure.

> **Skip / filter precheck by category**: `kk create cluster` also supports `--skip-tags` / `--tags` to filter precheck subcategories (the precheck role is embedded in the create flow and its sub-roles are tagged by category such as `cri`, `os`, `cni`). For example `--skip-tags cri` skips the container-runtime check while keeping the rest; `--tags` is a whitelist that restricts the whole playbook, so prefer `--skip-tags` to disable a single category. See [precheck filtering by category](precheck.md#filtering-by-category).

## init

The `init` phase is responsible for preparing and building all resources required for cluster installation, including:
- **Software package download**: Download binary files for Kubernetes, container runtime, network plugins, and other core components to ensure all required packages are ready
- **Helm Chart preparation**: Acquire and validate required Helm Chart packages for subsequent application deployment
- **Container image pull**: Download Docker images required for cluster components, including core component images and dependency images
- **Offline artifact extraction**: When `-a / --artifact` is provided, extract binaries, images, and charts from the offline package (see [artifact_export.md](artifact_export.md) for exporting artifacts)
- **Certificate management**: Generate various certificates required for cluster installation and inter-component communication, including CA certificates and service certificates

## install

The `install` phase is KubeKey's core installation phase, executing the following roles by target host group:

- **Base environment**: `native` configures disks/multipath, repositories, NFS (`native/nfs`), NTP, network, and local DNS.
- **External etcd**: `etcd/prepare` → `etcd/install` (only when `etcd.deployment_type=external`).
- **Image registry**: `cri/docker` → `image-registry` (Harbor or docker-registry), followed by `image-registry/push` on `localhost`.
- **CRI and Kubernetes**: `cri` (docker / containerd) → `kubernetes/pre-kubernetes` → `kubernetes/init-kubernetes` → `kubernetes/join-kubernetes` → `kubernetes/certs`.
- **Cluster components**: `cni` and `storageclass` on `kube_control_plane[0]` deploy the CNI (`calico` / `cilium` / `flannel` / `kubeovn`, optionally `multus` / `spiderpool`) and LocalPV / NFS provisioner via Helm.

## post_hook

The `post_hook` phase executes after cluster installation completes, responsible for final cluster configuration and validation:

Execution flow:
1. If `post_install.sh` exists in `scripts_dir`, copy it to all remote nodes at `/etc/kubekey/scripts/post_install.sh`
2. For each group listed in `post_install_groups` (in order), if the current host belongs to that group and `{{ .scripts_dir }}/{{ group }}/post_install.sh` exists, copy it to `/etc/kubekey/scripts/post_install_group_{{ group }}.sh`
3. Copy the host-specific script `post_install_{{ .inventory_hostname }}.sh` to `/etc/kubekey/scripts/post_install_{{ .inventory_hostname }}.sh` if it exists
4. Set script file permissions to 0755
5. Execute `/etc/kubekey/scripts/post_install.sh` first if it exists
6. Execute the copied group scripts in the order defined by `post_install_groups`
7. Execute `/etc/kubekey/scripts/post_install_{{ .inventory_hostname }}.sh` last if it exists

> **scripts_dir**: scripts directory, defaults to the configured `scripts_dir` or the working directory.  
> **inventory_hostname**: the host name defined in the `inventory.yaml` file.  
> **post_install_groups**: ordered list of inventory group names used to determine which group scripts to run and in what order. A host only runs scripts for groups it belongs to.
