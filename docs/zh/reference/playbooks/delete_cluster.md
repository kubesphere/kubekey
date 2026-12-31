# 删除集群 (delete_cluster.yaml)

`delete_cluster.yaml` 用于卸载整个 Kubernetes 集群及其相关组件，支持根据配置选择性清理资源。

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
  subgraph P3["Play 3 · k8s_cluster"]
    direction LR
    R3["uninstall/kubernetes"] --> R4["uninstall/cri"] --> R5["uninstall/storage"] --> R6["清理本地 DNS"]
  end
  subgraph P4["Play 4 · etcd · external"]
    direction LR
    R7["etcd/scaling_down"]
  end
  subgraph P5["Play 5 · image_registry"]
    direction LR
    R8["uninstall/image-registry"]
  end
  P1 --> P2 --> P3 --> P4 --> P5
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | all | `defaults/cli` | 加载默认变量与服务状态 |
| 3 | `k8s_cluster` | `uninstall/kubernetes` → `uninstall/cri` → `uninstall/storage` → post_tasks | 重置 kubeadm 状态并清理 K8s；`delete.cri=true` 且节点不属于 `image_registry` 时卸载 CRI；`delete.data=true` 时清理存储盘；`delete.dns=true` 时移除 hosts 标记段 |
| 4 | etcd | `etcd/scaling_down` | 仅 `delete.etcd=true` 且 `etcd.deployment_type=external` 时下线外部 etcd |
| 5 | `image_registry` | `uninstall/image-registry` | 仅 `delete.image_registry=true` 时卸载镜像仓库 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` | 基础环境与默认变量加载 |
| `uninstall/kubernetes` | `kubeadm reset`、移除证书续期 timer 与 kubeconfig、清理 KubeKey 目录 |
| `uninstall/cri` | 按容器管理器卸载 containerd / Docker 与 crictl |
| `uninstall/storage` | 按 `delete.data` 清理已挂载存储与数据 |
| `etcd/scaling_down` | 停止并移除外部 etcd 成员与服务 |
| `uninstall/image-registry` | 停止并清理 Harbor / docker-registry / Keepalived / Compose |

## 说明

- 删除集群前请确认已备份重要数据。
- 可通过 `delete` 配置项（如 `delete.cri`、`delete.etcd`、`delete.dns`、`delete.image_registry`）控制是否清理对应资源。
