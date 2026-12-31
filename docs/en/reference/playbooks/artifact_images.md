# Sync Offline Images (artifact_images.yaml)

`artifact_images.yaml` is used to pull container images required by the cluster and push them to a private image registry. It is commonly used for image preparation in offline environments.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · localhost"]
    direction LR
    R2["defaults/cli"]
  end
  subgraph P3["Play 3 · localhost"]
    direction LR
    R3["download"] --> R4["image-registry/pull"] --> R5["image-registry/push"]
  end
  P1 --> P2 --> P3
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | localhost | `defaults/cli` | Loads defaults and image manifest |
| 3 | localhost | `download` → `image-registry/pull` → `image-registry/push` | Downloads resources, pulls images with tag `pull`, and pushes them to the registry configured by `image_registry` with tag `push` |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` / `download` | Base environment, defaults, and resource download |
| `image-registry/pull` | Pulls required container images |
| `image-registry/push` | Ensures target Harbor projects exist and pushes the image package |

## Notes

- This playbook is typically executed on `localhost`.
- The push target registry is determined by the `image_registry` configuration.
