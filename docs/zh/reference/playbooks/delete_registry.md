# 删除镜像仓库 (delete_registry.yaml)

`delete_registry.yaml` 用于卸载已部署的私有镜像仓库（如 Harbor 或 docker-registry），并清理本地 DNS 解析配置。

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
  subgraph P3["Play 3 · image_registry"]
    direction LR
    R3["uninstall/image-registry"] --> R4["清理本地 DNS"]
  end
  P1 --> P2 --> P3
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | all | `defaults/cli` | 加载默认变量与服务状态 |
| 3 | `image_registry` | `uninstall/image-registry` → post_tasks | 按 `image_registry.type` 卸载仓库；`delete.dns=true` 时移除 hosts 标记段 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` | 基础环境与默认变量加载 |
| `uninstall/image-registry` | 依赖 `uninstall/image-registry/harbor` 或 `docker-registry`、`keepalived`、`docker-compose`（`delete.cri=true` 时） |

## 说明

- 删除镜像仓库前，请确保该仓库中已无集群运行所依赖的镜像，或已做好镜像迁移。
- 此操作仅卸载镜像仓库服务，不会删除集群中的容器运行时或 Kubernetes 组件。
