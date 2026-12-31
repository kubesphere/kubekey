# 创建集群 (create_cluster.yaml)

`create_cluster.yaml` 是从零部署 Kubernetes 集群的主 playbook，依次完成钩子、预检查、资源准备、基础环境、etcd、镜像仓库、容器运行时、Kubernetes 与集群组件安装。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  HPRE["hook/pre_install.yaml<br/>前置脚本"]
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
  HPOST["hook/post_install.yaml<br/>安全增强与后置脚本"]
  P1 --> HPRE --> P3 --> P4 --> P5 --> P6 --> P7 --> P8 --> P9 --> P10 --> HPOST
```

![architecture](../../images/architecture.png)

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | 为 sudo 命令加入安全路径，建立后续角色执行前提 |
| 2 | import | `hook/pre_install.yaml` | 按「全局 → `pre_install_groups` 分组 → 节点专属」顺序复制并执行前置脚本 |
| 3 | all | `defaults/cli` → `precheck` | 按 Kubernetes 版本加载默认变量、探测 OS/架构与服务状态；执行安装前检查 |
| 4 | localhost | `certs/init` → `download` | 生成根 CA 与各组件证书；下载二进制、镜像与 Helm Chart |
| 5 | etcd / k8s_cluster / image_registry / nfs | `native` | 按主机组完成 multipath、磁盘挂载、软件源、NFS、NTP、网络、hostname 与本地 DNS 初始化 |
| 6 | etcd | `etcd/prepare` → `etcd/install` | 仅 `etcd.deployment_type=external` 时准备并部署外部 etcd 集群 |
| 7 | image_registry | `cri/docker` → `image-registry` | 安装 Docker 与 Compose，部署 Harbor 或 docker-registry（可选 Keepalived VIP） |
| 8 | localhost | `image-registry/push` | 当存在 `image_registry` 组且配置 `image_registry.type` 时，推送集群镜像到私有仓库 |
| 9 | k8s_cluster | `cri` → `kubernetes/pre-kubernetes` → `kubernetes/init-kubernetes` → `kubernetes/join-kubernetes` → `kubernetes/certs` | 安装 CRI 与 kubeadm/kubelet；首节点 `kubeadm init`，其余节点 `join`；按 `kubernetes.certs.renew` 部署证书自动续期 timer；post_tasks 打自定义 label/taint |
| 10 | `kube_control_plane[0]` | `cni` → `storageclass` | 在首个控制平面节点安装 CNI（Calico/Cilium/Flannel/Kube-OVN/Multus/Spiderpool）与 StorageClass provisioner |
| 11 | import | `hook/post_install.yaml` | 按需执行 `security` 角色、备份 `kubeadm-config.yaml` 并执行后置脚本 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` | 添加 sudo secure_path，保证提权命令可用 |
| `defaults/cli` | 重置临时目录、加载版本默认变量、探测 OS 架构与 K8s/etcd 服务状态、选定初始化节点；依赖 `defaults` |
| `precheck` | 按 tag 调度 12 个检查子 role，详见 [precheck.md](precheck.md) |
| `certs/init` | 生成根 CA 以及 Kubernetes、etcd、镜像仓库、Harbor 签名等证书与密钥 |
| `download` | 解压离线包、按架构解析下载地址并下载二进制与镜像 |
| `native` | OS 初始化聚合 role，依赖 `native/multipath`、`native/storage`、`native/repository`、`native/nfs`、`native/ntp`、`native/network`、`native/init`、`native/dns` |
| `etcd/prepare` / `etcd/install` | 采集 etcd 成员与版本、分发安装包与证书，安装并启动 etcd 服务 |
| `cri/docker` | 安装 Docker 二进制、镜像仓库 TLS 证书、systemd 服务并启动 Docker 与 containerd |
| `image-registry` | 依赖 `image-registry/docker-compose`、`image-registry/keepalived`（HA VIP）、`image-registry/harbor` 或 `image-registry/docker-registry` |
| `image-registry/push` | 确保 Harbor 项目存在并把离线镜像推送到私有仓库 |
| `cri` | 依赖 `cri/crictl`、`cri/docker` 或 `cri/containerd`，K8s ≥ v1.24 且 Docker 场景追加 `cri/cridockerd` |
| `kubernetes/pre-kubernetes` | 分发 K8s 二进制、kubelet 配置、kube-vip 与证书等前置依赖 |
| `kubernetes/init-kubernetes` | 在初始化节点执行 `kubeadm init` 并下发 kubeconfig，配置控制平面端点本地 DNS |
| `kubernetes/join-kubernetes` | 生成 join 配置并执行 `kubeadm join`、下发 kubeconfig、配置节点角色与注解 |
| `kubernetes/certs` | 生成证书续期脚本、部署并启用 systemd service/timer |
| `cni` | 按 `cni.type` 依赖 `cni/calico`、`cni/cilium`、`cni/flannel`、`cni/kubeovn`；按 `cni.multi_cni` 追加 `cni/multi-cni/multus` 或 `spiderpool` |
| `storageclass` | 按 `storage_class.local.enabled` / `storage_class.nfs.enabled` 依赖 `storageclass/local` 或 `storageclass/nfs` |

