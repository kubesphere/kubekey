---
name: kubekey
description: |
  Generate KubeKey (kk) v4 configuration files from a user's natural-language description of a Kubernetes cluster.
  Use this skill whenever the user asks to generate, write, edit, or validate a kubekey config.yaml or inventory.yaml:
  describing cluster nodes, SSH access, control-plane/worker/etcd roles, high availability, Kubernetes version,
  CNI (calico/cilium/flannel/kubeovn), container runtime (containerd/docker), image registry, storage class,
  dual-stack networking, or asking "帮我生成 kk 配置 / 根据节点信息写 inventory 和 config".
  This skill only covers config.yaml and inventory.yaml creation; for other kk commands or troubleshooting point to docs/.
---

# KubeKey Configuration Generation

Generate two KubeKey v4 resources from the user's description:

- `inventory.yaml` — `kind: Inventory`: nodes, SSH/local connectors, host variables, group membership.
- `config.yaml` — `kind: Config`: cluster-level software and settings (Kubernetes version, CNI, CRI, registry, storage, DNS…).

Scope boundary: this skill covers **generating and validating `config.yaml` / `inventory.yaml`**. For installation steps, `kk` command reference, upgrading, troubleshooting etc., refer the user to `docs/en/installation/` and `docs/en/reference/config.md` (the docs are the user manual).

## 1. Collect requirements

Ask only for what the user did not provide; everything else stays at the default of the chosen Kubernetes version.

| Item | Needed |
|------|--------|
| Nodes | host names, IPs, roles (control-plane / worker / etcd / image registry / nfs) |
| Connection | SSH user, port, password or private key path; or `localhost` local connector |
| Kubernetes version | default is the repo default (`v1.37.0`); must be a supported minor with a defaults file |
| CNI | default `calico`; optional `cilium`, `flannel`, `kubeovn`, `other` |
| Container runtime | default `containerd`; optional `docker` |
| HA | `control_plane_endpoint.type`: `local`, `kube-vip`, `haproxy` |
| Optional | `zone: cn`, private registry (harbor / docker-registry), storage class (local / nfs), dual-stack, NodeLocalDNS, CoreDNS settings |

Never invent IP addresses, hostnames, or credentials. If the user gave no node information, produce the default template using `localhost` or leave commented placeholders and say prominently which fields the user must fill.

## 2. Generate the baseline templates

Start from the repo templates rather than writing YAML from memory:

```bash
kk create inventory -o inventory.yaml
kk create config --with-kubernetes v1.37.0 -o config.yaml
```

The commands render the embedded defaults:

- `builtin/core/defaults/inventory/localhost.yaml` → `inventory.yaml`
- `builtin/core/defaults/config/v<major.minor>.yaml` → `config.yaml` (one file per supported minor, v1.23 … v1.37)

If the `kk` binary is unavailable (e.g. working inside the repository), copy the template from those paths and replace the `{{ .kubernetes.kube_version }}` placeholder with the requested version. Supported versions are `v1.23.x` … `v1.37.x`.

Then edit only the fields the user asked for; keep everything else at template defaults so the file stays upgrade-friendly.

## 3. Fill in the fields

### inventory.yaml

- `apiVersion: kubekey.kubesphere.io/v1`, `kind: Inventory`.
- `spec.hosts` is a **map** keyed by host name (not a list). Each host has a `connector`:
  - SSH: `type: ssh`, `host`, `port` (default 22), `user`, and `password` or `private_key` / `private_key_content`.
  - Local: `type: local` (for `localhost`).
- Each host has `internal_ipv4` (and `internal_ipv6` for dual-stack) — used for name resolution and node addresses.
- Optional host fields: `external_ipv4`, `labels`, `taints`, `storage` (disks/LVM/mounts), `kubernetes.multipath` / `storage_disks`. See `references/inventory.md` and `docs/en/reference/storage.md`.
- `spec.groups` is a map. `k8s_cluster` is a **groups** entry pointing to `kube_control_plane` and `kube_worker`:

```yaml
  groups:
    k8s_cluster:
      groups:
        - kube_control_plane
        - kube_worker
    kube_control_plane:
      hosts: [cp1, cp2, cp3]
    kube_worker:
      hosts: [worker1]
    etcd:
      hosts: [cp1, cp2, cp3]   # required only when etcd.deployment_type is external
```

