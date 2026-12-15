# Kubernetes 集群高可用

本文介绍 KubeKey 支持的三类控制平面高可用实现方式：**外部负载均衡**、**kube-vip** 和 **本地 HAProxy**。

三者的共同目标是为 kube-apiserver 提供稳定入口，使单个控制平面节点故障后，kubelet、kubectl 和其他 API 客户端仍能访问其余控制平面节点。它们只解决 **API Server 入口的高可用**；etcd 集群、业务工作负载和外部依赖仍需独立规划高可用。

## 高可用拓扑基础

生产环境建议至少部署：

- 3 个控制平面节点；
- 2 个或更多工作节点；
- 3 个 etcd 成员。etcd 可以与控制平面节点同机部署，也可以使用独立节点。

控制平面节点运行 kube-apiserver、kube-controller-manager 和 kube-scheduler。多个 kube-apiserver 实例同时工作，并通过 etcd 共享集群状态。高可用入口负责将请求转发到健康的 kube-apiserver 实例。

`kubernetes.control_plane_endpoint` 是 kubeadm 写入集群配置的稳定 API Server 地址。kubelet、kube-proxy 和加入集群的节点都使用该地址访问 API Server。KubeKey 会将该地址加入 kube-apiserver 证书的 SAN，因此通常无需再手工重复配置。

## 方式对比

| 方式 | KubeKey 配置 | 稳定入口 | KubeKey 是否部署入口组件 | 适用场景 |
|---|---|---|---|---|
| 外部负载均衡 | `type: local`，并设置 `local.address` | 外部 LB 的 VIP 或 DNS 名称 | 否，仅配置节点解析 | 已有 HAProxy、Keepalived、F5、云 LB 等基础设施 |
| kube-vip | `type: kube-vip` | kube-vip 管理的 VIP | 是，在控制平面节点部署静态 Pod | 裸机环境、二层网络或已具备 BGP 条件 |
| 本地 HAProxy | `type: haproxy` | 各工作节点上的 `127.0.0.1`/`::1` | 是，在纯工作节点部署静态 Pod | 工作节点需要访问 API Server，但不需要对外提供统一 VIP 的环境 |

> `type: local` 且 `local.address` 为空时，KubeKey 不会部署高可用入口，通常对应单控制平面或由用户自行维护节点解析的场景。此时不能仅凭多个控制平面节点认为 API 入口已经高可用。

## 方式一：外部负载均衡

`type: local` 表示 API Server 入口由节点本地解析或用户提供的外部负载均衡承担。**是否配置 `local.address` 决定了它是真正的高可用，还是伪高可用。**

### 配置 `local.address`：外部负载均衡高可用

在 Kubernetes 集群之外部署一组高可用负载均衡器，例如 HAProxy + Keepalived、F5 或云负载均衡。负载均衡器提供一个稳定 VIP 或 DNS 名称，并将 TCP 6443 请求转发到所有控制平面节点的 kube-apiserver。

```yaml
apiVersion: kubekey.kubesphere.io/v1
kind: Config
spec:
  kubernetes:
    control_plane_endpoint:
      host: api.kubekey.example.com
      port: "6443"
      type: local
      local:
        address: 192.0.2.100
```

其中：

- `host` 是写入 kubeconfig 和 kubeadm 配置的稳定访问地址；
- `local.address` 是外部负载均衡器的实际 IP。KubeKey 会在集群节点的本地 DNS 文件中将 `host` 解析到该地址；
- 外部负载均衡器及其 VIP 漂移机制需要用户提前部署并维护，KubeKey 不会安装或配置它们。

请求路径：

```text
API 客户端
  -> 外部 LB VIP/DNS:6443
  -> 健康检查通过的某个控制平面节点
  -> 本机 kube-apiserver:6443
```

当某个控制平面节点或其 kube-apiserver 故障时，外部负载均衡器通过健康检查将其摘除，请求继续转发到其他控制平面节点。

### 不配置 `local.address`：伪高可用

默认的 `local.address` 为空。此时 KubeKey 不会部署负载均衡器，也不会为工作节点配置 VIP，而是使用**首个初始化控制平面节点**作为工作节点的固定 API Server 入口。

KubeKey 的本地解析过程分为两个阶段：

