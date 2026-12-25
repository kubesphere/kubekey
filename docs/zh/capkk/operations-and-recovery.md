# 运维、恢复与管理集群迁移

以下命令均针对管理集群执行。示例中，`MGMT_KUBECONFIG` 选择该集群，`NS` 是工作负载对象所在命名空间，`INV` 是其 Inventory，`MACHINE` 是受影响的 KKMachine。

## 配置运行时路径与版本默认值

两个管理器都会将 `capkk-config` 挂载到 `/etc/capkk/config`，并通过 `CAPKK_CONFIG_FILE` 读取 `config.yaml`。可通过 chart 的 `capkkConfig` values 设置路径，或在应用 Kustomize 部署前修改 ConfigMap。

| Key | 默认值 |
| --- | --- |
| `projectDir` | `/capkk/project/` |
| `binaryDir` | `/capkk/kubekey/` |
| `workDir` | `/kubekey/` |
| `cloudConfigPath` | `/capkk/cloud/cloud-config` |
| `kubeconfigPath` | `/capkk/cloud/kubeconfig` |
| `defaultsDir` | `/etc/capkk/defaults` |

请设置绝对路径，并在所有使用该路径的位置准备好所引用的文件或卷。凭据应保存在 Secret 中。executor 镜像、拉取策略和日志详细级别可通过 chart 的 `executor` values 配置；也可通过发布生成器的 `KK_EXECUTOR_IMG`、`TAG`、`EXECUTOR_IMAGE_PULLPOLICY` 和 `EXECUTOR_VERBOSE` Make 变量配置。

executor 通过 local connector 以 `sudo -SE` 执行 playbook 命令，并依赖 `awk` 等常用工具。请确保 executor 镜像包含 `sudo` 以及所选 playbook 需要的 shell 工具。对于组件安装，还需确保 binary/artifact 卷中包含 playbook 引用的 chart 和软件包（例如 `{{ .binary_dir }}` 下的 CNI 和 local StorageClass chart）。

对于版本覆盖，两个管理器会将 `capkk-defaults` 挂载到 `/etc/capkk/defaults`。可在 Helm 的 `defaultsOverrides` 下设置 `v1.32.yaml` 这样的 key，或在 Kustomize 的 `capkk-defaults.data` 中设置。每个值都是一份完整 KubeKey `Config` 的文本，且包含 `spec` 映射。建议从对应的 [core default](../../../builtin/defaults/) 开始，再修改需要固定的版本。CAPKK 会优先选择匹配的 minor 版本文件，其次是 `defaults.yaml`，最后才是内置默认值。显式的 cluster 或 machine 覆盖项仍会在所选文件之上继续生效。如果你设置了不同的 `defaultsDir`，请将这些文件放到该路径下。

## 检查并核验被隔离的主机

```sh
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$NS" get inventory "$INV" \
  -o jsonpath='{.metadata.annotations.infrastructure\.cluster\.x-k8s\.io/capkk-spec}'
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$NS" get kkmachine "$MACHINE" \
  -o jsonpath='{.spec.operation}'
```

1. 记录主机与 binding ID、Machine 和 KKMachine UID、provider ID、operation 与 attempt，以及所有待处理的 revocation。解码 Inventory 的 `infrastructure.cluster.x-k8s.io/capkk-spec` 注解，检查 `bindings` 中的 `Quarantined`、`quarantine.reason` 和清理证据。检查对应 Playbook 的 `infrastructure.cluster.x-k8s.io/capkk-playbook` 注解以及该 attempt 的 executor Pod 状态。
2. 确认旧 executor 已退出、其 dispatch 已关闭，且该 attempt 的 SSH 命令没有仍在执行。吊销 token 或发现 Pod 已不存在，并不能证明已经发出的 SSH 命令的执行结果。
3. 使用独立的只读访问方式，对比主机上的 kubelet 状态、进程参数、bootstrap/cleanup 标记以及集群端点与绑定记录是否一致。如果工作负载 API 可达，还应比对 Node UID、名称和 provider ID。身份不匹配或主机不可达时，绑定会保持隔离状态。
4. 先修正失败原因。如果清理或引导已经完成，让控制器协调到已验证的结果。如果需要新的尝试且旧 attempt 已关闭，可使用下面的受限恢复请求。

