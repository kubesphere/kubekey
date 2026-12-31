# Initialize OS (init_os.yaml)

`init_os.yaml` is used to initialize the operating system environment of cluster nodes, including system configuration, package installation, and certificate preparation. It is suitable for node preparation before cluster installation.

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
  subgraph P3["Play 3 · localhost"]
    direction LR
    R3["certs/init"] --> R4["download"]
  end
  subgraph P4["Play 4 · etcd / k8s_cluster / image_registry / nfs"]
    direction LR
    R5["native"]
  end
  P1 --> P2 --> P3 --> P4
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | all | `defaults/cli` | Loads version defaults and probes service state |
| 3 | localhost | `certs/init` → `download` | Generates certificates and downloads binaries and images |
| 4 | etcd / k8s_cluster / image_registry / nfs | `native` | Initializes multipath, disks, repositories, NFS, NTP, network, hostname, and local DNS |

### Role Responsibilities

| Role | Function |
|---|---|
| `native/root` / `defaults/cli` | Base environment and defaults |
| `certs/init` | Generates root CA and Kubernetes / etcd / registry certificates |
| `download` | Downloads and verifies required binaries and images |
| `native` | OS initialization aggregate dispatching 8 sub-roles; see [create_cluster.md](create_cluster.md) |

## Notes

- This playbook itself does not actually deploy Kubernetes or CRI; its main purpose is to complete OS-level node preparation.
- It can be used to batch-initialize node environments before formally executing `create_cluster.yaml`.
