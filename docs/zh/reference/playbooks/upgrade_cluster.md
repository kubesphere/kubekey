# 升级集群 (upgrade_cluster.yaml)

`upgrade_cluster.yaml` 用于对已有 Kubernetes 集群执行滚动升级。默认情况下只升级 Kubernetes 控制面和工作节点二进制，其他组件需要通过 `upgrade` 开关显式开启。

## 架构图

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
    R11["cri/crictl 或 cri + cri/cridockerd"] --> R12["kubernetes/pre-kubernetes"]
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

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | import | `hook/pre_install.yaml` | 执行全局、分组与节点专属前置脚本 |
| 3 | all | `defaults/cli` → `precheck` | 按当前跳 Kubernetes 版本加载默认变量并执行升级路径、etcd 版本、CRI 兼容性等检查 |
| 4 | localhost | `certs/init` → `download` | 准备证书与本跳二进制、镜像资源 |
| 5 | etcd / k8s_cluster / image_registry / nfs | `native` | OS 级初始化（仓库、NTP、DNS、主机名、网络等） |
| 6 | etcd | `etcd/prepare` → `etcd/backup` → `etcd/upgrade` | `serial: 1`；仅 `upgrade.etcd=true` 且 external 时 leader 备份、分发新二进制并逐节点重启等待健康 |
| 7 | `k8s_cluster` | `cri/crictl` / `cri` / `cri/cridockerd` → `kubernetes/pre-kubernetes` | `upgrade.cri=true` 时执行 `cri` 完整升级；否则仅对齐 `crictl`，Docker + K8s ≥ v1.24 时补齐 `cri-dockerd` |
| 8 | `kube_control_plane` | `kubernetes/upgrade-kubernetes` | `serial: 1`；首节点 `kubeadm upgrade apply`、其余 `upgrade node`，对齐 CoreDNS / NodeLocalDNS 并重启 kubelet |
| 9 | `kube_worker` | `kubernetes/upgrade-kubernetes` | 等待 API server 就绪后并行执行 `kubeadm upgrade node` 与 kubelet 重启 |
| 10 | `kube_control_plane[0]` | `cni` → `storageclass` | 仅 `upgrade.cni=true` / `upgrade.storage_class=true` 时升级对应组件 |
| 11 | import | `hook/post_install.yaml` | 备份 `kubeadm-config.yaml`、按需执行 `security` 与后置脚本 |

### Role 职责

| Role | 功能 |
|---|---|
| `etcd/prepare` / `etcd/backup` / `etcd/upgrade` | 采集状态与分发包、leader 备份、逐节点重启并等待 etcd 健康 |
| `cri/crictl` | 检测并按 `kube_version` 安装/对齐 crictl |
| `cri` | 备份原配置与二进制、分发新版本与仓库 TLS 证书、更新 systemd 并重启运行时 |
| `cri/cridockerd` | K8s ≥ v1.24 且 Docker 场景下安装或升级 cri-dockerd |
| `kubernetes/pre-kubernetes` | 同步 K8s 二进制、目录与 CA/etcd/front-proxy 证书，应用 kubeadm patches |
| `kubernetes/upgrade-kubernetes` | 备份配置与 CoreDNS ConfigMap、同步本地 kubeadm 配置、重写 `kubeadm-flags.env`、执行 kubeadm 升级、对齐 CoreDNS（Deployment + `kubeadm-config` 的 `dns.imageTag`）与 NodeLocalDNS、重启并等待 kubelet |
| `cni` | 按 `cni.type` 升级网络插件；Calico 先 apply 新 CRD，再按 `custom > old release > KubeKey defaults > new chart defaults` 合并 values 并执行 `helm upgrade --reuse-values` |
| `storageclass` | 按 `storage_class.*.enabled` 升级 LocalPV 或 NFS provisioner |

## 升级开关

在 `config.yaml` 中可以通过 `upgrade` 字段控制是否同步升级可选组件：

```yaml
upgrade:
  etcd: false         # 是否同步升级外部 etcd 集群
  cri: false          # 是否同步升级容器运行时（docker/containerd）
  cni: false          # 是否同步升级网络插件
  storage_class: false # 是否同步升级 StorageClass provisioner
```

也可以在命令行通过 `--all` 或 `--set upgrade.xxx=true` 覆盖。

> **注意**：CoreDNS / NodeLocalDNS 会随 Kubernetes 一并升级，无需单独开关；`image_registry` 和 `nfs` 不支持升级。

## 升级参数

配置参数（`config.yaml`）：

