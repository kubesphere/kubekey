# Kubernetes Cluster High Availability

This document describes the three control-plane high-availability implementations supported by KubeKey: **an external load balancer**, **kube-vip**, and **local HAProxy**.

All three provide a stable endpoint for kube-apiserver so that kubelets, kubectl, and other API clients can continue to reach the remaining control-plane nodes after one control-plane node fails. They provide high availability only for the **API Server endpoint**. The etcd cluster, business workloads, and external dependencies still require independent high-availability planning.

## High-Availability Topology

A production cluster should generally have:

- 3 control-plane nodes;
- 2 or more worker nodes;
- 3 etcd members. etcd may run on the control-plane nodes or on dedicated nodes.

Control-plane nodes run kube-apiserver, kube-controller-manager, and kube-scheduler. Multiple kube-apiserver instances run concurrently and share cluster state through etcd. The high-availability endpoint forwards requests to healthy kube-apiserver instances.

`kubernetes.control_plane_endpoint` is the stable API Server address written into the cluster configuration. Kubelets, kube-proxy, and nodes joining the cluster use this address to access the API Server. KubeKey also adds this address to the kube-apiserver certificate SAN, so you normally do not need to configure it again.

## Comparison

| Method | KubeKey configuration | Stable endpoint | Deployed by KubeKey | Typical use case |
|---|---|---|---|---|
| External load balancer | `type: local` with `local.address` set | External LB VIP or DNS name | No, KubeKey only configures node resolution | Existing HAProxy, Keepalived, F5, or cloud LB infrastructure |
| kube-vip | `type: kube-vip` | VIP managed by kube-vip | Yes, as a static Pod on control-plane nodes | Bare-metal environments with a Layer 2 network or BGP support |
| Local HAProxy | `type: haproxy` | `127.0.0.1`/`::1` on each worker node | Yes, as a static Pod on worker-only nodes | Worker nodes need stable API access without an externally exposed VIP |

> When `type` is `local` and `local.address` is empty, KubeKey does not deploy a high-availability endpoint. This usually corresponds to a single control plane or to node resolution maintained entirely by the user. Multiple control-plane nodes alone do not make the API endpoint highly available.

## Method 1: External Load Balancer

`type: local` means that the API Server endpoint is resolved locally or provided by a user-managed external load balancer. **Whether `local.address` is set determines whether this is true high availability or pseudo-high availability.**

### With `local.address`: External Load Balancer High Availability

Deploy a highly available load-balancer tier outside the Kubernetes cluster, such as HAProxy + Keepalived, F5, or a cloud load balancer. The load balancer exposes a stable VIP or DNS name and forwards TCP port 6443 traffic to all control-plane kube-apiserver instances.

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

In this configuration:

- `host` is the stable address written into kubeconfig and the kubeadm configuration;
- `local.address` is the actual IP address of the external load balancer. KubeKey maps `host` to this address in the local DNS files of cluster nodes;
- You must deploy and maintain the external load balancer and its VIP failover mechanism in advance. KubeKey does not install or configure them.

Request path:

```text
API client
  -> external LB VIP/DNS:6443
  -> a control-plane node that passes health checks
  -> local kube-apiserver:6443
```

When a control-plane node or its kube-apiserver fails, the external load balancer removes it through health checks and continues forwarding requests to the remaining control-plane nodes.

### Without `local.address`: Pseudo-High Availability

The default `local.address` is empty. In this case, KubeKey does not deploy a load balancer or configure a VIP for worker nodes. Instead, it uses the **first initialized control-plane node** as the fixed API Server endpoint for worker nodes.

KubeKey configures local resolution in two stages:

| Stage | First initialized control-plane node | Other control-plane nodes | Worker nodes |
|---|---|---|---|
| Before initialization and node join | `127.0.0.1`/`::1` | IP of the first initialized node | IP of the first initialized node |
| After initialization and node join | `127.0.0.1`/`::1` | Local `127.0.0.1`/`::1` | IP of the first initialized node |

Control-plane nodes use their local kube-apiserver during initialization so that kubeadm and kubectl operations can run before an external endpoint is ready. After other control-plane nodes join, their endpoint is also changed to the local loopback address. Worker nodes have no local HAProxy, so they always use `control_plane_endpoint.host` to reach the first initialized node.

Request paths after installation:

```text
kubectl / kubelet on a control-plane node
  -> 127.0.0.1:6443 or ::1:6443
  -> local kube-apiserver:6443

kubelet / kube-proxy on a worker node
  -> control_plane_endpoint.host in /etc/hosts
  -> IP of the first initialized control-plane node:6443
  -> kube-apiserver:6443 on that node
```

This deployment only guarantees that:

- Local components on each control-plane node access its local kube-apiserver through the loopback address;
- Worker nodes can access the API Server while the first initialized control-plane node is healthy.

It **does not provide high availability for the API Server endpoint**. If the first initialized control-plane node fails, worker kubelets and kube-proxies cannot access the API Server through this fixed address, even if the remaining control-plane nodes and an etcd majority are healthy. The endpoint must be changed to another available node or to an external load balancer. External kubectl clients must also ensure that DNS resolution for `host` points to an available endpoint. KubeKey only configures local resolution on cluster nodes; it does not manage external DNS.

> Therefore, a multi-control-plane topology does not imply a highly available API Server endpoint. For production environments, configure a real `local.address` or use kube-vip or local HAProxy as described below.

