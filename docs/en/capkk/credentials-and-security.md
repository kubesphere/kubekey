# Credentials and security

## Set up same-namespace SSH credentials

Create one Secret per host or credential boundary in the same management-cluster namespace as the KKCluster and its Inventory. Use a key from your secret manager or an SSH key file already restricted to the operator.

```sh
kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$WORKLOAD_NAMESPACE" \
  create secret generic cp-0-ssh --type=kubernetes.io/ssh-auth \
  --from-file=ssh-privatekey=/secure/path/cp-0.key
```

Reference it from the host's entry in `KKCluster.spec.inventory`.

```yaml
- name: cp-0
  connector:
    type: ssh
    host: 192.0.2.11
    port: 22
    user: ubuntu
    secretRef:
      name: cp-0-ssh
      privateKeyKey: ssh-privatekey
```

The SSH connector supports the existing `password` and `private_key` fields. Use `secretRef.privateKeyKey` to reference a private key stored in a Kubernetes Secret. Keep credentials out of checked-in manifests, shell history, and collected logs.

## Migrate and rotate credentials

1. Record each affected binding ID, host, port, current SSH user, and provider ID. Drain in-flight attempts before changing the credentials they use.
2. Stage the replacement Secret and authorize the new key or password on the corresponding host. Move inline `connector.password` and legacy private-key paths to `connector.secretRef`. For setups using the legacy SSH private-key annotation `kkcluster.infrastructure.cluster.x-k8s.io/ssh-auth`, map each host to the Secret and data key it used.
3. Verify connectivity, host identity, and fresh host-check results for the new Secret reference. Confirm that binding and provider IDs match the recorded IDs. Remove the old annotation after every host has an explicit reference.
4. Retire the old credential after verification and completion of attempts that used it. If the new credential fails, restore the previous known-good Secret reference and verify again before resuming. For an exposed credential, issue a replacement and revoke the compromised credential.

## Authorize SSH access for CABPK

Use an account that can run the required commands with non-interactive `sudo -n` and without a terminal. CAPKK delivers bootstrap files (kubeadm configuration, certificates, and cloud config) through the SSH connector's SFTP `PutFile`, which does not elevate through sudo. The SSH user must therefore have direct write access to the target paths, including `/etc/kubernetes` and its subdirectories.

`root` is the simplest option. For a non-root account, grant direct write permission to those paths in addition to `sudo -n` for command execution, and validate the full bootstrap path against the release's CABPK inputs during preflight.

Connector-wide command redaction, sensitive-file delivery, and managed-executor gating are tracked in follow-up hardening PRs.

## Verify identities and authorizations

| Identity | Scope |
| --- | --- |
| `capkk-controller-manager` | Reconciles CAPKK resources, authorizes managed attempts, and serves CAPKK validation through `capkk-webhook-service`. Renews `controller-leader-election-capkk`. |
| `kk-controller-manager` | Reconciles only KubeKey resources annotated `kubekey.kubesphere.io/source: capkk` in the CAPKK release. Serves Playbook defaulting through `kk-webhook-service` and renews `controller-leader-election-kk`. |
| Managed executor ServiceAccount | Uses a per-attempt namespaced Role for the named Playbook, its status, and the named Inventory when required. Localhost-only component attempts have no Inventory grant. |

The consolidated chart grants each manager explicit ClusterRole rules and a namespace-scoped Role for its Lease. Check the two Leases in the provider namespace over multiple renewals. Check that an executor ServiceAccount can read its named Playbook and update the authorized status but is denied Secret enumeration, Pod creation, Lease changes, and RBAC management.

The CAPKK manager uses a protected workload-cluster connection to issue a short-lived `TokenRequest` for a component attempt. That identity is scoped to the component's approved resources and actions. Use the attempt's read-only kubeconfig only for the relevant workload API command. Management API traffic and Playbook status updates continue to use the Pod's management-cluster identity. Confirm temporary credentials and bindings are removed after completion. If authorization expires during an operation, verify what completed before requesting another attempt. See [Kubernetes ServiceAccount credentials](https://kubernetes.io/docs/reference/access-authn-authz/service-accounts-admin/).

## Prepare component installation authorization

Cluster-level CNI and StorageClass components run from a localhost attempt with a short-lived workload identity. The identity is limited to the approved resources and verbs for the selected component profile and has no Secret access. The bundled component roles therefore set `HELM_DRIVER=configmap`, so Helm stores each release in a ConfigMap in the release namespace.

The scoped profiles currently cover Calico and Flannel CNI and the local StorageClass (`localpv-provisioner` 4.4.0 with `local.enabled: true`). Other CNI types, `multi_cni`, NFS, and other StorageClass versions fail before dispatch with a missing scoped component access profile.

The charts also create ClusterRoles and ClusterRoleBindings whose rules exceed the attempt identity. Kubernetes RBAC escalation prevention rejects creating those objects from the attempt. Pre-create the chart RBAC objects before the first component attempt so Helm can update them as part of the release:

- Calico, release `calico` in namespace `tigera-operator`: the `tigera-operator` and `tigera-operator-secrets` ClusterRoles, the `tigera-operator` ClusterRoleBinding, and the `tigera-operator-secrets` RoleBinding in `tigera-operator`.
- Local StorageClass, release `localpv-provisioner` in namespace `kube-system`: the `localpv-provisioner` ClusterRole and ClusterRoleBinding.

Create the objects with the rules from the chart and add the Helm release ownership metadata to every object: label `app.kubernetes.io/managed-by: Helm`, and annotations `meta.helm.sh/release-name` and `meta.helm.sh/release-namespace` matching the release. The component attempt can then update these named objects. For an existing StorageClass, ensure `openebs-hostpath` belongs to the `localpv-provisioner` release in `kube-system`; CAPKK rejects the storage component if its ownership differs.

## Retire old administrator kubeconfig copies

Inspect upgraded nodes for copies of `/etc/kubernetes/admin.conf` distributed by older CAPKK workflows. Check consumers and establish scoped replacement kubeconfigs before removing those copies and any shared-volume or backup copies. Preserve kubeadm-managed control-plane files still required by the operator. Handle exposed certificates according to their identity and privileges. Removing the file leaves any copies of its client certificate usable until expiration or revocation of the relevant trust or privileges. Older `system:masters` credentials bypass ordinary RBAC, so review the cluster's client CA response plan if such a credential leaked. See [kubeadm certificate management](https://kubernetes.io/docs/tasks/administer-cluster/kubeadm/kubeadm-certs/).
