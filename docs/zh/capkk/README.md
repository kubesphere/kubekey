# Cluster API Provider KubeKey（CAPKK）

CAPKK 在一组可通过 SSH 访问的 Linux 主机清单上创建 Kubernetes 集群。Cluster API（CAPI）负责 Cluster 与 Machine 的生命周期；Kubeadm Control Plane（KCP）与 Kubeadm Bootstrap Provider（CABPK）负责生成控制平面和工作节点的引导配置。CAPKK 负责认领主机、下发引导数据、管理已声明的集群组件，并校验主机清理结果。

## Provider 部署

[CAPKK Helm chart](../../../config/capkk/chart/) 会以独立的 ServiceAccount 同时安装 `capkk-controller-manager` 和 `kk-controller-manager`。同样的两个管理器也包含在由 [CAPKK Kustomization](../../../config/capkk/kustomization.yaml) 构建的 `clusterctl` 发布产物中。每个管理集群只能选择一种安装方式。参见[安装 Provider](cluster-templates.md#安装-provider)。

请使用启用了 source 过滤的同一发布版本的控制器镜像。CAPKK 会为其创建的 Inventory 与 Playbook 资源添加 `kubekey.kubesphere.io/source: capkk` 注解。CAPKK 发布版中的 KubeKey 控制器只 watch/reconcile 带该 source 注解的资源，不会处理属于其他驱动的对象。共享的 Inventory 与 Playbook CRD schema 与上游 KubeKey 保持一致。CAPKK 将自身元数据与主机绑定信息存储在 `infrastructure.cluster.x-k8s.io/*` 注解中。

两个管理器都会从 `capkk-config` 读取运行时路径，并可从 `capkk-defaults` 读取版本默认值。参见[配置运行时路径与版本默认值](operations-and-recovery.md#配置运行时路径与版本默认值)。

## 兼容性

下表中的 Kubernetes 范围是上游 CAPI 的兼容性上限。实际使用时，请以所选 CAPKK 发布版本经过验证的矩阵为准，确认精确的 Kubernetes 补丁版本、运行时、组件版本、Linux 发行版和架构。

| CAPKK 系列 | CAPI contract | 管理集群 Kubernetes | 工作负载集群 Kubernetes |
| --- | --- | --- | --- |
| 3.0 与 4.0 | 历史 `v1beta1` | 对于 CAPI 1.9.2：v1.28–v1.32 | 对于 CAPI 1.9.2：v1.26–v1.32 |
| 4.1 | `v1beta2` 发布系列 | 对于 CAPI 1.15.x 候选：v1.34–v1.37 | 对于 CAPI 1.15.x 候选：v1.32–v1.37 |

上游范围来源：[CAPI 1.9 version matrix](https://release-1-9.cluster-api.sigs.k8s.io/reference/versions) 与 [CAPI version matrix](https://cluster-api.sigs.k8s.io/reference/versions)。

当前源码树在两个 Go module 中均固定为 Go 1.26.0 和 `sigs.k8s.io/cluster-api v1.9.2`。请使用与你的 CAPI 发布版本匹配的上游 `clusterctl` 二进制。使用本工作区的 Kubernetes 库构建 v1.9.2 CLI 会在上游 topology 与 conversion 包中失败。4.1 元数据条目是 v1beta2 迁移的发布目标。在发布 4.1 之前，需要在两个 module 中验证 CAPI 1.15.x 依赖组合，并核验 CRD contract label、served versions、双向 conversion，以及控制器构建 tag `clusterapi` 与 `builtin`。需要同时验证 `clusterctl`、CAPI core、CABPK 和 KCP。示例清单使用 v1beta1 API 对象，要求所选 provider 集合继续提供这些版本。

容器构建目标为 `linux/amd64` 和 `linux/arm64`。请确认管理集群与工作负载集群所涉及的每种架构都有对应的镜像和制品覆盖。Kubernetes v1.23.15 仅作为遗留迁移输入处理。

## 离线安装

镜像化固定版本的 manager 与 executor 镜像（包括每种架构对应的镜像）。提前准备 CAPI、CABPK、KCP、cert-manager 以及工作负载集群所需制品。主机离线包必须覆盖所选 Kubernetes 二进制、运行时、OS 软件包、CNI 二进制、组件 chart 与镜像，以及 kubeadm 使用的精确镜像引用。下发前请校验 checksum，并确认管理集群和工作负载集群都能访问镜像仓库。

在 CAPKK 管理器上设置 `CAPKK_VOLUME_BINARY` 为 executor 所在命名空间中可用的 PVC 名称。executor 会将其挂载到 `/capkk/kubekey/`。将节点模板配置为使用本地离线包（`capkk_offline: true`），并通过 `capkk_offline_images` 补充自定义 kubeadm 镜像引用。组件 chart 依赖需要单独准备，并在禁用外部出网的情况下完成一次完整安装验证。参见[离线安装制品](../installation/offline.md)。

## 文档

- [集群模板与升级](cluster-templates.md)
- [凭据与安全](credentials-and-security.md)
- [运维、恢复与管理集群迁移](operations-and-recovery.md)
