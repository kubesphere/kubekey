# 删除节点 (delete_nodes.yaml)

`delete_nodes.yaml` 用于安全地从集群中移除指定的节点，包括从 Kubernetes 中驱逐和删除节点、etcd 下线、CRI 卸载及 DNS 清理。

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
  subgraph P3["Play 3 · etcd"]
    direction LR
    R3["etcd/prepare"]
  end
  subgraph P4["Play 4 · etcd · serial 1"]
    direction LR
    R4["etcd/scaling_down"]
  end
  subgraph P5["Play 5 · etcd · 剩余节点"]
    direction LR
    R5["etcd/postprocess"]
  end
  subgraph P6["Play 6 · kube_control_plane · serial 1"]
    direction LR
    R6["校验至少保留一个控制面"] --> R7["kubernetes/sync-etcd-config"]
  end
  subgraph P7["Play 7 · k8s_cluster · delete_nodes"]
    direction LR
    R8["cordon / drain / 删除节点"] --> R9["uninstall/kubernetes"] --> R10["uninstall/cri"] --> R11["uninstall/storage"] --> R12["清理本地 DNS"]
  end
  subgraph P8["Play 8 · etcd"]
    direction LR
    R13["etcd"]
  end
  subgraph P9["Play 9 · image_registry"]
    direction LR
    R14["uninstall/image-registry"]
  end
  P1 --> P2 --> P3 --> P4 --> P5 --> P6 --> P7 --> P8 --> P9
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | all | `defaults/cli` | 加载默认变量与服务状态 |
| 3 | etcd | `etcd/prepare` | 仅 `delete.etcd=true` 且 external 时采集 etcd 状态 |
| 4 | etcd | `etcd/scaling_down` | `serial: 1`；仅 external 且主机在 `need_uninstall_etcd` 时串行下线成员 |
| 5 | etcd | `etcd/postprocess` | 对未移除的 etcd 节点刷新 `etcd.env` |
| 6 | `kube_control_plane` | pre_tasks 校验 + `kubernetes/sync-etcd-config` | `serial: 1`；确保删除后至少保留一个已安装的控制面节点，并向剩余控制面同步 etcd 配置 |
| 7 | `k8s_cluster` | pre_tasks → `uninstall/kubernetes` → `uninstall/cri` → `uninstall/storage` → post_tasks | pre_tasks 委派至保留的控制面执行 `cordon`、`drain`、Calico `calicoctl delete node`、`kubectl delete node`；roles 仅作用于 `delete_nodes`；`delete.dns=true` 时移除 hosts 标记段 |
| 8 | etcd | `etcd` | 仅 external 且 `delete.etcd=true` 且节点在 `delete_nodes` 时清理 etcd 残留 |
| 9 | `image_registry` | `uninstall/image-registry` | 仅 `delete.image_registry=true` 且节点在 `delete_nodes` 时卸载镜像仓库 |

### Role 职责

| Role | 功能 |
|---|---|
| `etcd/prepare` / `etcd/scaling_down` / `etcd/postprocess` | 采集状态、从 etcd 集群移除成员、刷新剩余节点配置 |
| `kubernetes/sync-etcd-config` | 更新 kube-apiserver 的 etcd 端点配置并等待就绪 |
| `uninstall/kubernetes` | 通过 `kubeadm reset` 重置节点、移除证书续期 timer 与 kubeconfig、清理 KubeKey 残留文件 |
| `uninstall/cri` | 依赖 `uninstall/cri/containerd`、`uninstall/cri/docker`、`uninstall/cri/crictl`，按当前容器管理器卸载运行时 |
| `uninstall/storage` | 仅 `delete.data=true` 时生成并执行存储盘清理脚本 |
| `etcd` | 在待删除 etcd 节点上执行服务与数据清理 |
| `uninstall/image-registry` | 按仓库类型停止并清理 Harbor / docker-registry / Keepalived / Docker Compose |

## 说明

- 删除节点前请确保该节点上的业务已迁移或备份。
- 控制平面节点删除操作会额外触发安全校验，防止误删导致集群失控。