## 授权重试或交接主机

准备一个包含受影响对象当前值的 `grant.json`。`requestID` 必须对本次请求唯一，`actor` 标识批准操作的人员。grant 与注解必须包含相同的字段和值。

```json
{
  "namespace": "workloads",
  "machineUID": "<KKMachine metadata.uid>",
  "bindingID": "<spec.operation.bindingID>",
  "operationID": "<spec.operation.operationID>",
  "attempt": 1,
  "requestID": "<unique request ID>",
  "action": "retry",
  "actor": "<approved operator>",
  "reason": "<verification outcome>",
  "auditRef": "<incident or change record>"
}
```

部署管理员需要将包含该对象的 JSON 数组写入 CAPKK 管理器的 `CAPKK_MACHINE_RECOVERY_GRANTS`，并等待 rollout 完成。请求方需要具备对指定 KKMachine 打注解的 Kubernetes RBAC 权限。

```sh
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$NS" annotate kkmachine "$MACHINE" \
  "infrastructure.cluster.x-k8s.io/capkk-recovery-request=$(cat grant.json)" --overwrite
```

准备就绪后，允许控制器继续协调并检查 operation 与 binding。`retry` 只会授权对同一 binding 的一次新 attempt，并保留自动重试预算。在该授权 attempt 记录终态结果前保留 grant；完成后移除 grant 和请求注解。如果 CAPKK 报告 `RecoveryNotAuthorized`，请对比当前生效 grant、注解内容和当前 attempt 详情。

如需人工交接，请单独获取 `action: "handover"` 的授权，并填写 reason 和 audit reference。此时 KKMachine 必须处于删除中、operation 未确认、binding 已隔离，且旧 executor 和 grant 已清理。需要在 audit reference 中记录物理交接和后续处置计划。确认 Inventory 记录了 `handoverAudit`，并且 CAPKK 保留了不可变的 `capkk-handover-*` 审计 Secret。该主机将继续留在分配池之外，其自动清理由具名操作员接管。

## 整集群拆除

删除 CAPI Cluster，并跟踪其 Machine、KKMachine 和 Inventory finalizer。对于从未实际使用过的预留主机，CAPKK 在确认主机未发生变更后可以直接释放。对于已使用的主机，CAPKK 会在 KKMachine 退出前记录已验证的本地清理结果。在运行中的集群里，只有在旧的 CAPI Machine 和工作负载 Node 已退出且节点身份检查通过后，主机才可被重用。

整集群拆除期间，最后一个控制平面可能会让工作负载 API 下线。只有在所有已记录的 Machine 和 KKMachines 都已退出，并且每台已认领主机都具备已验证清理或独立交接证据后，Inventory finalization 才能继续。属于待删除 Inventory 的主机会继续留在池外。未确认记录会继续保护 Inventory，即使之前的 Machine 对象已经消失。请通过已验证的重试或授权交接来处理剩余记录，并保留其审计轨迹。

## 迁移到另一个管理集群

