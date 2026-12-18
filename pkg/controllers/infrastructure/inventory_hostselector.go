package infrastructure

import (
	"maps"
	"slices"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

func syncInventoryGroups(inv *kkcorev1.Inventory, spec *capkkinfrav1beta1.InventoryCAPKKSpec, hosts map[string]*inventoryHost) {
	for name, group := range inv.Spec.Groups {
		group.Hosts = slices.DeleteFunc(group.Hosts, func(host string) bool {
			_, exists := inv.Spec.Hosts[host]
			return !exists && host != _const.VariableLocalHost
		})
		if group.Hosts == nil {
			group.Hosts = []string{}
		}
		inv.Spec.Groups[name] = group
	}

	groups := map[string][]string{
		getControlPlaneGroupName(): {},
		getWorkerGroupName():       {},
	}
	for _, name := range slices.Sorted(maps.Keys(spec.Bindings)) {
		b := spec.Bindings[name]
		host := hosts[name]
		if host == nil || host.status.IdentityMismatch || b.HandoverAudit != nil ||
			host.status.FailureReason == "DuplicateTarget" || host.status.FailureReason == "DuplicateHostName" {
			continue
		}
		switch b.State {
		case capkkinfrav1beta1.InventoryHostBindingReserved, capkkinfrav1beta1.InventoryHostBindingProvisioning,
			capkkinfrav1beta1.InventoryHostBindingReady, capkkinfrav1beta1.InventoryHostBindingCleaning:
			if slices.Contains(b.Roles, "control-plane") {
				groups[getControlPlaneGroupName()] = append(groups[getControlPlaneGroupName()], name)
			}
			if slices.Contains(b.Roles, "worker") {
				groups[getWorkerGroupName()] = append(groups[getWorkerGroupName()], name)
			}
		}
	}
	if inv.Spec.Groups == nil {
		inv.Spec.Groups = make(map[string]kkcorev1.InventoryGroup)
	}
	for name, hosts := range groups {
		group := inv.Spec.Groups[name]
		group.Hosts, group.Groups = hosts, nil
		inv.Spec.Groups[name] = group
	}
	group := inv.Spec.Groups[defaultClusterGroup]
	group.Hosts = []string{}
	group.Groups = []string{getControlPlaneGroupName(), getWorkerGroupName()}
	inv.Spec.Groups[defaultClusterGroup] = group
}