| 参数 | 说明 |
|------|------|
| `kubernetes.kube_version` | 目标 Kubernetes 版本；`kk upgrade cluster` 按小版本逐跳升级，中间跳的组件默认版本来自 `builtin/roles/defaults/vars/v1.<minor>.yaml` |
| `cluster_require.kube_upgrade_path` | 跨小版本升级时每个中间跳的推荐补丁版本，可通过 `--set cluster_require.kube_upgrade_path.v1.24=v1.24.10` 覆盖 |
| `upgrade.kubernetes` | 由 `kk upgrade cluster` 自动置为 `true`，控制是否执行 kubeadm 升级 |
| `upgrade.etcd` | 是否同步升级外部 etcd 集群（仅 `etcd.deployment_type=external` 生效） |
| `upgrade.cri` | 是否同步升级容器运行时（docker/containerd）；为 `false` 时仅按 `kube_version` 升级 `crictl`（及 docker 场景下的 `cri-dockerd`） |
| `upgrade.cni` | 是否同步升级 CNI 插件 |
| `upgrade.storage_class` | 是否同步升级 StorageClass provisioner |
| `dns.coredns.image.tag` | CoreDNS 最终目标 tag。中间跳按 `min(当前小版本默认 tag, 该值)` 更新，最后一跳必达该值；同时同步 Deployment 镜像与 `kubeadm-config` ConfigMap 的 `dns.imageTag`，保留运行中的镜像仓库前缀 |
| `dns.nodelocaldns.enabled` / `dns.nodelocaldns.image.tag` | 是否启用并按指定 tag 对齐 NodeLocalDNS DaemonSet |
| `cri.cri_socket` | 写入 `/var/lib/kubelet/kubeadm-flags.env` 的 CRI endpoint，供 kubeadm 读取 |
| `cni.type` / `cni.calico_version` / `cni.calico.values` | CNI 类型、Calico chart 版本及自定义 Helm values；`cni.calico.values` 优先级最高 |
| `image_registry.*` | 镜像仓库前缀；升级 CoreDNS / Calico 时仅替换 tag，保留运行中的仓库前缀 |

命令行参数：

| 参数 | 说明 |
|------|------|
| `-i, --inventory` | Inventory 文件路径，定义节点连接信息 |
| `-c, --config` | Config 文件路径，定义集群关键配置 |
| `--with-kubernetes` | 指定目标 Kubernetes 版本，默认使用 `kubernetes.kube_version` |
| `--all` | 开启 etcd、cri、cni、storage_class 全部升级开关 |
| `--set` | 覆盖 config 中的值，格式 `--set key=val` 或 `--set k1=v1,k2=v2` |
| `-a, --artifact` | 离线包路径，离线环境时使用 |

## pre_hook

`pre_hook` 允许用户在升级之前，在对应节点上执行脚本。

执行流程：
1. 复制本地脚本到远程节点的 `/etc/kubekey/scripts/pre_install_{{ .inventory_hostname }}.sh`
2. 设置脚本文件权限为 `0755`
3. 遍历每个远程节点上 `/etc/kubekey/scripts/` 目录下所有 `pre_install_*.sh` 文件并执行

> **work_dir**: 工作目录，默认当前命令执行目录。
> **inventory_hostname**: `inventory.yaml` 文件中定义的主机名称。

## precheck

`precheck` 阶段在升级前检查集群是否满足升级条件。

**os_precheck**: 操作系统检查，包括：
- **主机名检查**: 验证主机名格式是否合规
- **操作系统版本检查**: 验证操作系统是否在支持列表中
- **架构检查**: 验证系统架构是否为 amd64 或 arm64
- **内存检查**: 验证控制平面节点和工作节点内存是否满足最小要求
- **内核版本检查**: 验证内核版本是否满足最低要求

**kubernetes_precheck**: Kubernetes 相关检查，包括：
- **KubeVIP 检查**: 当使用 `kube-vip` 类型控制平面端点时，验证地址有效且未被占用
- **Kubernetes 版本检查**: 验证目标 Kubernetes 版本是否满足最低要求
- **升级路径检查**: 升级场景下，要求已安装版本必须低于目标版本

**etcd_precheck**: etcd 集群检查，包括：
- **部署类型校验**: 校验 `internal` 或 `external`
- **版本校验**: 当 `upgrade.etcd=true` 时，目标版本不能低于已安装版本，且需满足目标 Kubernetes 版本的最小 etcd 版本要求
- **磁盘 IO 性能检查**: 使用 `fio` 测试 etcd 数据盘 WAL fsync 延迟

**cri_precheck**: 容器运行时检查，包括：
- **容器管理器检查**（localhost 执行）: 验证配置的容器管理器是否在支持列表中（docker 或 containerd）
- **containerd 版本检查**（localhost 执行）: 升级 CRI 时验证目标 containerd 版本满足最低要求
- **已安装 containerd 版本检查**（k8s_cluster 节点执行）: 不升级 CRI 时，验证节点上已安装 containerd 版本满足目标 Kubernetes 要求
- **Docker live-restore 检查**（k8s_cluster 节点执行）: 当 `upgrade.cri=true` 且使用 Docker 时，检查 `/etc/docker/daemon.json` 中是否启用了 `live-restore`；未启用时打印警告

**network_precheck**: 网络连通性检查，包括：
- 网络接口、CIDR 格式、双栈支持、网络插件、地址空间等检查

## init

`init` 阶段在 `localhost` 上准备升级所需资源，包括：
- 根据目标 Kubernetes 版本加载版本特定的默认变量
- 生成或更新证书
- 下载 Kubernetes、etcd、CRI、CNI 等二进制包和镜像清单