## pre_hook

pre_hook 允许用户在创建集群之前，在对应的节点上执行脚本。

执行流程：
1. 如果 `scripts_dir` 下存在 `pre_install.sh`，则将其复制到所有远程节点的 `/etc/kubekey/scripts/pre_install.sh`
2. 按照 `pre_install_groups` 中定义的顺序，如果当前主机属于该组且 `{{ .scripts_dir }}/{{ group }}/pre_install.sh` 存在，则将其复制到 `/etc/kubekey/scripts/pre_install_group_{{ group }}.sh`
3. 如果存在，复制主机专属脚本 `pre_install_{{ .inventory_hostname }}.sh` 到 `/etc/kubekey/scripts/pre_install_{{ .inventory_hostname }}.sh`
4. 设置脚本文件权限为 0755
5. 如果存在，首先执行 `/etc/kubekey/scripts/pre_install.sh`
6. 按照 `pre_install_groups` 定义的顺序执行已复制的组脚本
7. 最后执行 `/etc/kubekey/scripts/pre_install_{{ .inventory_hostname }}.sh`（如果存在）

> **scripts_dir**：脚本目录，默认路径为 `work_dir/scripts`。  
> **inventory_hostname**：Inventory.yaml 文件中定义的 host 对应的名称。  
> **pre_install_groups**：有序的 inventory 组名列表，用于决定执行哪些组脚本以及执行顺序。主机仅执行其所属组的脚本。

## precheck

precheck 集群安装前，对集群节点进行检查是否满足集群安装条件。

**os_precheck**: 操作系统检查，包括：
- **主机名检查**: 验证主机名格式是否符合规范（仅包含小写字母数字字符、'.'或'-'，且必须以字母数字字符开头和结尾）
- **操作系统版本检查**: 验证当前操作系统是否在支持的操作系统发行版列表中，除非允许不支持的发行版设置
- **架构检查**: 验证系统架构是否为支持的架构（amd64或arm64）
- **内存检查**: 
  - 对于主节点：验证内存是否满足最小主节点内存要求
  - 对于工作节点：验证内存是否满足最小工作节点内存要求
- **内核版本检查**: 验证内核版本是否满足最低版本要求
**kubernetes_precheck**: Kubernetes 相关检查，包括：
- **IP地址检查**: 验证节点是否定义了 internal_ipv4 或 internal_ipv6，两者不能同时为空
- **KubeVIP检查**: 当使用 kube-vip 类型的控制平面端点时，验证 kube-vip 地址是否有效且未被使用
- **Kubernetes版本检查**: 验证 Kubernetes 版本是否满足最低版本要求
- **已安装Kubernetes检查**: 验证节点上是否已安装 Kubernetes，如果已安装则检查版本是否与配置的 kube_version 匹配
**network_precheck**: 网络连通性检查，包括：
- **网络接口检查**: 验证节点上是否存在配置的 IPv4 或 IPv6 网络接口
- **CIDR 配置检查**: 验证 Pod CIDR 和 Service CIDR 配置格式是否正确（支持双栈格式：ipv4_cidr/ipv6_cidr 或 ipv4_cidr,ipv6_cidr）
- **双栈网络支持检查**: 当配置双栈网络时，验证 Kubernetes 版本是否支持（v1.20.0+）
- **网络插件检查**: 验证配置的网络插件是否在支持列表中
- **网络地址空间检查**: 确保节点上可用的网络地址空间足够容纳配置的最大 Pod 数量
**etcd_precheck**: etcd 集群检查，包括：
- **部署类型校验**：校验 etcd 的部署类型（internal 或 external），并在 external 模式下确保 etcd 组不为空且节点数量为奇数
- **磁盘 IO 性能检查**：通过 fio 工具对 etcd 数据盘进行写入延迟测试，确保磁盘同步延迟（如 WAL fsync）满足集群要求
- **已安装 etcd 检查**：检测当前主机是否已安装 etcd 服务
**cri_precheck**: 容器运行时检查，包括：
- **容器管理器检查**: 验证配置的容器管理器是否在支持的列表中（docker 或 containerd）
- **containerd 版本检查**: 当使用 containerd 作为容器管理器时，验证 containerd 版本是否满足最低版本要求
**nfs_precheck**: NFS 存储检查，包括：
- **NFS 服务器数量检查**: 验证集群中只能有一个 NFS 服务器节点，确保 NFS 服务部署的唯一性
**image_registry_precheck**: 镜像仓库检查，包括：
- **镜像仓库必要软件检查**: 需检查 `docker_version` 和 `dockercompose_version` 均已配置且不为空。镜像仓库通过 docker_compose 进行安装，缺少必要软件会导致安装失败。

