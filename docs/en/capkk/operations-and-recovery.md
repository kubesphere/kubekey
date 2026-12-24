# Operations and recovery

Run these commands against the management cluster. In the examples, `MGMT_KUBECONFIG` selects that cluster, `NS` is the workload object's namespace, `INV` is its Inventory, and `MACHINE` is the affected KKMachine.

## Configure runtime paths and version defaults

Both managers mount `capkk-config` at `/etc/capkk/config` and read `config.yaml` through `CAPKK_CONFIG_FILE`. Set the paths through the chart's `capkkConfig` values or patch the ConfigMap in the Kustomize deployment before applying it.

| Key | Default |
| --- | --- |
| `projectDir` | `/capkk/project/` |
| `binaryDir` | `/capkk/kubekey/` |
| `workDir` | `/kubekey/` |
| `cloudConfigPath` | `/capkk/cloud/cloud-config` |
| `kubeconfigPath` | `/capkk/cloud/kubeconfig` |
| `defaultsDir` | `/etc/capkk/defaults` |

Set an absolute path and provision the referenced files or volumes wherever the path is used. Keep credentials in Secrets. Configure the executor image, pull policy, and verbosity through the chart's `executor` values or the release generator's `KK_EXECUTOR_IMG`, `TAG`, `EXECUTOR_IMAGE_PULLPOLICY`, and `EXECUTOR_VERBOSE` Make variables.

The executor runs playbook commands through the local connector with `sudo -SE` and uses common utilities such as `awk`. Ensure the executor image includes `sudo` and the shell utilities required by the selected playbooks. For component installation, also ensure the binary/artifact volume contains the charts and packages referenced by the playbooks (for example CNI and local StorageClass charts under `{{ .binary_dir }}`).

For version overrides, the managers mount `capkk-defaults` at `/etc/capkk/defaults`. Set a key such as `v1.32.yaml` under Helm's `defaultsOverrides` or in `capkk-defaults.data` for Kustomize. Each value is the text of a complete KubeKey `Config` with a `spec` mapping. Start from the corresponding [core default](../../../builtin/defaults/) and edit the versions you want to pin. CAPKK selects the matching minor-version file first, then `defaults.yaml`, then the built-in defaults. Explicit cluster or machine overrides still apply on top of the selected file. If you set a different `defaultsDir`, place the files at that path in the managers.

## Inspect and verify a quarantined host

```sh
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$NS" get inventory "$INV" \
  -o jsonpath='{.metadata.annotations.infrastructure\.cluster\.x-k8s\.io/capkk-spec}'
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$NS" get kkmachine "$MACHINE" \
  -o jsonpath='{.spec.operation}'
```

1. Record the host and binding ID, Machine and KKMachine UIDs, provider ID, operation and attempt, and any pending revocations. Decode the Inventory's `infrastructure.cluster.x-k8s.io/capkk-spec` annotation and inspect `bindings` for `Quarantined`, `quarantine.reason`, and cleanup evidence. Check the corresponding Playbook's `infrastructure.cluster.x-k8s.io/capkk-playbook` annotation and executor Pod status for the attempt.
2. Verify that the old executor is gone, its dispatch is closed, and no SSH command from the attempt is still active. Revoking a token or finding a missing Pod gives no evidence about the result of an SSH command already sent.
3. Use separate read-only access to compare the host's kubelet state, process arguments, bootstrap or cleanup markers, and cluster endpoint with the binding. If the workload API is reachable, also compare the Node UID, name, and provider ID. A mismatched identity or an unreachable host keeps the binding quarantined.
4. Correct the failure cause. If cleanup or bootstrap already completed, let the controller reconcile the verified result. If another attempt is needed and the old attempt is closed, use the scoped recovery request below.

## Authorize a retry or hand over a host

Prepare a `grant.json` containing the current values for the affected object. `requestID` must be unique for this request and `actor` identifies the approving operator. The grant and the annotation must contain the same fields and values.

```json
{
  "namespace": "workloads",
  "machineUID": "<KKMachine metadata.uid>",
  "bindingID": "<spec.operation.bindingID>",
  "operationID": "<spec.operation.operationID>",
  "attempt": 1,
  "requestID": "<unique request ID>",
  "action": "retry",
  "actor": "<approved operator>",
  "reason": "<verification outcome>",
  "auditRef": "<incident or change record>"
}
```

A deployment administrator sets `CAPKK_MACHINE_RECOVERY_GRANTS` to a JSON array containing this exact object on the CAPKK manager and waits for the rollout. The requester needs Kubernetes RBAC to annotate the named KKMachine.

```sh
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$NS" annotate kkmachine "$MACHINE" \
  "infrastructure.cluster.x-k8s.io/capkk-recovery-request=$(cat grant.json)" --overwrite
```

When ready to proceed, allow reconciliation and check the operation and binding. The retry authorizes one new attempt against the same binding and leaves the automatic retry budget intact. Keep the grant until the authorized attempt records its terminal result and then remove the grant and request annotation. If CAPKK reports `RecoveryNotAuthorized`, compare the active grant, the annotation and the current attempt details.

