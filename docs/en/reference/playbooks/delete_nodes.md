# Delete Nodes (delete_nodes.yaml)

`delete_nodes.yaml` is used to safely remove specified nodes from the cluster, including eviction and deletion of nodes from Kubernetes, etcd decommissioning, CRI uninstallation, and DNS cleanup.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all"]
    direction LR
    R2["defaults/cli"]
  end
  subgraph P3["Play 3 · etcd"]
    direction LR
    R3["etcd/prepare"]
  end
  subgraph P4["Play 4 · etcd · serial 1"]
    direction LR
    R4["etcd/scaling_down"]
  end
  subgraph P5["Play 5 · etcd · remaining nodes"]
    direction LR
    R5["etcd/postprocess"]
  end
  subgraph P6["Play 6 · kube_control_plane · serial 1"]
    direction LR
    R6["Assert one control plane remains"] --> R7["kubernetes/sync-etcd-config"]
  end
  subgraph P7["Play 7 · k8s_cluster · delete_nodes"]
    direction LR
    R8["cordon / drain / delete node"] --> R9["uninstall/kubernetes"] --> R10["uninstall/cri"] --> R11["uninstall/storage"] --> R12["Clean local DNS"]
  end
  subgraph P8["Play 8 · etcd"]
    direction LR
    R13["etcd"]
  end
  subgraph P9["Play 9 · image_registry"]
    direction LR
    R14["uninstall/image-registry"]
  end
  P1 --> P2 --> P3 --> P4 --> P5 --> P6 --> P7 --> P8 --> P9
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | all | `defaults/cli` | Loads defaults and service state |
| 3 | etcd | `etcd/prepare` | When `delete.etcd=true` and external: gathers etcd state |
| 4 | etcd | `etcd/scaling_down` | `serial: 1`; removes members in `need_uninstall_etcd` one by one |
| 5 | etcd | `etcd/postprocess` | Refreshes `etcd.env` on remaining etcd nodes |
| 6 | `kube_control_plane` | pre_tasks assertion + `kubernetes/sync-etcd-config` | `serial: 1`; ensures at least one installed control plane node remains, then syncs etcd config to surviving control planes |
| 7 | `k8s_cluster` | pre_tasks → `uninstall/kubernetes` → `uninstall/cri` → `uninstall/storage` → post_tasks | pre_tasks delegate to a surviving control plane for `cordon`, `drain`, Calico `calicoctl delete node`, and `kubectl delete node`; roles filter by `delete_nodes`; `delete.dns=true` removes hosts markers |
| 8 | etcd | `etcd` | Cleans up etcd service and data on removed external etcd nodes |
| 9 | `image_registry` | `uninstall/image-registry` | Uninstalls the image registry when `delete.image_registry=true` and node is in `delete_nodes` |

### Role Responsibilities

| Role | Function |
|---|---|
| `etcd/prepare` / `etcd/scaling_down` / `etcd/postprocess` | Gathers state, removes etcd members, refreshes remaining node configuration |
| `kubernetes/sync-etcd-config` | Updates kube-apiserver etcd endpoints and waits for readiness |
| `uninstall/kubernetes` | Runs `kubeadm reset`, removes the certificate renewal timer and kubeconfig, cleans KubeKey files |
| `uninstall/cri` | Depends on `uninstall/cri/containerd`, `uninstall/cri/docker`, and `uninstall/cri/crictl` |
| `uninstall/storage` | Cleans mounted storage disks when `delete.data=true` |
| `etcd` | Removes etcd service and residual files on the target node |
| `uninstall/image-registry` | Stops and cleans Harbor / docker-registry / Keepalived / Docker Compose |

## Notes

- Before deleting a node, ensure that workloads on the node have been migrated or backed up.
- Deleting control plane nodes will trigger additional safety checks to prevent accidental deletion that could cause cluster loss of control.
