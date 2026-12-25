# 集群模板与升级

## 安装 Provider

建议先在隔离的管理集群中进行验证。请选择版本匹配的 `clusterctl`、CAPI core、Kubeadm Bootstrap Provider 和 Kubeadm Control Plane。两种安装方式都会在同一次 provider 安装中部署 `capkk-controller-manager` 和 `kk-controller-manager`。

### 使用 clusterctl 安装

根据你的环境设置发布版本和管理集群 kubeconfig。配置 `clusterctl` 使用 CAPKK 发布仓库或你的镜像源。

```sh
cat > clusterctl-capkk.yaml <<EOF_CONFIG
providers:
  - name: kk
    type: InfrastructureProvider
    url: https://github.com/kubesphere/kubekey/releases/${CAPKK_VERSION}/infrastructure-components.yaml
EOF_CONFIG

clusterctl init --kubeconfig "$MGMT_KUBECONFIG" --config clusterctl-capkk.yaml \
  --core "cluster-api:${CAPI_VERSION}" \
  --bootstrap "kubeadm:${CAPI_VERSION}" \
  --control-plane "kubeadm:${CAPI_VERSION}" \
  --infrastructure "kk:${CAPKK_VERSION}"
```

### 使用 Helm 安装

安装 [CAPKK chart](../../../config/capkk/chart/) 前，请先安装 CAPI core、CABPK、KCP 和 cert-manager。将 `CAPKK_IMAGE_TAG` 设置为该发布版本对应的镜像 tag。如果使用镜像仓库，请在 chart values 中修改三个镜像仓库地址。

```sh
helm upgrade --install capkk config/capkk/chart --kubeconfig "$MGMT_KUBECONFIG" \
  --namespace capkk-system --create-namespace \
  --set-string capkkControllerManager.image.tag="$CAPKK_IMAGE_TAG" \
  --set-string kkControllerManager.image.tag="$CAPKK_IMAGE_TAG" \
  --set-string executor.image.tag="$CAPKK_IMAGE_TAG"
```

如果使用外部签发器，请设置 `webhook.certManager.enabled=false`，提供 `webhook.secretName` 指定的 Secret（包含 `tls.crt` 和 `tls.key`），并将 `webhook.caBundle` 设置为该 CA 的 base64 编码 PEM。证书必须同时覆盖 `capkk-webhook-service.<namespace>.svc` 和 `kk-webhook-service.<namespace>.svc`。

Helm 安装完成后，可使用 `clusterctl generate cluster --from` 配合发布版中的集群模板生成清单。下面的模板参数对两种安装方式都适用。

## 生成单控制平面集群

默认示例会创建 1 个控制平面机器和 `md-0` 中的 1 个 worker。将 `CONTROL_PLANE_ENDPOINT_HOST` 设置为未占用且可达的虚拟 IP；如果端口不是 6443，请设置 `CONTROL_PLANE_ENDPOINT_PORT`。示例默认使用 `CONTROL_PLANE_ENDPOINT_TYPE=kube-vip`。对于由现有 v1beta1 控制器构建的 provider，在渲染任一模板前请导出 `CONTROL_PLANE_ENDPOINT_TYPE=kube_vip`。如果你通过单独管理的 DNS 名称和负载均衡器暴露端点，请将其设置为 `dns`。`Cluster.spec.controlPlaneEndpoint` 与 `KKCluster.spec.controlPlaneEndpoint` 中的 host 和 port 必须保持一致。

示例中的 `INVENTORY_HOSTS` 值仅为文档占位地址。请在 JSON 数组中提供真实的主机、SSH 用户、端口、Secret 名称以及 `vars.internal_ipv4`（或 `internal_ipv6`）。JSON 可被 YAML 模板处理器接受。`vars` 必须保持为对象；省略或为 `null` 的 `vars` 值会导致 KKCluster 校验失败。

```sh
export CONTROL_PLANE_ENDPOINT_HOST=192.0.2.100
export INVENTORY_HOSTS='[
  {"name":"cp-0","connector":{"type":"ssh","host":"192.0.2.11","port":22,"user":"ubuntu","secretRef":{"name":"cp-0-ssh","privateKeyKey":"ssh-privatekey"}},"vars":{"internal_ipv4":"192.0.2.11"}},
  {"name":"worker-0","connector":{"type":"ssh","host":"192.0.2.21","port":22,"user":"ubuntu","secretRef":{"name":"worker-0-ssh","privateKeyKey":"ssh-privatekey"}},"vars":{"internal_ipv4":"192.0.2.21"}}
]'

clusterctl generate cluster example --kubeconfig "$MGMT_KUBECONFIG" --config clusterctl-capkk.yaml \
  --infrastructure "kk:${CAPKK_VERSION}" --target-namespace "$WORKLOAD_NAMESPACE" \
  --kubernetes-version "$KUBERNETES_VERSION" --control-plane-machine-count 1 --worker-machine-count 1 \
  > example.yaml
```