For manual handover, obtain separate authorization for `action: "handover"` and include a reason and audit reference. The KKMachine must be deleting, the operation unconfirmed, the binding quarantined, and the old executor and grants cleared. Record physical custody and the remediation plan in the audit reference. Confirm the Inventory records `handoverAudit` and CAPKK retains the immutable `capkk-handover-*` audit Secret. The host remains out of the allocation pool and its automatic cleanup is handed to the named operator.

## Full-cluster teardown

Delete the CAPI Cluster and follow its Machine, KKMachine, and Inventory finalizers. CAPKK can release a previously unused reservation when it proves host changes never started. For used hosts, it records verified local cleanup before the KKMachine exits. In a running cluster, reuse waits until the old CAPI Machine and workload Node have exited and node identity checks pass.

During full teardown, the final control plane can take the workload API offline. Inventory finalization can proceed after all recorded Machines and KKMachines have exited and every claimed host has verified cleanup or independent handover evidence. Hosts from the deleting Inventory stay out of the pool. An unconfirmed record keeps the Inventory protected even if the previous Machine objects are gone. Use verified retry or authorized handover to resolve remaining records and preserve their audit trail.

## Move to another management cluster

1. Install matching compatible providers and verify working admission on both management clusters. Record source Cluster, KKCluster, Inventory and Machine UIDs, binding IDs, provider IDs, and retirement and quarantine evidence. Approve a migration ID, the authenticated migration principal, source and target scopes, and the binding digest.
2. Freeze new dispatch on the source and let active attempts settle. Keep `clusterctl.cluster.x-k8s.io/block-move` on a discovered object until old operations are settled and temporary authorization is revoked. Check the move scope with `--dry-run`. Prepare the destination in maintenance mode so it cannot dispatch during partial transfer. If using controller gates for the destination, keep the CAPKK and generic admission handlers enabled.
3. In the target namespace, separately stage any SSH Secret outside the move graph with the referenced name and data keys. Install the destination grant in `CAPKK_INVENTORY_MIGRATION_SCOPES` as part of the staged move. The grant must match the approved `migration` record in the Inventory's `infrastructure.cluster.x-k8s.io/capkk-spec` annotation, the principal, and the real target Cluster and KKCluster UIDs. Plan the target owner creation stage before transferring managed Inventory records. See [the admission configuration](../../../config/capkk/README.md).
4. Remove the source move block after prechecks pass. Keep source dispatch frozen and run the move with the approved principal.

   ```sh
   clusterctl move --kubeconfig "$SOURCE_KUBECONFIG" \
     --to-kubeconfig "$TARGET_KUBECONFIG" --namespace "$NS"
   ```

5. After an interruption, verify current target owner UIDs, binding digest and the destination grant before retrying. A retry may fill in approved missing records while retaining existing bindings and newer retirement evidence. Resolve ownership or binding conflicts before retrying. Preserve historical Playbooks as evidence and verify they do not create new executors after UID changes.
6. Recheck SSH and host identities at the target, including quarantined hosts and missing credentials. Confirm the same binding IDs, host targets, and provider IDs, with no two managers dispatching to the same host. Once handover is verified, revoke the temporary migration grant and principal's move-specific permissions. Retire obsolete source credentials and resume target reconciliation.

See [clusterctl move semantics](https://cluster-api.sigs.k8s.io/reference/clusterctl/commands/move.html).

## Upgrade or roll back the executor and project together

The Docker build assembles shared core roles and the CAPKK playbook entry points in `/capkk/project/`. To build an override volume, run from the same source revision as the intended executor image.

```sh
./hack/assemble-capkk-project.sh --verify-only
./hack/assemble-capkk-project.sh /path/to/new-project
```

Stage the contents at the root of a new PVC reachable in each executor namespace. The CAPKK manager mounts that PVC read-only at `/capkk/project/` when `CAPKK_VOLUME_PROJECT` is set. Copy the entire assembled project, including `roles/` and `playbooks/`. A project override supplies the complete dependency tree for the selected playbook.

1. Record the current manager and executor digests, project PVC, role inputs, provider IDs, and bindings. Pin confirmed legacy values before adopting core defaults. Pause new dispatch and drain active attempts. Install compatible CRDs and keep the permissions required by remaining attempts until they close.
2. Upgrade both manager images together through the CAPKK chart or the `clusterctl` release. Pin the executor image and update `CAPKK_VOLUME_PROJECT` in the same rollout when using a project PVC. Leave `CAPKK_VOLUME_PROJECT` unset to use the image's assembled project. Set the image pull policy and a numeric executor verbosity, such as `4`.
3. Verify the installation inputs with `./hack/verify-capkk-release.sh`. For a `clusterctl` release, pass the generated `infrastructure-components.yaml` as the script argument. Confirm both Leases renew, the KubeKey controller limits its reconciliation to `kubekey.kubesphere.io/source: capkk`, the project resolves its roles, and existing provider IDs and bindings are stable. Test on isolated hosts before restoring production dispatch.
4. For rollback, freeze dispatch and finish or verify active attempts. Roll back to the previous compatible manager configuration and restore the executor image and project PVC as a pair. If the old version cannot read current data or could replay operations, remain paused and repair forward. Preserve CRDs, bindings, audit records, and finalizers throughout the rollback.
