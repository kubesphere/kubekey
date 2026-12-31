# 证书续期 (certs_renew.yaml)

`certs_renew.yaml` 用于为 Kubernetes 集群自动续期服务工作证书（**不包含 CA 证书**）。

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
    R3["certs/init"]
  end
  subgraph P4["Play 4 · all"]
    direction LR
    R4["certs/renew"]
  end
  subgraph META["certs/renew 子角色（按主机组）"]
    direction LR
    C1["certs/renew/etcd<br/>etcd 组 · 重启 etcd"]
    C2["certs/renew/kubernetes<br/>控制面 · 重启控制面 Pod"]
    C3["certs/renew/image-registry<br/>镜像仓库组"]
  end
  P1 --> P2 --> P3 --> P4 --> META
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | all | `defaults/cli` | 加载默认变量与服务状态 |
| 3 | localhost | `certs/init` | 准备 CA 与证书签发配置 |
| 4 | all | `certs/renew` | 按 `certs/renew/meta/main.yaml` 分发到 etcd、控制面与镜像仓库节点，检测并续期工作证书 |

### Role 职责

| Role | 功能 |
|---|---|
| `certs/init` | 生成/准备根 CA 与组件证书 |
| `certs/renew/etcd` | 分发 CA、服务端证书与私钥；仅当 etcd 由 systemd 管理时自动重启 etcd |
| `certs/renew/kubernetes` | 更新控制面证书并重启静态 Pod |
| `certs/renew/image-registry` | 更新镜像仓库节点证书 |

## 说明

- CA 根证书不会被自动续期；如需更换 CA，请手动处理或使用重新创建集群的方式。
- 建议在证书临近过期前提前执行此 playbook，以避免服务中断。
- 只有当 Kubekey 在目标节点上检测到由 systemd 管理的 `etcd.service` 时才会自动重启；否则只会更新证书文件，重启需要由节点自身的管理层来完成。
