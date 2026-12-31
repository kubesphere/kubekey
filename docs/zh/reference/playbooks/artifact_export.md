# 离线包导出 (artifact_export.yaml)

`artifact_export.yaml` 用于导出完整的离线安装包（artifact），便于在无网络环境中部署集群。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all · package"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all"]
    direction LR
    R2["defaults/cli"]
  end
  subgraph P3["Play 3 · localhost · package"]
    direction LR
    R3["download"] --> R4["download/package"]
  end
  P1 --> P2 --> P3
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | 带 `package` 标签，准备 sudo 环境 |
| 2 | all | `defaults/cli` | 按目标版本加载下载清单与默认变量 |
| 3 | localhost | `download` → `download/package` | 均带 `package` 标签：下载二进制与镜像，随后校验 Helm 并打包导出离线包 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` | 基础环境与默认变量加载 |
| `download` | 按架构与版本解析下载地址、拉取二进制与镜像 |
| `download/package` | 重置 artifact 目录、复制二进制与镜像并导出离线包 |

## 说明

执行此 playbook 时，请确保已配置好所需下载的组件版本及镜像列表，以便打包的内容完整可用。
