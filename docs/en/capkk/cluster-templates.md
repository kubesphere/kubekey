# Cluster templates and upgrades

## Install the provider

Use an isolated management cluster for initial validation. Choose matching versions of `clusterctl`, CAPI core, the Kubeadm Bootstrap Provider, and Kubeadm Control Plane. Both installation methods deploy `capkk-controller-manager` and `kk-controller-manager` in a single provider installation.

### Install with clusterctl

Set the release and management kubeconfig for your environment. Configure `clusterctl` to use the CAPKK release repository or your mirror.

```sh
cat > clusterctl-capkk.yaml <<EOF_CONFIG
providers:
  - name: kk
    type: InfrastructureProvider
    url: https://github.com/kubesphere/kubekey/releases/${CAPKK_VERSION}/infrastructure-components.yaml
EOF_CONFIG

clusterctl init --kubeconfig "$MGMT_KUBECONFIG" --config clusterctl-capkk.yaml \
  --core "cluster-api:${CAPI_VERSION}" \
  --bootstrap "kubeadm:${CAPI_VERSION}" \
  --control-plane "kubeadm:${CAPI_VERSION}" \
  --infrastructure "kk:${CAPKK_VERSION}"
```

### Install with Helm

Install CAPI core, CABPK, KCP, and cert-manager before installing the [CAPKK chart](../../../config/capkk/chart/). Set `CAPKK_IMAGE_TAG` to the published image tag for the release. Change the three image repositories in the chart values if you use a mirror.

```sh
helm upgrade --install capkk config/capkk/chart --kubeconfig "$MGMT_KUBECONFIG" \
  --namespace capkk-system --create-namespace \
  --set-string capkkControllerManager.image.tag="$CAPKK_IMAGE_TAG" \
  --set-string kkControllerManager.image.tag="$CAPKK_IMAGE_TAG" \
  --set-string executor.image.tag="$CAPKK_IMAGE_TAG"
```

With an external issuer, set `webhook.certManager.enabled=false`, provide the Secret named in `webhook.secretName` with `tls.crt` and `tls.key`, and set `webhook.caBundle` to its base64-encoded PEM CA. The certificate must cover both `capkk-webhook-service.<namespace>.svc` and `kk-webhook-service.<namespace>.svc`.

After a Helm install, use `clusterctl generate cluster --from` with the release's cluster templates. The template flags below apply to both installation methods.

## Generate a single-control-plane cluster

The default example creates one control-plane machine and one worker in `md-0`. Set `CONTROL_PLANE_ENDPOINT_HOST` to an unused and reachable virtual IP, and set `CONTROL_PLANE_ENDPOINT_PORT` if it differs from 6443. The examples default to `CONTROL_PLANE_ENDPOINT_TYPE=kube-vip`. For providers built from the existing v1beta1 controller, export `CONTROL_PLANE_ENDPOINT_TYPE=kube_vip` before rendering either flavor. Set `dns` when making the endpoint available through a separately managed DNS name and load balancer. Keep the host and port identical in `Cluster.spec.controlPlaneEndpoint` and `KKCluster.spec.controlPlaneEndpoint`.

The sample `INVENTORY_HOSTS` values are documentation addresses. Supply real hosts, SSH users, ports, Secret names, and `vars.internal_ipv4` (or `internal_ipv6`) in a JSON array. JSON is accepted by the YAML template processor. Keep `vars` as an object; an omitted or null `vars` value fails KKCluster validation.

```sh
export CONTROL_PLANE_ENDPOINT_HOST=192.0.2.100
export INVENTORY_HOSTS='[
  {"name":"cp-0","connector":{"type":"ssh","host":"192.0.2.11","port":22,"user":"ubuntu","secretRef":{"name":"cp-0-ssh","privateKeyKey":"ssh-privatekey"}},"vars":{"internal_ipv4":"192.0.2.11"}},
  {"name":"worker-0","connector":{"type":"ssh","host":"192.0.2.21","port":22,"user":"ubuntu","secretRef":{"name":"worker-0-ssh","privateKeyKey":"ssh-privatekey"}},"vars":{"internal_ipv4":"192.0.2.21"}}
]'

clusterctl generate cluster example --kubeconfig "$MGMT_KUBECONFIG" --config clusterctl-capkk.yaml \
  --infrastructure "kk:${CAPKK_VERSION}" --target-namespace "$WORKLOAD_NAMESPACE" \
  --kubernetes-version "$KUBERNETES_VERSION" --control-plane-machine-count 1 --worker-machine-count 1 \
  > example.yaml
```