请在**管理集群**上、工作负载对象所在的同一命名空间中预先创建所引用的 Secret。如果要更改运行时，请同时更新 `CRI_CONTAINER_MANAGER` 和 `CRI_SOCKET`。示例中 KCP init、控制平面 join 和 worker join 均使用 containerd。在 `KKCluster.spec.components` 上设置 CNI、StorageClass 以及节点 label 策略。参见 [SSH 凭据设置](credentials-and-security.md)。

## 生成三控制平面 + 两个 worker deployment 的集群

`ha` 模板使用 3 个控制平面机器共享同一个 kube-vip 端点。它会在 `md-0` 中创建通用 worker，在 `md-1` 中创建带有 `dedicated=workloads:NoSchedule` 污点的 worker。需要调度到专用 worker 的工作负载必须添加匹配的 toleration。两个 MachineDeployment 的 selector 会隔离各自的 Machine。两个 deployment 都从同一个 CAPKK Inventory 中选取可用主机。

将 `INVENTORY_HOSTS` 设置为替换数组，默认副本数下至少需要 5 台可用主机。请为扩容或补救预留额外容量。确保预留 VIP 可从所有主机路由到达，并且位于控制平面节点可宣告该地址的网络中。由于 `clusterctl` 会提供自己的副本变量，请显式使用 `--control-plane-machine-count 3`。

```sh
export DEDICATED_WORKER_MACHINE_COUNT=1
clusterctl generate cluster example-ha --kubeconfig "$MGMT_KUBECONFIG" --config clusterctl-capkk.yaml \
  --infrastructure "kk:${CAPKK_VERSION}" --flavor ha --target-namespace "$WORKLOAD_NAMESPACE" \
  --kubernetes-version "$KUBERNETES_VERSION" --control-plane-machine-count 3 --worker-machine-count 1 \
  > example-ha.yaml
```

示例中的 MachineHealthCheck 作用于 `md-0`。请根据你的环境检查启动超时、Ready 条件阈值以及不健康机器上限。CAPKK 需要可用的空闲主机容量，才能在前一个主机仍处于隔离状态时替换故障 Machine。

对于源码检出场景，可将 `--infrastructure ...` 和 `--flavor ha` 替换为 `--from config/capkk/release/cluster-template-ha.yaml`。单控制平面示例使用 `cluster-template.yaml`。参见 [clusterctl template generation](https://cluster-api.sigs.k8s.io/reference/clusterctl/commands/generate-cluster.html)。

## 应用前校验

1. 确认两个 provider Deployment 均可用，且两个 admission 配置都信任其服务证书。检查 `capkk-webhook-service` 和 `kk-webhook-service` 的 endpoints。
2. 检查引用是否都能在目标命名空间内解析、控制平面端点是否一致、每个 deployment selector 是否只匹配自己的 Machine label。确认清单所使用的 CAPI、KCP、CABPK、CAPKK 版本已被 provider 集合提供（served）。
3. 确认引用的 Secret 名称和 key 存在、SSH 端口可达、主机数量与网络规划满足容量要求。检查所选运行时以及 init/join 两侧的 CABPK socket。
4. 使用管理集群 API 校验渲染后的清单。应用 HA 清单前也应重复该步骤。

   ```sh
   kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$WORKLOAD_NAMESPACE" \
     apply --dry-run=server --validate=strict -f example.yaml
   ```

5. 在隔离环境中应用清单，并确认主机检查、KCP 初始化、组件就绪以及 worker 以稳定 provider ID 完成注册。正式发布前，使用空闲主机演练扩缩容与补救流程。

## 升级前迁移遗留配置

导出当前生效对象，并记录实际使用的版本、运行时 socket、镜像引用、存储路径和 provider ID。对于曾使用已移除的 v1.23.15 默认值的集群，请核对旧的 Docker 实际版本；如果当时使用的是该版本，需要在 `KKMachineTemplate.spec.template.spec.config` 下固定 `cri.docker_version: "24.0.6"`。保留匹配的 Docker 运行时和遗留 dockershim socket。核心默认值与 KubeKey CLI 共享，可能与旧 CAPKK 默认值不同。

将 `containerd_version`、`runc_version`、`cridockerd_version` 等扁平运行时字段迁移到 `cri` 下。将集群级 CNI 和存储覆盖项迁移到 `KKCluster.spec.components.cni` 和 `storageClass`。解决冲突的 `flannel_version` 与历史拼写 `fannel_version`。根据所选 registry 检查 `dockercompose_version`，并显式处理不受支持的 `ciliumcli_version`。对于 local storage，在采用更新后的配置前，请比较渲染出的 provisioner/helper 镜像引用、数据路径、默认 StorageClass 和所有权。

迁移期间保持现有 template 引用和 provider ID 不变。更换 MachineTemplate 引用可能触发滚动更新。如果无法恢复某个实际生效的遗留值，请在明确固定该值之前暂停受影响的新安装。请遵循[协调升级与回滚流程](operations-and-recovery.md#升级或回滚-executor-与-project)。
