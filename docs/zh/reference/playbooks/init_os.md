# 初始化操作系统 (init_os.yaml)

`init_os.yaml` 用于初始化集群节点的操作系统环境，包括系统配置、软件包安装和证书准备，适用于集群安装前的节点准备工作。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all"]
    direction LR
    R2["defaults/cli"]
  end
  subgraph P3["Play 3 · localhost"]
    direction LR
    R3["certs/init"] --> R4["download"]
  end
  subgraph P4["Play 4 · etcd / k8s_cluster / image_registry / nfs"]
    direction LR
    R5["native"]
  end
  P1 --> P2 --> P3 --> P4
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | all | `defaults/cli` | 按版本加载默认变量并探测服务状态 |
| 3 | localhost | `certs/init` → `download` | 生成集群证书并下载二进制与镜像资源 |
| 4 | etcd / k8s_cluster / image_registry / nfs | `native` | 执行 multipath、磁盘、软件源、NFS、NTP、网络、hostname 与本地 DNS 初始化 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` | 基础环境与默认变量加载 |
| `certs/init` | 生成根 CA 与 Kubernetes / etcd / 镜像仓库证书 |
| `download` | 下载并校验集群所需二进制与镜像 |
| `native` | OS 初始化聚合 role，按主机组调度 8 个子 role，详见 [create_cluster.md](create_cluster.md) |

## 说明

- 此 playbook 本身不会实际部署 Kubernetes 或 CRI；其主要目的是完成节点的操作系统级准备。
- 可在正式执行 `create_cluster.yaml` 前，使用此 playbook 批量初始化节点环境。
