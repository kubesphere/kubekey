# CAPKK admission configuration

Install both managers with [the CAPKK chart](chart/) or [the clusterctl release](../../docs/en/capkk/cluster-templates.md#install-with-clusterctl). The chart packages the CRDs from `crds/`, and `make generate-manifests-capkk` uses the same files when building the clusterctl components.

Managed writes use the controller identity
`system:serviceaccount:capkk-system:capkk-controller-manager`. If the deployment
uses a different ServiceAccount, set `CAPKK_CONTROLLER_USERNAME` on the CAPKK
manager to its full authenticated username.

A controlled Inventory migration can use a temporary grant in
`CAPKK_INVENTORY_MIGRATION_SCOPES`, a JSON array configured on the destination
manager. Each grant contains:

- `username` and, when applicable, the authenticated `uid` and required `group`.
- `inventoryName`, `targetKKCluster`, `targetKKClusterUID`, and
  `targetClusterUID` for the destination objects.
- `record`, an exact copy of the approved `migration` record in the Inventory's
  `infrastructure.cluster.x-k8s.io/capkk-spec` annotation.
  The record's `bindingDigest` is the lowercase hex SHA-256 of the JSON encoding
  of the approved `map[string]InventoryHostBinding` using Go's `encoding/json`.

Install the grant once the destination Cluster and KKCluster exist and their
references agree. A retry can add approved missing bindings and remap the
approved source UIDs to the destination UIDs. Existing bindings and retirement
evidence must agree with the grant. Remove the grant from the manager's
configuration after the migration. The API server separately enforces the
principal's Kubernetes RBAC permissions.
