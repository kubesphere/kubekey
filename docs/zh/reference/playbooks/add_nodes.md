# 添加节点 (add_nodes.yaml)

`add_nodes.yaml` 用于向已有的 Kubernetes 集群添加新节点，支持添加 etcd 节点、工作节点或控制平面节点。

## 架构图

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  HPRE["hook/pre_install.yaml"]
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
    R8["etcd/prepare"] --> R9["etcd/backup"]
  end
  subgraph P7["Play 7 · etcd · serial 1 · 新增节点"]
    direction LR
    R10["etcd/scaling_up/learner"] --> R11["etcd/install"] --> R12["etcd/scaling_up/promote"]
  end
  subgraph P8["Play 8 · etcd · 新增节点"]
    direction LR
    R13["etcd/postprocess"]
  end
  subgraph P9["Play 9 · kube_control_plane · serial 1"]
    direction LR
    R14["kubernetes/sync-etcd-config"]
  end
  subgraph P10["Play 10 · k8s_cluster · add_nodes"]
    direction LR
    R15["cri"] --> R16["kubernetes/pre-kubernetes"] --> R17["kubernetes/init-kubernetes"] --> R18["kubernetes/join-kubernetes"] --> R19["kubernetes/certs"]
  end
  HPOST["hook/post_install.yaml"]
  P1 --> HPRE --> P3 --> P4 --> P5 --> P6 --> P7 --> P8 --> P9 --> P10 --> HPOST
```

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `native/root` | sudo 安全路径准备 |
| 2 | import | `hook/pre_install.yaml` | 执行全局、分组与节点专属前置脚本 |
| 3 | all | `defaults/cli` → `precheck` | 加载默认变量并检查新节点是否满足加入条件 |
| 4 | localhost | `certs/init` → `download` | 生成/更新证书并下载新增节点所需资源 |
| 5 | etcd / k8s_cluster / image_registry / nfs | `native` | 初始化新节点 OS 环境 |
| 6 | etcd | `etcd/prepare` → `etcd/backup` | 仅 `etcd.deployment_type=external` 时采集成员状态、分发包与证书并在 leader 备份 |
| 7 | etcd | `etcd/scaling_up/learner` → `etcd/install` → `etcd/scaling_up/promote` | `serial: 1`；仅 external 且主机在 `need_installed_etcd` 且未安装 etcd 时，以 learner 加入、安装服务、提升为投票成员 |
| 8 | etcd | `etcd/postprocess` | 刷新 `etcd.env`，仅单成员时重启 etcd |
| 9 | `kube_control_plane` | `kubernetes/sync-etcd-config` | `serial: 1`；仅 external 且存在新增 etcd、kube-apiserver 已 active 时更新 apiserver etcd 配置 |
| 10 | `k8s_cluster` | `cri` → `kubernetes/pre-kubernetes` → `kubernetes/init-kubernetes` → `kubernetes/join-kubernetes` → `kubernetes/certs` | 按 `add_nodes` 列表过滤；`join-kubernetes` 仅在服务状态 `not-found` 时执行，`kubernetes/certs` 仅控制面且 `kubernetes.certs.renew=true` 时执行 |
| 11 | import | `hook/post_install.yaml` | 备份控制面配置、执行安全增强与后置脚本 |

### Role 职责

| Role | 功能 |
|---|---|
| `native/root` / `defaults/cli` / `precheck` / `certs/init` / `download` / `native` | 与 create_cluster 同义，见 [create_cluster.md](create_cluster.md) |
| `etcd/prepare` | 采集 etcd 节点状态与成员列表、校验已安装版本、分发安装包、同步证书 |
| `etcd/backup` | 定位 leader 并在 leader 节点执行数据备份 |
| `etcd/scaling_up/learner` | 等待已安装 etcd 节点健康，从现有节点把新成员以 learner 身份加入 |
| `etcd/install` | 根据条件安装并启动 etcd 服务 |
| `etcd/scaling_up/promote` | 将 learner 提升为投票成员并等待 etcd 健康 |
| `etcd/postprocess` | 刷新 `etcd.env`；缩容后若仅剩一个成员则重启 etcd |
| `kubernetes/sync-etcd-config` | 更新 kube-apiserver 的 etcd 配置并等待本节点 apiserver 就绪 |
| `cri` / `kubernetes/pre-kubernetes` | 安装容器运行时与 K8s 前置依赖 |
| `kubernetes/init-kubernetes` | 配置控制平面端点本地 DNS 并初始化集群（已在集群中时按条件跳过） |
| `kubernetes/join-kubernetes` | 生成 join 配置、执行 `kubeadm join`、同步 kubeconfig 与节点注解 |
| `kubernetes/certs` | 部署证书自动续期脚本与 systemd timer |
