# Config File Reference

`config.yaml` is a `kind: Config` resource carrying cluster-level settings. Generate the baseline with `kk create config --with-kubernetes v1.37.0 -o config.yaml` and edit only what the user asked for.

Full documentation: [docs/en/reference/config.md](../../../docs/en/reference/config.md) (Chinese: [docs/zh/reference/config.md](../../../docs/zh/reference/config.md)). Per-version defaults: `builtin/core/defaults/config/v<major.minor>.yaml`.

## Basic Structure

```yaml
apiVersion: kubekey.kubesphere.io/v1
kind: Config
spec:
  zone: ""                    # "cn" prioritizes domestic download sources
  kubernetes:
    kube_version: v1.37.0
  cri:
    container_manager: containerd
  cni:
    type: calico
```

`apiVersion` is always `kubekey.kubesphere.io/v1`; `kind` is `Config`. Everything under `spec` is free-form YAML, so fields not present in the template are not supported — check the docs before adding one.

## Common Fields

### Main (`01-main.yaml`)

| Field | Meaning |
|-------|---------|
| `work_dir` | Root working directory (default `/root/kubekey`). |
| `tmp_dir` | Temporary directory (default `/tmp/kubekey`). |
| `zone` | `"cn"` selects domestic mirror sources. |
| `security_enhancement` | Enable hardened kernel params and `security.tls_cipher_suites`. |
| `security.tls_cipher_suites` | Comma-separated TLS cipher suites shared by kube-apiserver, controller-manager, scheduler, kubelet and etcd. |
| `audit` | Enable Kubernetes audit logging. |
| `delete.{cri,etcd,dns,image_registry,data}` | Cleanup switches when removing nodes. |
| `image_manifests` | Extra container images pushed to the private registry. |

### Kubernetes (`03-kubernetes.yaml`)

| Field | Meaning |
|-------|---------|
| `kubernetes.kube_version` | Target Kubernetes version; must be a supported minor (v1.23 … v1.37). |
| `kubernetes.control_plane_endpoint.type` | HA mode: `local`, `kube-vip`, `haproxy`. |
| `kubernetes.control_plane_endpoint.host` / `port` | Stable control-plane access address and port (default 6443). |
| `kubernetes.control_plane_endpoint.local.address` | Optional external LB address for `type: local`. |
| `kubernetes.control_plane_endpoint.kube_vip.address` / `mode` | VIP address and `ARP`/`BGP` for `type: kube-vip`. |
| `kubernetes.control_plane_endpoint.haproxy.health_port` | HAProxy health check port (default `8081`). |
| `kubernetes.custom_labels` | Labels applied to cluster nodes after init. |
| `kubernetes.kubelet.max_pods` | Maximum pods per node (default 110). |
| `kubernetes.kubelet.container_log_max_size` / `container_log_max_files` | Container log rotation size (default `5Mi`) and retained file count (default 3). |
| `kubernetes.kubelet.extra_args` | Extra kubelet CLI flags, rendered into `nodeRegistration.kubeletExtraArgs`; keys are flag names without the leading `--` (e.g. `housekeeping-interval: 10s`). Use only for flags with no `KubeletConfiguration` field. |
| `kubernetes.kubelet.extra_config` | Arbitrary `KubeletConfiguration` fields deep-merged into the generated kubelet config (defaults include `nodeStatusUpdateFrequency: 10s`, `podPidsLimit: 4096`, `kubeReserved`/`systemReserved` cpu 200m/memory 250Mi, `evictionHard`, `evictionSoft`, `evictionSoftGracePeriod`, `serializeImagePulls: false`, `maxParallelImagePulls: 5`). Fields already rendered from other items (`maxPods`, `containerLogMaxSize`, `containerLogMaxFiles`, `clusterDomain`) must not be repeated here. `maxParallelImagePulls` is dropped on Kubernetes < 1.27, and values > 1 require `serializeImagePulls: false`. |

HA notes: use a DNS name or VIP as `host`; at least 3 control-plane and 3 etcd nodes for HA. Details in `docs/en/installation/high-availability.md`.

### CNI (`04-cni.yaml`)

