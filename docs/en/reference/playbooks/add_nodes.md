# Add Nodes (add_nodes.yaml)

`add_nodes.yaml` is used to add new nodes to an existing Kubernetes cluster, supporting the addition of etcd nodes, worker nodes, or control plane nodes.

## Architecture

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
  subgraph P7["Play 7 · etcd · serial 1 · new nodes"]
    direction LR
    R10["etcd/scaling_up/learner"] --> R11["etcd/install"] --> R12["etcd/scaling_up/promote"]
  end
  subgraph P8["Play 8 · etcd · new nodes"]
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

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | import | `hook/pre_install.yaml` | Executes global, group, and host-specific pre-install scripts |
| 3 | all | `defaults/cli` → `precheck` | Loads defaults and checks that new nodes meet join requirements |
| 4 | localhost | `certs/init` → `download` | Generates/updates certificates and downloads resources for new nodes |
| 5 | etcd / k8s_cluster / image_registry / nfs | `native` | Initializes OS environment on new nodes |
| 6 | etcd | `etcd/prepare` → `etcd/backup` | External etcd only: gathers member state, distributes packages/certs, backs up on leader |
| 7 | etcd | `etcd/scaling_up/learner` → `etcd/install` → `etcd/scaling_up/promote` | `serial: 1`; only external etcd, hosts in `need_installed_etcd`, and etcd not yet installed |
| 8 | etcd | `etcd/postprocess` | Refreshes `etcd.env`; restarts etcd when only one member remains |
| 9 | `kube_control_plane` | `kubernetes/sync-etcd-config` | `serial: 1`; external etcd with new members and active kube-apiserver updates apiserver etcd config |
| 10 | `k8s_cluster` | `cri` → `kubernetes/pre-kubernetes` → `kubernetes/init-kubernetes` → `kubernetes/join-kubernetes` → `kubernetes/certs` | Filtered by `add_nodes`; `join-kubernetes` runs only when service state is `not-found`, `kubernetes/certs` only on control plane with `kubernetes.certs.renew=true` |
| 11 | import | `hook/post_install.yaml` | Backs up control plane config, applies security enhancements and post-install scripts |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` / `precheck` / `certs/init` / `download` / `native` | Same as create_cluster; see [create_cluster.md](create_cluster.md) |
| `etcd/prepare` | Gathers etcd state and membership, validates installed version, distributes package and certificates |
| `etcd/backup` | Locates the leader and backs up etcd data on it |
| `etcd/scaling_up/learner` | Waits for healthy members, then adds the new member as a learner |
| `etcd/install` | Installs and starts the etcd service |
| `etcd/scaling_up/promote` | Promotes the learner to a voting member and waits for health |
| `etcd/postprocess` | Refreshes `etcd.env`; restarts etcd when only one member is left |
| `kubernetes/sync-etcd-config` | Updates kube-apiserver etcd configuration and waits for readiness |
| `cri` / `kubernetes/pre-kubernetes` / `kubernetes/init-kubernetes` | Installs CRI, Kubernetes prerequisites, and handles cluster initialization |
| `kubernetes/join-kubernetes` | Generates join config, runs `kubeadm join`, syncs kubeconfig, and sets node annotations |
| `kubernetes/certs` | Deploys certificate renewal script and systemd timer |
