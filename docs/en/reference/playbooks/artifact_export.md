# Export Offline Package (artifact_export.yaml)

`artifact_export.yaml` is used to export a complete offline installation package (artifact) for deploying clusters in air-gapped environments.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all · package"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all"]
    direction LR
    R2["defaults/cli"]
  end
  subgraph P3["Play 3 · localhost · package"]
    direction LR
    R3["download"] --> R4["download/package"]
  end
  P1 --> P2 --> P3
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Tagged `package`; prepares sudo environment |
| 2 | all | `defaults/cli` | Loads download manifest and defaults for the target version |
| 3 | localhost | `download` → `download/package` | Both tagged `package`: downloads binaries/images and verifies Helm before exporting the artifact |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` | Base environment and defaults |
| `download` | Resolves download URLs by architecture and version, downloads binaries and images |
| `download/package` | Resets artifact directory, copies binaries/images, and exports the artifact |

## Notes

When executing this playbook, ensure that the required component versions and image lists have been configured so that the packaged content is complete and usable.