> **按分类跳过 / 筛选 precheck**：`kk create cluster` 同样支持 `--skip-tags` / `--tags` 过滤 precheck 子类别（precheck 角色内嵌于创建流程，其子类按 cri / os / cni 等打标签）。例如 `--skip-tags cri` 跳过容器运行时检查但保留其余检查；`--tags` 为白名单、会限制整个 playbook，因此关闭某一类建议用 `--skip-tags`。详见 [precheck 按分类筛选](precheck.md#按分类筛选检查)。

## init

init 阶段负责准备和构建集群安装所需的所有资源，包括：
- **软件包下载**: 下载 Kubernetes、容器运行时、网络插件等核心组件的二进制文件，确保所有必需的软件包都已准备就绪
- **Helm Chart 准备**: 获取和验证所需的 Helm Chart 包，为后续的应用程序部署做准备
- **容器镜像拉取**: 下载集群组件所需的 Docker 镜像，包括核心组件镜像和依赖镜像
- **离线包解包**: 当使用 `-a / --artifact` 指定离线包时，解包并复用其中的二进制、镜像与 Chart 资源（导出离线包见 [artifact_export.md](artifact_export.md)）
- **证书管理**: 生成集群安装和组件间通信所需的各种证书，包括 CA 证书、服务证书等

## install

install 阶段是 KubeKey 的核心安装阶段，按目标主机组依次执行：

- **基础环境**：`native` 完成磁盘/multipath、软件源、NFS（`native/nfs`）、NTP、网络与本地 DNS 初始化。
- **外部 etcd**：`etcd/prepare` → `etcd/install`（仅 `etcd.deployment_type=external`）。
- **镜像仓库**：`cri/docker` → `image-registry`（Harbor 或 docker-registry），随后在 `localhost` 执行 `image-registry/push`。
- **容器运行时与 Kubernetes**：`cri`（docker / containerd）→ `kubernetes/pre-kubernetes` → `kubernetes/init-kubernetes` → `kubernetes/join-kubernetes` → `kubernetes/certs`。
- **集群组件**：在 `kube_control_plane[0]` 上执行 `cni` 与 `storageclass`，通过 Helm 安装 CNI（calico / cilium / flannel / kubeovn，可选 multus / spiderpool）与 LocalPV / NFS provisioner。


## post_hook

post_hook 阶段在集群安装完成后执行，负责集群的最终配置和验证：

执行流程：
1. 如果 `scripts_dir` 下存在 `post_install.sh`，则将其复制到所有远程节点的 `/etc/kubekey/scripts/post_install.sh`
2. 按照 `post_install_groups` 中定义的顺序，如果当前主机属于该组且 `{{ .scripts_dir }}/{{ group }}/post_install.sh` 存在，则将其复制到 `/etc/kubekey/scripts/post_install_group_{{ group }}.sh`
3. 如果存在，复制主机专属脚本 `post_install_{{ .inventory_hostname }}.sh` 到 `/etc/kubekey/scripts/post_install_{{ .inventory_hostname }}.sh`
4. 设置脚本文件权限为 0755
5. 如果存在，首先执行 `/etc/kubekey/scripts/post_install.sh`
6. 按照 `post_install_groups` 定义的顺序执行已复制的组脚本
7. 最后执行 `/etc/kubekey/scripts/post_install_{{ .inventory_hostname }}.sh`（如果存在）

> **scripts_dir**：脚本目录，默认路径为 `work_dir/scripts`。  
> **inventory_hostname**：Inventory.yaml 文件中定义的 host 对应的名称。  
> **post_install_groups**：有序的 inventory 组名列表，用于决定执行哪些组脚本以及执行顺序。主机仅执行其所属组的脚本。