| 阶段 | 首个初始化控制平面节点 | 其他控制平面节点 | 工作节点 |
|---|---|---|---|
| 初始化及节点加入前 | `127.0.0.1`/`::1` | 首个初始化节点的 IP | 首个初始化节点的 IP |
| 初始化及节点加入完成后 | `127.0.0.1`/`::1` | 本机 `127.0.0.1`/`::1` | 首个初始化节点的 IP |

控制平面节点先通过本机 kube-apiserver 完成初始化，以便在外部入口尚未就绪时执行 kubeadm 和 kubectl 操作；其他控制平面节点加入后也将入口改回本机回环地址。工作节点没有本地 HAProxy，因此始终通过 `control_plane_endpoint.host` 访问首个初始化节点。

安装完成后的请求路径：

```text
控制平面节点上的 kubectl / kubelet
  -> 127.0.0.1:6443 或 ::1:6443
  -> 本机 kube-apiserver:6443

工作节点 kubelet / kube-proxy
  -> /etc/hosts 中的 control_plane_endpoint.host
  -> 首个初始化控制平面节点 IP:6443
  -> 该节点的 kube-apiserver:6443
```

这种部署方式只能保证：

- 每个控制平面节点上的本地组件通过回环地址访问本机 kube-apiserver；
- 首个初始化控制平面节点正常时，工作节点可以访问 API Server。

它**不能保证 API 入口高可用**。首个初始化控制平面节点故障后，即使其余控制平面节点和 etcd 多数派仍然健康，工作节点的 kubelet 和 kube-proxy 也无法通过该固定地址访问 API Server，直到入口地址被修改为其他可用节点或外部负载均衡。外部 kubectl 客户端同样需要自行确保 `host` 的 DNS 解析指向可用入口；KubeKey 只配置集群节点的本地解析，不负责外部 DNS。

> 因此，多控制平面拓扑并不等于 API Server 入口高可用。生产环境应配置真实的 `local.address`，或选择下文介绍的 kube-vip、本地 HAProxy 方式。

### 约束

- 使用外部负载均衡时，负载均衡器必须能够访问所有控制平面节点的 6443 端口。
- 应配置健康检查，只将请求转发到健康的 kube-apiserver。
- 如果使用 DNS 名称，外部客户端的 DNS 解析结果必须指向外部负载均衡器，而不是直接指向单个控制平面节点。
- `local.address` 仅配置解析，不构成负载均衡本身；外部负载均衡器及其 VIP 漂移机制必须由用户维护。
- 不配置 `local.address` 属于伪高可用，仅适用于单控制平面或能够接受首个初始化控制平面节点成为 API 入口单点的场景。

## 方式二：kube-vip

### 原理

kube-vip 在每个控制平面节点上以静态 Pod 运行，使用主机网络竞争同一个 VIP。只有获得 leader 的节点在当前时刻持有 VIP，并通过 ARP 或 BGP 宣告该地址。当 leader 所在节点故障时，其余控制平面节点重新选举并接管 VIP。

KubeKey 根据 `kube_vip.address` 自动选择包含该地址的节点网卡，然后在每个控制平面节点上生成 `/etc/kubernetes/manifests/kube-vip.yaml`。

请求路径：

```text
API 客户端 -> kube-vip VIP:6443 -> 当前持有 VIP 的节点 -> 本地 kube-apiserver:6443
```

配置示例：

```yaml
apiVersion: kubekey.kubesphere.io/v1
kind: Config
spec:
  kubernetes:
    control_plane_endpoint:
      host: api.kubekey.example.com
      port: "6443"
      type: kube-vip
      kube_vip:
        address: 192.0.2.100
        mode: ARP
```

### ARP 模式

ARP 模式适合同一二层网络内的裸机环境：

- 所有控制平面节点必须能够通过二层网络通信；
- VIP 必须未被其他设备占用；
- VIP 应位于控制平面节点可使用的地址段内；
- kube-vip 通过免费 ARP 宣告 VIP 归属。

KubeKey 会探测节点网卡及 CIDR；如果没有网卡地址段包含配置的 VIP，安装将失败。

### BGP 模式

BGP 模式适合具备 BGP 对等关系的网络环境：

- 上游网络需要允许 kube-vip 与控制平面节点建立 BGP 会话；
- 需要合理规划 ASN、router ID 和对等地址；
- VIP 通过 BGP 路由宣告，不依赖二层 ARP 漂移。

