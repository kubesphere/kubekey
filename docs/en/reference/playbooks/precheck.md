# Cluster Precheck (precheck.yaml)

`precheck.yaml` is used to perform environment and condition checks on nodes before cluster installation or expansion, ensuring that requirements for the operating system, Kubernetes, network, etcd, container runtime, and storage are met.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all · always"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all · always"]
    direction LR
    R2["defaults/cli"] --> R3["precheck"]
  end
  subgraph META["precheck sub-roles (by host and tag)"]
    direction LR
    C1["inventory / image-registry/network / artifact<br/>localhost"]
    C2["os / network<br/>non-localhost · tag: os,network"]
    C3["kubernetes / etcd / nfs<br/>by group · tag: kubernetes,etcd,nfs"]
    C4["cri / cni / storageclass / storage<br/>tag: cri,cni,storageclass,storage"]
  end
  P1 --> P2 --> R3 --> META
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Tag `always`; sudo secure path, unaffected by tag filtering |
| 2 | all | `defaults/cli` → `precheck` | Tag `always` loads defaults; `precheck` dispatches 12 sub-roles via `precheck/meta/main.yaml` |

### Role Responsibilities

| Role | Function |
|---|---|
| `defaults/cli` | Loads defaults, architecture, and service status used by the checks |
| `precheck/inventory` | localhost: non-empty k8s/etcd groups and odd etcd member count |
| `precheck/image-registry/network` | localhost: registry certificates and authentication settings |
| `precheck/artifact` | localhost · tag `artifact`: artifact extension and MD5 checksum |
| `precheck/os` | non-localhost · tag `os`: hostname, OS release, architecture, memory, kernel, cgroup v2, CPU microarchitecture, sysctl, ulimit |
| `precheck/network` | non-localhost · tag `network`: IP/interfaces, dual-stack CIDR, address family, CNI validity, Pod address space |
| `precheck/kubernetes` | k8s_cluster · tag `kubernetes`: kube-vip, K8s version, installed version, nftables proxy mode |
| `precheck/etcd` | etcd · tag `etcd`: deployment type, target version, WAL fsync disk I/O, stacked etcd warning |
| `precheck/cri` | tag `cri`: container manager, containerd version/compatibility, Docker live-restore |
| `precheck/cni` | localhost · tag `cni`: Calico/Cilium/Kube-OVN vs K8s version, Spiderpool constraints |
| `precheck/storageclass` | localhost · tag `storageclass`: localpv provisioner version |
| `precheck/storage` | tag `storage`: Web installer storage disk validation |
| `precheck/nfs` | nfs · tag `nfs`: single NFS server enforcement |

## Filtering by category

Precheck supports filtering checks by category (tag), so you can run or skip specific categories:

- **Whitelist (run only the listed categories)**: `kk precheck --tags cri,os` runs only the container-runtime (cri) and OS (os) checks; all other categories are skipped. Positional arguments work too: `kk precheck cri os`.
- **Blacklist (skip the listed categories)**: `kk precheck --skip-tags cri` runs every category except the container runtime. `--skip-tags` is the recommended way to "turn off one category while keeping the rest".

When no filter is given, `kk precheck` runs all categories. Roles tagged `always` (e.g. `native/root`, `defaults`) always execute regardless of filtering.

> **Also available inside create / scale / upgrade flows**: the precheck role is embedded in `kk create cluster`, `kk add nodes`, `kk upgrade`, and similar flows. Passing `--skip-tags` / `--tags` to those commands filters precheck by the same categories (e.g. `kk create cluster --skip-tags cri` skips the container-runtime check but still installs the cluster). Note that on these full-flow commands `--tags` is a whitelist over the whole playbook, so to disable a single precheck category prefer `--skip-tags`.

Available category tags: `artifact`, `cri`, `cni`, `storageclass`, `os`, `network`, `storage`, `kubernetes`, `etcd`, `nfs`.

## Notes

- If any check fails, the playbook will stop execution and return the corresponding error message.
- It is recommended to always run this playbook before formal installation or adding nodes to avoid mid-process failures.

## Known Issues

- **runc masked-path mount fails on Ubuntu 20.04 (5.4 kernel)**: runc 1.3.6 and later mount masked `/proc` paths with a tmpfs carrying `nr_blocks=1,nr_inodes=1` (opencontainers/runc#5275). The official Ubuntu 20.04 5.4 kernel carries a Canonical-private `mm/shmem.c` patch that enforces a lower bound of 2 on `nr_inodes` and rejects the mount, so every pod fails to start with `can't mask dir "/proc/acpi": ... invalid argument` (opencontainers/runc#5348). The patch is absent from mainline/stable kernels and from Ubuntu 22.04+ (5.15+), so Debian, RHEL/CentOS, and Ubuntu 22.04+ nodes are unaffected. runc v1.5.1+ ships a fallback using `nr_inodes=2` that resolves this. KubeKey's default runc (v1.3.6 / v1.4.3 in containerd mode) triggers this on Ubuntu 20.04 + 5.4 kernel nodes; the precheck does not guard against it yet, so upgrade runc to v1.5.1+ or the distribution on affected nodes.
