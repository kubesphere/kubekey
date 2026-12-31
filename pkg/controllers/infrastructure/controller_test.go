package infrastructure

import (
	"testing"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
)

func testInventorySpec(inv *kkcorev1.Inventory) *capkkinfrav1beta1.InventoryCAPKKSpec {
	spec, err := capkkinfrav1beta1.GetInventoryCAPKKSpec(inv)
	if err != nil {
		panic(err)
	}
	if spec != nil && spec.Bindings == nil {
		spec.Bindings = make(map[string]capkkinfrav1beta1.InventoryHostBinding)
	}
	return spec
}

func setTestInventorySpec(inv *kkcorev1.Inventory, spec *capkkinfrav1beta1.InventoryCAPKKSpec) {
	if err := capkkinfrav1beta1.SetInventoryCAPKKSpec(inv, spec); err != nil {
		panic(err)
	}
}

func testInventoryStatus(inv *kkcorev1.Inventory) *capkkinfrav1beta1.InventoryCAPKKStatus {
	status, err := capkkinfrav1beta1.GetInventoryCAPKKStatus(inv)
	if err != nil {
		panic(err)
	}
	return status
}

func setTestInventoryStatus(inv *kkcorev1.Inventory, status *capkkinfrav1beta1.InventoryCAPKKStatus) {
	if err := capkkinfrav1beta1.SetInventoryCAPKKStatus(inv, status); err != nil {
		panic(err)
	}
}

func testPlaybookMetadata(pb *kkcorev1.Playbook) *capkkinfrav1beta1.PlaybookCAPKKMetadata {
	meta, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if err != nil {
		panic(err)
	}
	return meta
}

func reconcileExecutor(t *testing.T, c client.Client, pb *kkcorev1.Playbook) {
	t.Helper()
	r := &core.PlaybookReconciler{Client: c}
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pb)})
	require.NoError(t, err)
}
