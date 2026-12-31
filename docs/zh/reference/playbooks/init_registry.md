# 初始化镜像仓库 (init_registry.yaml)

`init_registry.yaml` 用于在指定节点上初始化并部署私有镜像仓库（如 Harbor），包括预检查、资源下载、证书生成及仓库安装。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all"]
    direction LR
    R2["defaults/cli"] --> R3["precheck/image-registry"]
  end
  subgraph P3["Play 3 · localhost"]
    direction LR
    R4["certs/init"] --> R5["download"]
  end
  subgraph P4["Play 4 · image_registry · always"]
    direction LR
    R6["native/init"] --> R7["native/dns"] --> R8["cri/docker"] --> R9["image-registry"]
  end
  P1 --> P2 --> P3 --> P4
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | all | `defaults/cli` → `precheck/image-registry` | 加载默认变量；校验 Docker/Docker Compose 版本、Harbor / docker-registry 配置与 HA VIP 参数 |
| 3 | localhost | `certs/init` → `download` | 生成镜像仓库证书并下载相关软件包与镜像 |
| 4 | `image_registry` | `native/init` → `native/dns` → `cri/docker` → `image-registry` | 带 `always` 标签；初始化系统与本地 DNS、安装 Docker、部署 Harbor 或 docker-registry |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` / `certs/init` / `download` | 基础环境、默认变量、证书与资源准备 |
| `precheck/image-registry` | 校验镜像仓库默认值、Harbor/docker-registry 安装前置条件与 HA VIP 配置 |
| `native/init` | 设置主机名、同步并执行初始化脚本 |
| `native/dns` | 更新本地 DNS 条目并写入镜像仓库与控制平面端点解析 |
| `cri/docker` | 安装 Docker 二进制、仓库 TLS 证书、systemd 服务并启动 |
| `image-registry` | 依赖 `image-registry/docker-compose`、`keepalived`（HA VIP）、`harbor` 或 `docker-registry` |

## 说明

- 目前支持的镜像仓库类型包括 Harbor 和 docker-registry，具体由 `image_registry.type` 决定。
- 若使用 Harbor，请确保已正确配置 `docker_version` 与 `dockercompose_version`。