## upgrade

`upgrade` 阶段按顺序在各节点组上执行实际升级。

### native

为 `etcd`、`k8s_cluster`、`image_registry`、`nfs` 组中的节点执行 OS 级初始化，包括仓库、NTP、DNS、主机名等。

### etcd

仅当 `upgrade.etcd=true` 且 `etcd.deployment_type=external` 时执行：
- 在 etcd leader 上备份数据
- 分发新版 etcd 二进制
- 逐个节点（`serial: 1`）重启 etcd 并等待健康

### cri

为 `k8s_cluster` 组中的节点升级容器运行时：
- 当 `upgrade.cri=true` 或节点尚未安装 CRI 时，执行完整升级
- 备份原配置和二进制
- 同步新版本二进制、镜像仓库证书、systemd 服务文件
- 重启容器运行时服务

### kubernetes

1. **pre-kubernetes**: 同步 K8s 二进制、创建目录、同步 CA / etcd / front-proxy 证书、应用 kubeadm patches。
2. **control plane**（`serial: 1`）: 逐个升级控制平面节点，在第一个节点上执行：
   - 备份 `/etc/kubernetes/kubeadm-config.yaml`、`kubeadm` / `kubelet` / `kubectl` 二进制及 `coredns` ConfigMap
   - 从集群 `kubeadm-config` ConfigMap 的 `ClusterConfiguration` 同步本地 kubeadm 配置文件
   - 按 `cri.cri_socket` 重写 `/var/lib/kubelet/kubeadm-flags.env`
   - 第一个控制平面节点执行 `kubeadm upgrade apply <target> --yes --ignore-preflight-errors=all`（v1.30+ 不传 `--config`，直接从 ConfigMap 读取配置），其余控制平面节点执行 `kubeadm upgrade node`
   - 对齐 CoreDNS：将 Deployment 镜像与 `kubeadm-config` ConfigMap 的 `ClusterConfiguration.dns.imageTag` 同步到本跳目标 tag。中间跳取 `min(当前小版本默认 tag, dns.coredns.image.tag)`，最后一跳必达 `dns.coredns.image.tag`；镜像仓库前缀保持不变
   - 当 `dns.nodelocaldns.enabled=true` 时，按 `dns.nodelocaldns.image.tag` 对齐 NodeLocalDNS DaemonSet 镜像
   - 重启 kubelet
3. **worker**: 等待 API server 就绪后并行升级所有工作节点，执行 `kubeadm upgrade node` 并重启 kubelet。

### cni / storage_class

仅在第一个控制平面节点（`kube_control_plane[0]`）上执行：
- 当 `upgrade.cni=true` 时升级网络插件。Calico 的升级流程为：先显式 apply 新 chart 的 CRD（v3.32 以下来自 chart 的 `crds/`，v3.32+ 来自独立的 CRD chart），再从新 chart 提取 `values.yaml` 并导出旧 release 的 values，最后执行带 `--reuse-values` 的 `helm upgrade`。Helm values 优先级为 `custom values > old release values > KubeKey defaults > new chart defaults`，既补齐新 chart 引入的字段，又保留已有自定义配置。
- 当 `upgrade.storage_class=true` 时升级 StorageClass provisioner

## post_hook

`post_hook` 阶段在升级完成后执行：
1. 如果启用安全增强（`.security_enhancement=true`），执行 `security` 角色
2. 复制并执行 `/etc/kubekey/scripts/post_install_*.sh` 脚本

> **work_dir**: 工作目录，默认当前命令执行目录。
> **inventory_hostname**: `inventory.yaml` 文件中定义的主机名称。

## 升级风险说明

### Worker 节点并行升级

`upgrade_cluster.yaml` 中 Worker 节点的升级 play **没有 `serial: 1`**，因此默认会**并行**升级所有工作节点。playbook 本身也不会自动执行 `kubectl drain` 或 `cordon`。

这意味着：
- 多个 Worker 可能同时进入 `NotReady` 状态；
- 如果工作负载副本不足或集中在部分节点上，业务可能短暂不可用；
- 如需滚动升级，请提前手动 `drain` 节点，或自行控制并发。

### 同步升级 CRI（`upgrade.cri=true`）

当 `upgrade.cri=true` 时，CRI 服务会被重启：

- **containerd**: 重启 containerd daemon 通常不会导致已有容器退出（containerd 重启后会重新 attach 到 shim），但节点会短暂 `NotReady`。
- **Docker**: 是否中断容器取决于是否启用了 `live-restore`：
  - 启用 `live-restore` 时，重启 dockerd 不会中断已有容器。
  - 未启用 `live-restore` 时，重启 dockerd 可能导致正在运行的容器停止。

因此，当使用 Docker 且 `upgrade.cri=true` 时，precheck 会检查每个 `k8s_cluster` 节点的 `/etc/docker/daemon.json`，如果未启用 `live-restore` 则打印警告。建议在升级前启用 `live-restore`，或确保关键业务副本充分分布在多个 Worker 上。
