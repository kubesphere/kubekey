# Delete Registry (delete_registry.yaml)

`delete_registry.yaml` is used to uninstall a deployed private image registry (such as Harbor or docker-registry) and clean up local DNS resolution configuration.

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
  subgraph P3["Play 3 · image_registry"]
    direction LR
    R3["uninstall/image-registry"] --> R4["Clean local DNS"]
  end
  P1 --> P2 --> P3
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | all | `defaults/cli` | Loads defaults and service state |
| 3 | `image_registry` | `uninstall/image-registry` → post_tasks | Uninstalls the registry by `image_registry.type`; removes hosts markers when `delete.dns=true` |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` | Base environment and defaults |
| `uninstall/image-registry` | Depends on `harbor` or `docker-registry`, `keepalived`, and `docker-compose` (when `delete.cri=true`) |

## Notes

- Before deleting the image registry, please ensure that there are no images in the registry that the cluster depends on, or that images have been migrated.
- This operation only uninstalls the image registry service; it does not delete the container runtime or Kubernetes components in the cluster.
