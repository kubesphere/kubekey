# 凭据与安全

## 设置同命名空间 SSH 凭据

在与 KKCluster 及其 Inventory 相同的**管理集群**命名空间中，为每台主机或每个凭据边界创建一个 Secret。请使用来自密钥管理系统的密钥，或使用已限制为操作员可读的 SSH 私钥文件。

```sh
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$WORKLOAD_NAMESPACE" \
  create secret generic cp-0-ssh --type=kubernetes.io/ssh-auth \
  --from-file=ssh-privatekey=/secure/path/cp-0.key
```

在 `KKCluster.spec.inventory` 的对应主机条目中引用它。

```yaml
- name: cp-0
  connector:
    type: ssh
    host: 192.0.2.11
    port: 22
    user: ubuntu
    secretRef:
      name: cp-0-ssh
      privateKeyKey: ssh-privatekey
```

SSH connector 支持现有的 `password` 和 `private_key` 字段。建议使用 `secretRef.privateKeyKey` 引用存储在 Kubernetes Secret 中的私钥。不要将凭据写入纳入版本控制的清单、shell 历史或收集到的日志中。

## 迁移与轮换凭据

1. 记录每个受影响绑定的 binding ID、主机、端口、当前 SSH 用户和 provider ID。在更改正在使用的凭据前，先让相关的执行尝试结束。
2. 准备替换 Secret，并在对应主机上授权新的 key 或密码。将内联 `connector.password` 和遗留私钥路径迁移到 `connector.secretRef`。对于使用遗留 SSH 私钥注解 `kkcluster.infrastructure.cluster.x-k8s.io/ssh-auth` 的环境，请将每台主机映射到其实际使用的 Secret 和数据 key。
3. 验证新 Secret 引用的连通性、主机身份以及最新的 host-check 结果。确认 binding 和 provider ID 与记录值一致。所有主机都切换到显式引用后，再移除旧注解。
4. 在验证通过且使用旧凭据的尝试全部结束后，退役旧凭据。如果新凭据失败，恢复到上一个已知可用的 Secret 引用，并在继续前重新验证。若凭据已暴露，应立即签发替换凭据并吊销泄露凭据。

## 为 CABPK 授权 SSH 访问

请使用能够以非交互方式执行所需命令（`sudo -n`）且不需要 TTY 的账号。CAPKK 通过 SSH connector 的 SFTP `PutFile` 下发引导文件（kubeadm 配置、证书和 cloud config），该过程不会通过 sudo 提权。因此，SSH 用户必须对目标路径（包括 `/etc/kubernetes` 及其子目录）具备直接写权限。

`root` 是最简单的选择。对于非 root 账号，除命令执行所需的 `sudo -n` 外，还必须授予这些路径的直接写权限，并在预检阶段按发布版本的 CABPK 输入验证完整引导路径。

connector 范围内的命令脱敏、敏感文件下发和受管 executor 门控会在后续加固 PR 中跟踪。

## 核验身份与授权

| 身份 | 范围 |
| --- | --- |
| `capkk-controller-manager` | 协调 CAPKK 资源、授权受管执行尝试，并通过 `capkk-webhook-service` 提供 CAPKK 校验 webhook。续约 `controller-leader-election-capkk`。 |
| `kk-controller-manager` | 在 CAPKK 发布版中，仅协调带有 `kubekey.kubesphere.io/source: capkk` 注解的 KubeKey 资源。通过 `kk-webhook-service` 提供 Playbook 默认值 webhook，并续约 `controller-leader-election-kk`。 |
| 受管 executor ServiceAccount | 使用按执行尝试创建的命名空间 Role，仅可访问指定 Playbook、其 status，以及必要时指定的 Inventory。仅 localhost 的组件执行尝试不会授予 Inventory 权限。 |

合并后的 chart 为每个 manager 授予显式 ClusterRole 规则，以及用于其 Lease 的命名空间级 Role。请在多个续约周期内检查 provider 命名空间中的两个 Lease。确认某个 executor ServiceAccount 可以读取其指定 Playbook 并更新已授权的 status，但不能枚举 Secret、创建 Pod、修改 Lease 或管理 RBAC。

CAPKK 管理器使用受保护的工作负载集群连接，为组件执行尝试签发短期 `TokenRequest`。该身份仅限于该组件已批准的资源和动作。只能将该执行尝试的只读 kubeconfig 用于相关工作负载 API 命令。管理集群 API 流量和 Playbook status 更新仍使用 Pod 的管理集群身份。确认临时凭据和绑定在完成后被移除。如果操作过程中授权过期，请先核实已完成的动作，再请求新的执行尝试。参见 [Kubernetes ServiceAccount credentials](https://kubernetes.io/docs/reference/access-authn-authz/service-accounts-admin/)。

## 清理旧的管理员 kubeconfig 副本

检查升级后的节点上是否仍有旧版 CAPKK 工作流分发的 `/etc/kubernetes/admin.conf` 副本。确认使用方并建立权限范围受限的替代 kubeconfig 后，再删除这些副本以及共享卷/备份中的副本。请保留 kubeadm 仍然需要的控制平面文件。对已暴露的证书，按其身份和权限进行处置。删除文件并不会使其客户端证书副本立即失效；在相关信任或权限过期/吊销前，这些副本仍可继续使用。旧的 `system:masters` 凭据会绕过常规 RBAC，因此如果此类凭据泄露，需要评估集群客户端 CA 的应对方案。参见 [kubeadm certificate management](https://kubernetes.io/docs/tasks/administer-cluster/kubeadm/kubeadm-certs/)。