### Constraints

- When using an external load balancer, it must be able to reach port 6443 on every control-plane node.
- Configure health checks so that traffic is forwarded only to healthy kube-apiserver instances.
- If you use a DNS name, its resolution for external clients must point to the external load balancer rather than directly to a single control-plane node.
- `local.address` only configures resolution; it does not provide load balancing itself. The external load balancer and its VIP failover mechanism must be maintained by the user.
- Leaving `local.address` unset provides pseudo-high availability only. It is suitable for a single control plane or for environments that can accept the first initialized control-plane node as a single point of failure for the API endpoint.

## Method 2: kube-vip

### How It Works

kube-vip runs as a static Pod on every control-plane node and uses the host network to compete for the same VIP. Only the current leader holds the VIP and advertises it through ARP or BGP. If the leader fails, another control-plane node is elected and takes over the VIP.

KubeKey automatically selects the node interface whose network contains `kube_vip.address`, then generates `/etc/kubernetes/manifests/kube-vip.yaml` on every control-plane node.

Request path:

```text
API client -> kube-vip VIP:6443 -> current VIP owner -> local kube-apiserver:6443
```

Configuration example:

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

### ARP Mode

ARP mode is suitable for bare-metal environments within the same Layer 2 network:

- All control-plane nodes must communicate over Layer 2;
- The VIP must not be used by another device;
- The VIP must belong to an address range available to the control-plane nodes;
- kube-vip advertises VIP ownership through gratuitous ARP.

KubeKey inspects node interfaces and their CIDRs. Installation fails if no interface network contains the configured VIP.

### BGP Mode

BGP mode is suitable for networks with BGP peering support:

- The upstream network must allow BGP sessions between kube-vip and the control-plane nodes;
- ASNs, router IDs, and peer addresses must be planned carefully;
- The VIP is advertised through BGP routes instead of relying on Layer 2 ARP failover.

KubeKey provides a BGP template, but you must prepare the network-side BGP configuration and connectivity in advance.

### Constraints

- The VIP must be unique and reachable across all control-plane nodes.
- `host` should resolve to the VIP. After initialization, KubeKey maps it to `127.0.0.1`/`::1` on pure control-plane nodes, and keeps the VIP mapping on worker-only nodes and on control-plane nodes that also have the worker role. This lets kubelet, kube-proxy, and kubectl on those nodes fail over through the VIP when the local API server is unavailable.
- By default, kube-vip also manages VIPs for `LoadBalancer` Services. If the cluster uses a separate Service VIP manager such as MetalLB, set `kube_vip.env.svc_enable` to `"false"`.
- kube-vip provides high availability only for the API Server endpoint and does not replace an etcd quorum.

## Method 3: Local HAProxy

### How It Works

KubeKey deploys an HAProxy static Pod on **worker-only nodes**. HAProxy listens on the local loopback address `127.0.0.1` on each worker and also on `::1` when the node has IPv6 configured. Worker nodes resolve `control_plane_endpoint.host` to their local loopback address and use local HAProxy to reach the control plane.

Request path:

```text
Worker kubelet/kube-proxy
  -> 127.0.0.1:6443
  -> local HAProxy
  -> healthy kube-apiserver:6443
```

Configuration example:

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

The HAProxy configuration generated by KubeKey has the following behavior:

- It is deployed only on worker nodes that are not members of `kube_control_plane`;
- Control-plane nodes access their local kube-apiserver directly, without HAProxy;
- Backends are selected using `leastconn`;
- Backend health is checked through the kube-apiserver `/healthz` endpoint;
- The API Server endpoint on worker nodes resolves to the local loopback address.

### Constraints

- This method has no global VIP and is not a unified load-balancing entry point for clients outside the cluster.
- If kubectl or external systems need to access the API Server from outside worker nodes, use an external load balancer or kube-vip instead.
- The HAProxy configuration file is stored at `/etc/kubekey/haproxy/haproxy.cfg` on each worker node, and the static Pod manifest is stored at `/etc/kubernetes/manifests/haproxy.yaml`.
- In an IPv6-only environment, ensure that local name resolution and the HAProxy listening address use the same address family.

## Selection Guidelines

| Requirement | Recommended method |
|---|---|
| An external load-balancing platform already exists | External load balancer: `type: local` with `local.address` |
| Bare metal without an external LB, with control-plane nodes on the same Layer 2 network | kube-vip ARP |
| Bare metal with BGP support | kube-vip BGP |
| Only worker nodes need stable API access, with no external unified endpoint required | Local HAProxy |

## Post-Installation Verification

After installation, run the following checks from any worker node:

```shell
kubectl get nodes
kubectl get --raw='/healthz'
```

Check the control-plane endpoint:

```shell
curl -k https://api.kubekey.example.com:6443/healthz
```

Add method-specific checks:

| Method | Checks |
|---|---|
| External load balancer | The VIP/DNS points to the external LB; all control-plane nodes are backends; health checks pass |
| kube-vip | The kube-vip static Pod is healthy on every control-plane node; the VIP is reachable; `ip addr` or the routing table confirms VIP ownership |
| Local HAProxy | The haproxy static Pod is healthy on every worker-only node; local `127.0.0.1:6443/healthz` is reachable |

To verify failover, stop or isolate control-plane nodes one at a time and confirm that the API Server endpoint remains reachable after each switchover. Before testing, ensure that etcd still has a quorum.