KubeKey 提供了 BGP 模板，但网络侧 BGP 配置和连通性需要用户预先准备。

### 约束

- VIP 必须在所有控制平面节点之间唯一且可达。
- `host` 应解析到 VIP。安装完成后，KubeKey 会在纯控制平面节点上将其映射到 `127.0.0.1`/`::1`，而在纯工作节点以及兼任 Worker 角色的控制平面节点上保留 VIP 映射，使这些节点上的 kubelet、kube-proxy 和 kubectl 在本机 API Server 异常时仍可通过 VIP 访问其他健康的控制平面。
- 默认情况下 kube-vip 还会管理 `LoadBalancer` 类型 Service 的 VIP。如果集群同时使用 MetalLB 等独立的 Service VIP 管理组件，应将 `kube_vip.env.svc_enable` 设置为 `"false"`。
- kube-vip 只提供 API Server 入口高可用，不会替代 etcd 高可用。

## 方式三：本地 HAProxy

### 原理

KubeKey 在**纯工作节点**上部署 HAProxy 静态 Pod。每个工作节点上的 HAProxy 监听本机回环地址 `127.0.0.1`，如果节点配置了 IPv6，则同时监听 `::1`。工作节点将 `control_plane_endpoint.host` 解析到本机回环地址，再通过本地 HAProxy 访问控制平面。

请求路径：

```text
工作节点 kubelet/kube-proxy
  -> 127.0.0.1:6443
  -> 本机 HAProxy
  -> 健康检查通过的 kube-apiserver:6443
```

配置示例：

```yaml
apiVersion: kubekey.kubesphere.io/v1
kind: Config
spec:
  kubernetes:
    control_plane_endpoint:
      host: api.kubekey.example.com
      port: "6443"
      type: haproxy
      haproxy:
        health_port: 8081
```

KubeKey 生成的 HAProxy 配置具有以下行为：

- 仅在不属于 `kube_control_plane` 组的工作节点上部署；
- 控制平面节点直接使用本机 kube-apiserver，不经过 HAProxy；
- 使用 `leastconn` 选择后端；
- 通过 kube-apiserver 的 `/healthz` 检查后端健康状态；
- 将工作节点的 API Server 入口固定到本机回环地址。

### 约束

- 该方式没有全局 VIP，也不是面向集群外客户端的统一负载均衡入口。
- 如果 kubectl 或外部系统需要从工作节点之外访问 API Server，应选择外部负载均衡或 kube-vip。
- HAProxy 的配置文件位于工作节点 `/etc/kubekey/haproxy/haproxy.cfg`，静态 Pod 清单位于 `/etc/kubernetes/manifests/haproxy.yaml`。
- 如果使用纯 IPv6 环境，需要同时确认节点本地解析和 HAProxy 监听地址族一致。

## 选择建议

| 需求 | 推荐方式 |
|---|---|
| 已有外部负载均衡平台 | 外部负载均衡，`type: local` + `local.address` |
| 裸机、无外部 LB，控制平面节点位于同一二层网络 | kube-vip ARP |
| 裸机、网络支持 BGP | kube-vip BGP |
| 只需要工作节点稳定访问 API Server，不需要对外统一入口 | 本地 HAProxy |

## 安装后的验证

安装完成后，可从任意工作节点执行以下检查：

```shell
kubectl get nodes
kubectl get --raw='/healthz'
```

还可以检查控制平面入口：

```shell
curl -k https://api.kubekey.example.com:6443/healthz
```

根据所用方式补充检查：

| 方式 | 检查项 |
|---|---|
| 外部负载均衡 | VIP/DNS 指向外部 LB；LB 后端包含所有控制平面节点；健康检查通过 |
| kube-vip | 每个控制平面节点上 kube-vip 静态 Pod 正常；VIP 可访问；`ip addr` 或路由表可确认 VIP 归属 |
| 本地 HAProxy | 每个纯工作节点上 haproxy 静态 Pod 正常；本机 `127.0.0.1:6443/healthz` 可访问 |

如需验证故障切换，应逐个停止或隔离控制平面节点，并确认 API Server 入口在切换后仍可访问。测试前应确保 etcd 仍有多数派成员可用。
