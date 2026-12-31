# Renew Certificates (certs_renew.yaml)

`certs_renew.yaml` is used to automatically renew service/workload certificates for the Kubernetes cluster (**CA certificates are not included**).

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
    R3["certs/init"]
  end
  subgraph P4["Play 4 · all"]
    direction LR
    R4["certs/renew"]
  end
  subgraph META["certs/renew sub-roles (by host group)"]
    direction LR
    C1["certs/renew/etcd<br/>etcd group · restart etcd"]
    C2["certs/renew/kubernetes<br/>control plane · restart control plane Pods"]
    C3["certs/renew/image-registry<br/>registry group"]
  end
  P1 --> P2 --> P3 --> P4 --> META
```

## Playbook and Role Functions

### Play Sequence

| # | Target Hosts | Roles / Actions | Function and Conditions |
|---|---|---|---|
| 1 | all | `native/root` | Prepares sudo secure path |
| 2 | all | `defaults/cli` | Loads defaults and service state |
| 3 | localhost | `certs/init` | Prepares CA and signing configuration |
| 4 | all | `certs/renew` | Dispatches via `certs/renew/meta/main.yaml` to etcd, control plane, and registry nodes to detect and renew certificates |

### Role Responsibilities

| Role | Function |
|---|---|
| `certs/init` | Generates/prepares root CA and component certificates |
| `certs/renew/etcd` | Distributes CA, server cert, and key; restarts etcd only when managed by systemd |
| `certs/renew/kubernetes` | Renews control plane certificates and restarts static Pods |
| `certs/renew/image-registry` | Renews certificates on image registry nodes |

## Notes

- CA root certificates will not be renewed automatically. To replace the CA, please handle it manually or recreate the cluster.
- It is recommended to run this playbook before certificates are close to expiration to avoid service interruption.
- etcd service restarts only when Kubekey detects a systemd-managed `etcd.service` on the target node; otherwise certificate files are updated and the operator should restart the service through the node's own management layer.
