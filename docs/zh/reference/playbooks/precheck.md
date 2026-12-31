# 集群预检查 (precheck.yaml)

`precheck.yaml` 用于在集群安装或扩容前对节点进行环境和条件检查，确保满足操作系统、Kubernetes、网络、etcd、容器运行时及存储等各项要求。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all · always"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all · always"]
    direction LR
    R2["defaults/cli"] --> R3["precheck"]
  end
  subgraph META["precheck 子角色（按主机与 tag 分发）"]
    direction LR
    C1["inventory / image-registry/network / artifact<br/>localhost"]
    C2["os / network<br/>非 localhost · tag: os,network"]
    C3["kubernetes / etcd / nfs<br/>按主机组 · tag: kubernetes,etcd,nfs"]
    C4["cri / cni / storageclass / storage<br/>tag: cri,cni,storageclass,storage"]
  end
  P1 --> P2 --> R3 --> META
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | 标签 `always`，sudo 安全路径准备，不受筛选影响 |
| 2 | all | `defaults/cli` → `precheck` | 标签 `always` 加载默认变量；`precheck` 按 `precheck/meta/main.yaml` 调度 12 个子 role |

### Role 职责

| Role | 功能 |
|---|---|
| `defaults/cli` | 加载默认变量、架构与服务状态，供检查项使用 |
| `precheck/inventory` | localhost：校验 k8s/etcd 组非空且 etcd 节点数为奇数 |
| `precheck/image-registry/network` | localhost：校验镜像仓库证书与认证配置 |
| `precheck/artifact` | localhost · tag `artifact`：校验离线包扩展名与 MD5 |
| `precheck/os` | 非 localhost · tag `os`：主机名、发行版、架构、内存、内核、cgroup v2、CPU 微架构、sysctl、ulimit |
| `precheck/network` | 非 localhost · tag `network`：IP/网卡、双栈 CIDR、地址族匹配、CNI 合法性、Pod 地址空间 |
| `precheck/kubernetes` | k8s_cluster · tag `kubernetes`：kube-vip、K8s 版本、已安装版本、nftables 代理模式 |
| `precheck/etcd` | etcd · tag `etcd`：部署类型、目标版本、磁盘 WAL fsync 性能、stacked etcd 警告 |
| `precheck/cri` | tag `cri`：容器管理器、containerd 版本/兼容性、Docker live-restore |
| `precheck/cni` | localhost · tag `cni`：Calico/Cilium/Kube-OVN 与 K8s 版本兼容性、Spiderpool 组合限制 |
| `precheck/storageclass` | localhost · tag `storageclass`：localpv provisioner 版本 |
| `precheck/storage` | tag `storage`：Web 安装器存储盘校验 |
| `precheck/nfs` | nfs · tag `nfs`：NFS 服务器节点唯一性 |

## 按分类筛选检查

precheck 支持按分类（tag）对检查项进行筛选，便于只运行或跳过特定类别的检查：

- **白名单（只跑指定的类）**：`kk precheck --tags cri,os` 仅执行容器运行时（cri）与操作系统（os）检查，其余类别全部跳过；也可用位置参数：`kk precheck cri os`。
- **黑名单（跳过指定的类）**：`kk precheck --skip-tags cri` 执行除容器运行时以外的所有检查。`--skip-tags` 是“关闭某一类校验、其余照跑”的推荐用法。

不指定任何筛选时，`kk precheck` 会运行全部检查类别。标签为 `always` 的角色（如 `native/root`、`defaults`）始终执行，不受筛选影响。

> **在创建 / 扩缩容 / 升级流程中同样可用**：precheck 角色内嵌于 `kk create cluster`、`kk add nodes`、`kk upgrade` 等流程。对这些命令传入 `--skip-tags` / `--tags` 也会按同样的分类过滤 precheck（例如 `kk create cluster --skip-tags cri` 跳过容器运行时检查但正常安装集群）。注意在这些全流程命令中 `--tags` 是覆盖整个 playbook 的白名单，因此“关闭某一类 precheck”请优先用 `--skip-tags`。

可用的分类标签：`artifact`、`cri`、`cni`、`storageclass`、`os`、`network`、`storage`、`kubernetes`、`etcd`、`nfs`。

## 说明

- 任何一项检查未通过，playbook 将停止执行，并返回对应的错误信息。
- 建议在正式安装或添加节点前始终先运行此 playbook，以避免中途失败。

## 已知问题

- **runc 在 Ubuntu 20.04（5.4 内核）遮掩路径失败**：runc ≥ v1.3.6 遮掩 `/proc` 路径时挂载带 `nr_blocks=1,nr_inodes=1` 的只读 tmpfs（opencontainers/runc#5275）。Ubuntu 20.04 官方 5.4 内核携带 Canonical 私有 `mm/shmem.c` 补丁，强制 `nr_inodes ≥ 2`，拒绝该挂载并返回 `EINVAL`，导致每个 Pod 启动失败（`can't mask dir "/proc/acpi": ... invalid argument`，详见 opencontainers/runc#5348）。该补丁不在 mainline / stable 内核，也不在 Ubuntu 22.04+（5.15+），因此 Debian、RHEL/CentOS、Ubuntu 22.04+ 等节点不受影响。runc v1.5.1+ 已自带 fallback（`nr_inodes=2`）根治。KubeKey 默认安装的 runc（containerd 模式 v1.3.6 / v1.4.3）在 Ubuntu 20.04 + 5.4 内核节点上会触发此问题；当前 precheck 不做拦截，建议将受影响的节点升级 runc 至 v1.5.1+ 或升级发行版。