- `etcd` group is only needed when external etcd is configured (`etcd.deployment_type: external`, pre-existing etcd); internal etcd is deployed as static pods on kube_control_plane.
- HA: at least 3 control-plane nodes and 3 etcd members (or external etcd). Put `image_registry` / `nfs` groups only when the corresponding feature is configured.

### config.yaml

- `apiVersion: kubekey.kubesphere.io/v1`, `kind: Config`.
- Change only what the user needs; for all fields see `docs/en/reference/config.md` and the per-minor default file.

Common edits:

| Requirement | Fields |
|-------------|--------|
| Kubernetes version | `kubernetes.kube_version` |
| Region / faster downloads in China | `zone: cn` |
| CNI | `cni.type` (`calico`, `cilium`, `flannel`, `kubeovn`, `other`) |
| Runtime | `cri.container_manager` (`containerd` / `docker`) |
| Control plane endpoint | `kubernetes.control_plane_endpoint.host` / `port` / `type` (`local` / `kube-vip` / `haproxy`) and the matching `local` / `kube_vip` / `haproxy` block |
| Private registry | `image_registry.type: harbor` or `docker-registry`, `image_registry.auth.registry` (`host[:port]/project`), `username`, `password`, `plain_http` |
| Storage class | `storage_class.local.enabled/default`, `storage_class.nfs.enabled` |
| Dual-stack | `cni.pod_cidr` and `cni.service_cidr` list one CIDR or a comma-separated IPv4,IPv6 pair (IPv4 first); `ipv4_mask_size` / `ipv6_mask_size`; every node has `internal_ipv4` + `internal_ipv6` in inventory |
| DNS | `dns.coredns.*`, `dns.nodelocaldns.enabled` / `ip` / image |
| Kubelet | `kubernetes.kubelet.max_pods`, `container_log_max_size`, `container_log_max_files`, `extra_args` (CLI flags not in KubeletConfiguration, keys without `--`), `extra_config` (deep-merged KubeletConfiguration fields) |

## 4. Validate before returning

Check each item against the repository, not memory:

1. `apiVersion: kubekey.kubesphere.io/v1` and correct `kind`.
2. The Kubernetes version has `builtin/core/defaults/config/v<major.minor>.yaml` (supported minors v1.23 … v1.37).
3. `spec.hosts` is a map, every host referenced by a group exists, and every host has a connector.
4. Node addresses match `cni.pod_cidr` address families (dual-stack: both `internal_ipv4` + `internal_ipv6`; IPv4-only: `internal_ipv4` only; IPv6-only: `internal_ipv6` only), and no node address falls inside `cni.pod_cidr` or `cni.service_cidr`. Pod CIDR and service CIDR must not overlap within the same family (cross-family pairs are allowed).
5. CNI / CRI versions stay at the template defaults unless the user explicitly asks to change them; do not bump `kube_version` without checking the combined matrix in `builtin/core/roles/defaults/defaults/main/01-cluster_require.yaml` (`*_allowed_versions`) and the per-version defaults.
6. Do not add fields that the templates do not contain and that are not in `docs/en/reference/config.md`.
7. For dual-stack, each CIDR lists IPv4 first then IPv6, and Pod/Service CIDRs cannot be changed after installation.

## 5. Output

Return:

1. The complete `inventory.yaml` (or `-o inventory.yaml` file content).
2. The complete `config.yaml`.
3. A short table mapping the user's requirements to the fields changed; state clearly which values are left at defaults and which fields still need user input.
4. The next command:

```bash
kk create cluster -i inventory.yaml -c config.yaml
```

If nodes are reachable, recommend `kk precheck -i inventory.yaml -c config.yaml` before creating the cluster.

## References

- `references/inventory.md` — Inventory field layout, connector, groups, HA example.
- `references/config.md` — common Config fields and the pitfalls to check.
- `docs/en/reference/config.md` — complete configuration reference (English); `docs/zh/reference/config.md` (Chinese).
- `docs/en/installation/high-availability.md` — HA endpoint types and constraints.
- `docs/en/reference/storage.md` — disk / multipath settings.
- `builtin/core/defaults/config/v<minor>.yaml` and `builtin/core/defaults/inventory/localhost.yaml` — source of truth for defaults.