Pre-create the referenced Secrets in the workload object's namespace on the **management** cluster. Update `CRI_CONTAINER_MANAGER` and `CRI_SOCKET` together if changing the runtime. The example uses containerd for KCP init, control-plane join, and worker join. Set CNI, StorageClass, and the node label policy on `KKCluster.spec.components`. See [SSH credential setup](credentials-and-security.md).

## Generate a three-control-plane cluster with two worker deployments

The `ha` flavor uses three control-plane machines sharing one kube-vip endpoint. It creates general workers in `md-0` and workers with the `dedicated=workloads:NoSchedule` taint in `md-1`. Add a matching toleration to workloads that may run on the dedicated workers. The MachineDeployment selectors isolate their Machines. Both deployments draw eligible hosts from the same CAPKK Inventory.

Set `INVENTORY_HOSTS` to a replacement array with at least five eligible hosts for the default counts. Provide extra capacity for surge or remediation. Ensure the reserved VIP is routable from all hosts and is on the network where control-plane nodes can advertise it. Use `--control-plane-machine-count 3` explicitly because `clusterctl` supplies its own replica variables.

```sh
export DEDICATED_WORKER_MACHINE_COUNT=1
clusterctl generate cluster example-ha --kubeconfig "$MGMT_KUBECONFIG" --config clusterctl-capkk.yaml \
  --infrastructure "kk:${CAPKK_VERSION}" --flavor ha --target-namespace "$WORKLOAD_NAMESPACE" \
  --kubernetes-version "$KUBERNETES_VERSION" --control-plane-machine-count 3 --worker-machine-count 1 \
  > example-ha.yaml
```

The example MachineHealthCheck targets `md-0`. Review the startup timeout, Ready condition thresholds, and unhealthy-machine limit for your environment. CAPKK needs eligible spare capacity to replace a failed Machine while its prior host is quarantined.

For a source checkout, replace `--infrastructure ...` and `--flavor ha` with `--from config/capkk/release/cluster-template-ha.yaml`. Use `cluster-template.yaml` for the single-control-plane example. See [clusterctl template generation](https://cluster-api.sigs.k8s.io/reference/clusterctl/commands/generate-cluster.html).

## Validate before applying

1. Confirm both provider Deployments are available and the two admission configurations trust their serving certificate. Check `capkk-webhook-service` and `kk-webhook-service` endpoints.
2. Check the references resolve within the target namespace, the control-plane endpoint matches, and each deployment selector matches only its own Machine labels. Confirm the CAPI, KCP, CABPK, and CAPKK versions used by the manifest are served.
3. Confirm referenced Secret names and keys exist, SSH ports are reachable, and hosts match the capacity and network plan. Check the selected runtime and the CABPK socket on both init and join.
4. Validate the rendered manifest using the management API. Repeat for the HA manifest before applying it.

   ```sh
   kubectl --kubeconfig "$MGMT_KUBECONFIG" -n "$WORKLOAD_NAMESPACE" \
     apply --dry-run=server --validate=strict -f example.yaml
   ```

5. In the isolated environment, apply the manifest and confirm host checks, KCP initialization, component readiness, and worker registration with stable provider IDs. Exercise scaling and remediation with spare hosts before promoting a release.

## Migrate legacy settings before an upgrade

Export the active objects and record effective versions, runtime sockets, image references, storage paths, and provider IDs. For clusters that used the removed v1.23.15 defaults, verify the old effective Docker version and pin `cri.docker_version: "24.0.6"` under `KKMachineTemplate.spec.template.spec.config` if that was the version in use. Retain the matching Docker runtime and legacy dockershim socket. Core defaults are shared with the KubeKey CLI and can differ from the old CAPKK defaults.

Move flat runtime fields such as `containerd_version`, `runc_version`, and `cridockerd_version` under `cri`. Move cluster-wide CNI and storage overrides to `KKCluster.spec.components.cni` and `storageClass`. Resolve conflicting `flannel_version` and historical `fannel_version` values. Review `dockercompose_version` against the selected registry and resolve unsupported `ciliumcli_version` explicitly. For local storage, compare the rendered provisioner and helper image references, data path, default class, and ownership before adopting updated configuration.

Keep existing template references and provider IDs during migration. A new MachineTemplate reference can trigger a rollout. If an effective legacy value cannot be recovered, pause affected new installs until it is pinned. Follow the [coordinated upgrade and rollback procedure](operations-and-recovery.md#upgrade-or-roll-back-the-executor-and-project-together).
