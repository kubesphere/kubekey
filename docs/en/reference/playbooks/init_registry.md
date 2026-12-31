# Initialize Registry (init_registry.yaml)

`init_registry.yaml` is used to initialize and deploy a private image registry (such as Harbor) on specified nodes, including pre-checks, resource download, certificate generation, and registry installation.

## Architecture

```mermaid
flowchart TB
  subgraph P1["Play 1 · all"]
    direction LR
    R1["native/root"]
  end
  subgraph P2["Play 2 · all"]
    direction LR
    R2["defaults/cli"] --> R3["precheck/image-registry"]
  end
  subgraph P3["Play 3 · localhost"]
    direction LR
    R4["certs/init"] --> R5["download"]
  end
  subgraph P4["Play 4 · image_registry · always"]
    direction LR
    R6["native/init"] --> R7["native/dns"] --> R8["cri/docker"] --> R9["image-registry"]
  end
  P1 --> P2 --> P3 --> P4
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | all | `defaults/cli` → `precheck/image-registry` | Loads defaults and validates Docker/Compose versions, registry settings, and HA VIP parameters |
| 3 | localhost | `certs/init` → `download` | Generates registry certificates and downloads packages and images |
| 4 | `image_registry` | `native/init` → `native/dns` → `cri/docker` → `image-registry` | Tagged `always`; initializes OS and local DNS, installs Docker, deploys Harbor or docker-registry |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` / `certs/init` / `download` | Base environment, defaults, certificates, and resource staging |
| `precheck/image-registry` | Validates registry defaults, Harbor/docker-registry prerequisites, and HA VIP settings |
| `native/init` | Sets hostname and runs the initialization script |
| `native/dns` | Updates local DNS entries for the registry and control plane endpoint |
| `cri/docker` | Installs Docker binaries, registry TLS certificates, systemd unit, and starts the service |
| `image-registry` | Depends on `image-registry/docker-compose`, `keepalived` (HA VIP), and `harbor` or `docker-registry` |

## Notes

- Currently supported image registry types include Harbor and docker-registry, determined by `image_registry.type`.
- If using Harbor, please ensure that `docker_version` and `dockercompose_version` are correctly configured.
