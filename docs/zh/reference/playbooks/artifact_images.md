# 离线镜像同步 (artifact_images.yaml)

`artifact_images.yaml` 用于拉取集群所需的容器镜像，并将其推送到私有镜像仓库，常用于离线环境的镜像准备。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · localhost"]
    direction LR
    R2["defaults/cli"]
  end
  subgraph P3["Play 3 · localhost"]
    direction LR
    R3["download"] --> R4["image-registry/pull"] --> R5["image-registry/push"]
  end
  P1 --> P2 --> P3
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | localhost | `defaults/cli` | 加载默认变量与镜像清单 |
| 3 | localhost | `download` → `image-registry/pull` → `image-registry/push` | 下载资源，按 `pull` 标签拉取镜像，按 `push` 标签推送到 `image_registry` 指向的私有仓库 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` / `download` | 基础环境、默认变量与资源下载 |
| `image-registry/pull` | 拉取集群所需容器镜像 |
| `image-registry/push` | 确保目标 Harbor 项目存在并推送镜像包 |

## 说明

- 该 playbook 通常在 `localhost` 上执行。
- 推送目标仓库由 `image_registry` 配置决定。
