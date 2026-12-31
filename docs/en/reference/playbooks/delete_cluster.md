# Delete Cluster (delete_cluster.yaml)

`delete_cluster.yaml` is used to uninstall the entire Kubernetes cluster and its related components, supporting selective resource cleanup based on configuration.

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
  subgraph P3["Play 3 · k8s_cluster"]
    direction LR
    R3["uninstall/kubernetes"] --> R4["uninstall/cri"] --> R5["uninstall/storage"] --> R6["Clean local DNS"]
  end
  subgraph P4["Play 4 · etcd · external"]
    direction LR
    R7["etcd/scaling_down"]
  end
  subgraph P5["Play 5 · image_registry"]
    direction LR
    R8["uninstall/image-registry"]
  end
  P1 --> P2 --> P3 --> P4 --> P5
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | all | `defaults/cli` | Loads defaults and service state |
| 3 | `k8s_cluster` | `uninstall/kubernetes` → `uninstall/cri` → `uninstall/storage` → post_tasks | Resets kubeadm state; uninstalls CRI when `delete.cri=true` and node is not in `image_registry`; cleans storage when `delete.data=true`; removes hosts markers when `delete.dns=true` |
| 4 | etcd | `etcd/scaling_down` | Only when `delete.etcd=true` and `etcd.deployment_type=external` |
| 5 | `image_registry` | `uninstall/image-registry` | Only when `delete.image_registry=true` |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` | Base environment and defaults |
| `uninstall/kubernetes` | `kubeadm reset`, removes renewal timer, kubeconfig, and KubeKey directories |
| `uninstall/cri` | Uninstalls containerd / Docker and crictl according to the configured runtime |
| `uninstall/storage` | Cleans storage disks and data when `delete.data=true` |
| `etcd/scaling_down` | Stops and removes external etcd members |
| `uninstall/image-registry` | Stops and cleans Harbor / docker-registry / Keepalived / Compose |

## Notes

- Please confirm that important data has been backed up before deleting the cluster.
- You can control whether to clean up corresponding resources through the `delete` configuration items (e.g. `delete.cri`, `delete.etcd`, `delete.dns`, `delete.image_registry`).