| Field | Meaning |
|-------|---------|
| `cni.type` | `calico`, `cilium`, `flannel`, `kubeovn`, `other`. |
| `cni.multi_cni` | `multus`, `spiderpool`, or `none`. |
| `cni.pod_cidr` | Pod CIDR; for dual-stack give two CIDRs, IPv4 first. |
| `cni.service_cidr` | Service CIDR; for dual-stack give two CIDRs, IPv4 first. |

Dual-stack: each of `cni.pod_cidr` and `cni.service_cidr` is either one CIDR or a comma-separated pair with IPv4 first then IPv6 (e.g. `10.233.64.0/18,fd00:10:233:64::/64`). The two fields may list different families, but same-family ranges must not overlap. Node addresses must match the families of `cni.pod_cidr`: a dual-stack cluster needs both `internal_ipv4` and `internal_ipv6` on every node, an IPv4-only cluster only `internal_ipv4`, an IPv6-only cluster only `internal_ipv6`. No node address may fall inside the pod or service CIDR. Pod/Service CIDRs cannot change after installation.

### CRI (`04-cri.yaml`)

| Field | Meaning |
|-------|---------|
| `cri.container_manager` | `containerd` (default) or `docker`. |

### etcd (`04-etcd.yaml`)

| Field | Meaning |
|-------|---------|
| `etcd.deployment_type` | `external` (default: etcd deployed standalone on the `etcd` group) or `internal` (etcd as static pods managed by kubeadm). |
| `etcd.port` / `peer_port` | Client and peer ports; defaults `2379` / `2380`. |
| `etcd.backup.*` | Backup directory, retention count, script name and systemd `on_calendar` schedule. |

With `external`, the `etcd` inventory group must list the etcd nodes (typically the control-plane nodes).

### DNS (`05-dns.yaml`)

| Field | Meaning |
|-------|---------|
| `dns.nodelocaldns.enabled` | Enable NodeLocalDNS (default `true`; disabled for pure IPv6). |
| `dns.coredns.*` | CoreDNS image tag and related settings. |

### Storage Class (`05-storage_class.yaml`)

| Field | Meaning |
|-------|---------|
| `storage_class.local.enabled` / `default` | Local storage class switch and default flag. |
| `storage_class.nfs.enabled` | NFS storage class. |

### Image Registry (`02-image_registry.yaml`)

| Field | Meaning |
|-------|---------|
| `image_registry.type` | `harbor`, `docker-registry`, or `""` (use an existing registry, no installation). |
| `image_registry.auth.registry` | Registry address as `host[:port]/project`. |
| `image_registry.auth.plain_http` | Use HTTP instead of HTTPS. |
| `image_registry.auth.username` / `password` | Registry login credentials. |
| `image_registry.ha_vip` | Virtual IP when running a multi-node HA registry. |

When `type` is set, the `image_registry` inventory group names the registry nodes. Harbor's `secretkey` must be a 16-byte UTF-8 string. With Harbor, `http_port` / `https_port` derive from the port in `auth.registry` and `plain_http`.

### Certificates (`02-certs.yaml`)

| Field | Meaning |
|-------|---------|
| `certs.<ca>.date` | Certificate validity duration (default `87600h`). |
| `certs.<ca>.gen_cert_policy` | Regeneration policy (`IfNotPresent`). |

`<ca>` is one of `ca`, `kubernetes_ca`, `front_proxy_ca`, `etcd`, `image_registry`.

## Validation Checklist

1. `apiVersion: kubekey.kubesphere.io/v1`, `kind: Config`.
2. `kubernetes.kube_version` is one of v1.23 … v1.37 and has a matching template file.
3. Inventory groups referenced by enabled features exist (`etcd` when `deployment_type: external`, `image_registry` when a registry is installed, `nfs` when used).
4. Node addresses match the address families of `cni.pod_cidr`, none of them falls inside `cni.pod_cidr` or `cni.service_cidr`, and the two CIDRs do not overlap within the same family.
5. `image_registry.auth.registry` is `host[:port]/project` and its port matches `plain_http` derivation.
6. All fields exist in the per-version template or `docs/en/reference/config.md`.

See also: [inventory.md](inventory.md) for node and group definitions.