1. 在两个管理集群上安装兼容且版本匹配的 provider，并确认 admission 正常工作。记录源端 Cluster、KKCluster、Inventory 和 Machine 的 UID、binding ID、provider ID，以及退役和隔离证据。批准 migration ID、已认证的迁移主体、源/目标范围以及 binding digest。
2. 冻结源端新的 dispatch，并等待活跃 attempt 收敛。对于已发现的对象，在旧操作收敛且临时授权撤销前，保持 `clusterctl.cluster.x-k8s.io/block-move`。使用 `--dry-run` 检查 move 范围。以维护模式准备目标端，使其在部分迁移期间不能 dispatch。如果使用目标端控制器门控，请保持 CAPKK 和通用 admission handler 启用。
3. 在目标命名空间中，单独预置 move 图之外的 SSH Secret，并保持引用的名称和数据 key 不变。将目标授权安装到 `CAPKK_INVENTORY_MIGRATION_SCOPES` 中，作为本次迁移的一部分。该授权必须与 Inventory `infrastructure.cluster.x-k8s.io/capkk-spec` 注解中的已批准 `migration` 记录、迁移主体以及真实的目标 Cluster/KKCluster UID 完全一致。计划在迁移受管 Inventory 记录之前先创建目标 owner。参见 [admission 配置](../../../config/capkk/README.md)。
4. 预检通过后移除源端 move block。保持源端 dispatch 冻结，并使用已批准的主体执行 move。

   ```sh
   clusterctl move --kubeconfig "$SOURCE_KUBECONFIG" \
     --to-kubeconfig "$TARGET_KUBECONFIG" --namespace "$NS"
   ```

5. 如果中断，在重试前先核对目标端当前 owner UID、binding digest 和目标授权。重试可以补齐已批准但缺失的记录，同时保留现有绑定和更新的退役证据。若存在 owner 或 binding 冲突，请先解决再重试。保留历史 Playbook 作为证据，并确认它们不会在 UID 变化后创建新的 executor。
6. 在目标端重新检查 SSH 和主机身份，包括被隔离主机和缺失凭据。确认 binding ID、主机目标和 provider ID 完全一致，且不存在两个管理器同时向同一主机 dispatch 的情况。确认交接完成后，撤销临时迁移授权和该主体的迁移专用权限。清理源端过期凭据，然后恢复目标端协调。

参见 [clusterctl move semantics](https://cluster-api.sigs.k8s.io/reference/clusterctl/commands/move.html)。

## 升级或回滚 executor 与 project

Docker 构建会将共享核心 role 和 CAPKK playbook 入口组装到 `/capkk/project/`。如需构建覆盖卷，请在与目标 executor 镜像相同的源码修订上执行。

```sh
./hack/assemble-capkk-project.sh --verify-only
./hack/assemble-capkk-project.sh /path/to/new-project
```

将生成内容放到一个新的 PVC 根目录下，并确保每个 executor 命名空间都可访问该 PVC。当设置 `CAPKK_VOLUME_PROJECT` 时，CAPKK 管理器会将该 PVC 以只读方式挂载到 `/capkk/project/`。请复制完整的组装后 project，包括 `roles/` 和 `playbooks/`。project 覆盖必须提供所选 playbook 的完整依赖树。

1. 记录当前 manager 和 executor digest、project PVC、role 输入、provider ID 和绑定关系。在采用 core 默认值前，先固定已确认的遗留值。暂停新的 dispatch，并等待活跃 attempt 结束。安装兼容的 CRD，并在剩余 attempt 关闭前保留其所需权限。
2. 通过 CAPKK chart 或 `clusterctl` 发布版本同时升级两个 manager 镜像。固定 executor 镜像；如果使用 project PVC，请在同一次 rollout 中更新 `CAPKK_VOLUME_PROJECT`。不设置 `CAPKK_VOLUME_PROJECT` 时，将使用镜像内已组装的 project。设置镜像拉取策略，并将 executor 日志级别设置为数字（例如 `4`）。
3. 使用 `./hack/verify-capkk-release.sh` 校验安装输入。对于 `clusterctl` 发布版本，将生成的 `infrastructure-components.yaml` 作为脚本参数传入。确认两个 Lease 都能续约、KubeKey 控制器只协调 `kubekey.kubesphere.io/source: capkk` 资源、project 能解析其 role，且现有 provider ID 和绑定保持稳定。恢复生产 dispatch 前，先在隔离主机上测试。
4. 回滚时，先冻结 dispatch，并等待活跃 attempt 完成或完成验证。回滚到上一个兼容的 manager 配置，并将 executor 镜像与 project PVC 作为一对一起恢复。如果旧版本无法读取当前数据或可能重放操作，请保持暂停并向前修复。整个回滚过程中都要保留 CRD、绑定、审计记录和 finalizer。
