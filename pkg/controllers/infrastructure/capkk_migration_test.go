package infrastructure

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/stretchr/testify/require"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apixv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"sigs.k8s.io/controller-runtime/pkg/webhook/conversion"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

func TestCAPKKConversionScheme(t *testing.T) {
	mgrRegistry := conversion.NewRegistry()
	handler := conversion.NewWebhookHandler(_const.Scheme, mgrRegistry)
	for _, obj := range []client.Object{
		&capkkinfrav1beta1.KKCluster{}, &capkkinfrav1beta1.KKMachine{}, &capkkinfrav1beta1.KKMachineTemplate{},
	} {
		convertible, err := conversion.IsConvertible(_const.Scheme, obj)
		require.NoError(t, err)
		require.True(t, convertible, "%T", obj)
		kinds, _, err := _const.Scheme.ObjectKinds(obj)
		require.NoError(t, err)
		require.Len(t, kinds, 1)
		gvk := kinds[0]
		obj.GetObjectKind().SetGroupVersionKind(gvk)
		obj.SetName("object")
		raw, err := json.Marshal(obj)
		require.NoError(t, err)
		target := gvk.Group + "/v1beta2"
		review := apixv1.ConversionReview{
			TypeMeta: metav1.TypeMeta{APIVersion: apixv1.SchemeGroupVersion.String(), Kind: "ConversionReview"},
			Request:  &apixv1.ConversionRequest{UID: "review", DesiredAPIVersion: target, Objects: []runtime.RawExtension{{Raw: raw}}},
		}
		body, err := json.Marshal(review)
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, "/convert", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var converted apixv1.ConversionReview
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &converted))
		require.NotNil(t, converted.Response)
		require.Equal(t, metav1.StatusSuccess, converted.Response.Result.Status, converted.Response.Result.Message)
		require.Len(t, converted.Response.ConvertedObjects, 1)
		var meta metav1.TypeMeta
		require.NoError(t, json.Unmarshal(converted.Response.ConvertedObjects[0].Raw, &meta))
		require.Equal(t, target, meta.APIVersion)
		require.Equal(t, gvk.Kind, meta.Kind)
	}
}

func TestCAPKKBlockMove(t *testing.T) {
	cluster, kk, machine, kkm := clusterFixture("freeze")
	inv := clusterInventory(cluster, kk)
	kk.Status.ControlPlaneInitialized = true
	now := metav1.Now()
	revocations := []capkkinfrav1beta1.PendingRevocationRef{{UID: "role-uid"}}
	setTestInventorySpec(inv, &capkkinfrav1beta1.InventoryCAPKKSpec{
		ClusterUID: cluster.UID,
		Bindings: map[string]capkkinfrav1beta1.InventoryHostBinding{
			"host": {HostName: "host", State: capkkinfrav1beta1.InventoryHostBindingProvisioning, PendingRevocations: revocations},
		},
	})
	kkm.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{Phase: phaseUnconfirmed}
	kk.Status.Components = map[string]capkkinfrav1beta1.ComponentOperationStatus{
		"cni": {Phase: "Unconfirmed", PendingRevocations: revocations},
	}
	pb := &kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: inv.Namespace, Name: "host-check", UID: "check-uid",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(inv, kkcorev1.SchemeGroupVersion.WithKind("Inventory"))},
			Finalizers:      []string{kkcorev1.PlaybookCompletedFinalizer},
		}, Spec: kkcorev1.PlaybookSpec{Playbook: _const.CAPKKPlaybookHostCheck},
		Status: kkcorev1.PlaybookStatus{Phase: kkcorev1.PlaybookPhaseRunning},
	}
	require.NoError(t, capkkinfrav1beta1.SetPlaybookCAPKKMetadata(pb, &capkkinfrav1beta1.PlaybookCAPKKMetadata{OwnerUID: inv.UID}))
	pb.Spec.Project.Addr = _const.CAPKKProjectdir
	c := clusterTestClient(clusterTestScheme(t), cluster, kk, machine, kkm, inv, pb).Build()
	r := &KKClusterReconciler{Client: c}
	scope := &clusterScope{Request: ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cluster)}, Cluster: cluster, KKCluster: kk, Inventory: inv}
	require.NoError(t, r.syncClusterMove(t.Context(), scope))
	require.Contains(t, kk.Annotations, blockMoveAnnotation)
	require.True(t, conditions.IsFalse(kk, moveReadyCondition))
	require.Equal(t, moveBlockedReason, conditions.GetReason(kk, moveReadyCondition))
	for _, resource := range []string{"KKMachine/" + kkm.Name, "component cni", "host host", "Playbook/host-check"} {
		require.Contains(t, conditions.GetMessage(kk, moveReadyCondition), resource)
	}

	syncMachineMove(&machineScope{inventory: inv, binding: testInventorySpec(inv).Bindings["host"]}, kkm)
	require.Contains(t, kkm.Annotations, blockMoveAnnotation)
	for _, state := range []capkkinfrav1beta1.InventoryHostBindingState{
		capkkinfrav1beta1.InventoryHostBindingReserved, capkkinfrav1beta1.InventoryHostBindingProvisioning, "Deleting",
		capkkinfrav1beta1.InventoryHostBindingCleaning, capkkinfrav1beta1.InventoryHostBindingReclaiming,
	} {
		require.True(t, bindingBlocksMove(capkkinfrav1beta1.InventoryHostBinding{State: state}), "%s", state)
	}
	require.True(t, bindingBlocksMove(capkkinfrav1beta1.InventoryHostBinding{
		State: capkkinfrav1beta1.InventoryHostBindingQuarantined, Quarantine: &capkkinfrav1beta1.HostQuarantineRecord{VerificationPending: true},
	}))
	require.False(t, bindingBlocksMove(capkkinfrav1beta1.InventoryHostBinding{
		State: capkkinfrav1beta1.InventoryHostBindingQuarantined, Quarantine: &capkkinfrav1beta1.HostQuarantineRecord{Reason: "VerifiedConflict"},
	}))

	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(kkm), kkm))
	kkm.Spec.Operation.Phase = phaseVerified
	kkm.Spec.Operation.LastVerifiedAt = &now
	require.NoError(t, c.Update(t.Context(), kkm))
	kk.Status.Components["cni"] = capkkinfrav1beta1.ComponentOperationStatus{Phase: "Succeeded", LastVerifiedAt: &now, PendingRevocations: revocations}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(pb), pb))
	setAnnotation(pb, dispatchCancelledAnnotation, "Completed")
	require.NoError(t, c.Update(t.Context(), pb))
	{
		state := testInventorySpec(inv)
		state.Bindings["host"] = capkkinfrav1beta1.InventoryHostBinding{State: capkkinfrav1beta1.InventoryHostBindingReady, PendingRevocations: revocations}
		setTestInventorySpec(inv, state)
	}
	require.NoError(t, r.syncClusterMove(t.Context(), scope))
	require.Contains(t, conditions.GetMessage(kk, moveReadyCondition), "component cni")
	require.Contains(t, conditions.GetMessage(kk, moveReadyCondition), "host host")
	require.Contains(t, conditions.GetMessage(kk, moveReadyCondition), "Playbook/host-check", "closed dispatch still has resources to retire")

	pb.Finalizers = nil
	require.NoError(t, c.Update(t.Context(), pb))
	op := kk.Status.Components["cni"]
	op.PendingRevocations = nil
	kk.Status.Components["cni"] = op
	{
		state := testInventorySpec(inv)
		state.Bindings["host"] = capkkinfrav1beta1.InventoryHostBinding{State: capkkinfrav1beta1.InventoryHostBindingReady}
		setTestInventorySpec(inv, state)
	}
	require.NoError(t, r.syncClusterMove(t.Context(), scope))
	syncMachineMove(&machineScope{inventory: inv, binding: testInventorySpec(inv).Bindings["host"]}, kkm)
	require.NotContains(t, kk.Annotations, blockMoveAnnotation)
	require.NotContains(t, kkm.Annotations, blockMoveAnnotation)
	require.True(t, conditions.IsTrue(kk, moveReadyCondition))
}

func migrationFixture(t *testing.T, ssh bool) (*clusterv1.Cluster, *capkkinfrav1beta1.KKCluster, *clusterv1.Machine,
	*capkkinfrav1beta1.KKMachine, *kkcorev1.Inventory, migrationGrant) {
	t.Helper()
	cluster, kk, machine, kkm := clusterFixture("target")
	connector := capkkinfrav1beta1.InventoryHostConnector{Type: "ssh", Host: "192.0.2.12", Port: 2222}
	if ssh {
		connector.SecretRef = &capkkinfrav1beta1.InventoryHostSecretRef{Name: "ssh", PrivateKeyKey: "key"}
	}
	kk.Spec.InventoryHosts = []capkkinfrav1beta1.InventoryHost{{Name: "host", Connector: connector}}
	kkm.Spec.ProviderID = _const.Host2ProviderID(cluster.Name, "host")
	kkm.Annotations = map[string]string{
		kkclusterIdentityAnnotation: "source-kkcluster", inventoryIdentityAnnotation: "source-inventory",
	}
	kkm.Spec.CleanupInfo = &capkkinfrav1beta1.KKMachineCleanupInfo{
		ClusterName: cluster.Name, ClusterUID: "source-cluster", HostName: "host", ProviderID: *kkm.Spec.ProviderID,
	}
	now := metav1.Now()
	kkm.Spec.Operation = &capkkinfrav1beta1.KKMachineOperationRecord{
		BindingID: "binding", OperationID: "completed", Action: capkkinfrav1beta1.KKMachineOperationActionProvision,
		InputDigest: "source-input", Phase: phaseVerified, Attempt: 1, LastVerifiedAt: &now,
		PlaybookUID: "source-playbook", PlaybookName: "source-provision",
	}
	inv := clusterInventory(cluster, kk)
	inv.Status = kkcorev1.InventoryStatus{}
	var err error
	inv.Spec.Hosts, err = converter.ConvertKKClusterToInventoryHost(kk)
	require.NoError(t, err)
	binding := capkkinfrav1beta1.InventoryHostBinding{
		BindingID: "binding", HostName: "host", TargetAddress: "192.0.2.12", EffectivePort: 2222, ProviderID: *kkm.Spec.ProviderID,
		Roles: []string{"worker"}, State: capkkinfrav1beta1.InventoryHostBindingReady, ProvisionedAt: &now,
		MachineName: machine.Name, MachineUID: "source-machine", KKMachineName: kkm.Name, KKMachineUID: "source-kkmachine",
	}
	bindings := map[string]capkkinfrav1beta1.InventoryHostBinding{"host": binding}
	digest, err := operationDigest(bindings)
	require.NoError(t, err)
	record := capkkinfrav1beta1.InventoryMigrationRecord{
		MigrationID: "move", SourceClusterUID: "source-cluster", SourceKKClusterUID: "source-kkcluster",
		SourceInventoryUID: "source-inventory", SourceNamespace: "source", TargetNamespace: inv.Namespace,
		TargetManagementCluster: "destination", BindingDigest: digest,
	}
	setTestInventorySpec(inv, &capkkinfrav1beta1.InventoryCAPKKSpec{ClusterUID: record.SourceClusterUID, Migration: &record, Bindings: bindings})
	grant := migrationGrant{inventoryMigrationScope: inventoryMigrationScope{
		Username: "mover", UID: "mover-uid", Group: "migration", InventoryName: inv.Name, TargetKKCluster: kk.Name,
		TargetKKClusterUID: kk.UID, TargetClusterUID: cluster.UID, Record: record,
	}, TargetClusterName: cluster.Name, Bindings: testInventorySpec(inv.DeepCopy()).Bindings}
	return cluster, kk, machine, kkm, inv, grant
}

func TestCAPKKMigrationRebuildAndCredentialStaging(t *testing.T) {
	inventoryExecutorConfig(t)
	cluster, kk, machine, kkm, inv, grant := migrationFixture(t, true)
	// A signed claim with a conflicting connector port remains quarantined,
	// while the unrelated verified delivery can recover.
	kk.Spec.InventoryHosts = append(kk.Spec.InventoryHosts, capkkinfrav1beta1.InventoryHost{
		Name: "conflict", Connector: capkkinfrav1beta1.InventoryHostConnector{Type: "ssh", Host: "192.0.2.30", Port: 22},
	})
	var err error
	inv.Spec.Hosts, err = converter.ConvertKKClusterToInventoryHost(kk)
	require.NoError(t, err)
	{
		state := testInventorySpec(inv)
		state.Bindings["conflict"] = capkkinfrav1beta1.InventoryHostBinding{
			BindingID: "conflicting-binding", HostName: "conflict", TargetAddress: "192.0.2.30", EffectivePort: 2222, State: capkkinfrav1beta1.InventoryHostBindingReady,
		}
		setTestInventorySpec(inv, state)
	}
	grant.Record.BindingDigest, err = operationDigest(testInventorySpec(inv).Bindings)
	require.NoError(t, err)
	{
		state := testInventorySpec(inv)
		state.Migration = &grant.Record
		setTestInventorySpec(inv, state)
	}
	grant.Bindings = testInventorySpec(inv.DeepCopy()).Bindings
	historical := &kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{
			Name: kkm.Spec.Operation.PlaybookName, Namespace: inv.Namespace, UID: "target-history",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(kkm, capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKMachine"))},
		},
	}
	kkcorev1.SetSource(historical, kkcorev1.SourceCapkk)
	require.NoError(t, capkkinfrav1beta1.SetPlaybookCAPKKMetadata(historical, &capkkinfrav1beta1.PlaybookCAPKKMetadata{
		OwnerKind: "KKMachine", OwnerName: kkm.Name, OwnerUID: "source-kkmachine",
	}))
	c := clusterTestClient(clusterTestScheme(t), cluster, kk, machine, kkm, inv, historical).Build()
	ctx := t.Context()
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(inv)}
	kreq := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(kkm)}
	coreController := &core.PlaybookReconciler{Client: c}
	_, err = coreController.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(historical)})
	require.NoError(t, err)
	var pods corev1.PodList
	require.NoError(t, c.List(ctx, &pods))
	require.Empty(t, pods.Items)
	r := &InventoryReconciler{Client: c}
	_, err = r.Reconcile(ctx, req)
	require.ErrorContains(t, err, "without a verified migration grant")
	// The same UID mismatch also fails with no migration marker at all.
	current := &kkcorev1.Inventory{}
	require.NoError(t, c.Get(ctx, req.NamespacedName, current))
	{
		state := testInventorySpec(current)
		state.Migration = nil
		setTestInventorySpec(current, state)
	}
	require.NoError(t, c.Update(ctx, current))
	_, err = r.Reconcile(ctx, req)
	require.ErrorContains(t, err, "ownership no longer matches")
	scope := &clusterScope{Cluster: cluster, KKCluster: kk, Inventory: current}
	requests := inventoryMachines{requests: []inventoryMachine{{machine: machine, infra: kkm}}}
	rejectStaleMigrationClaims(scope, &requests)
	require.True(t, requests.unverified)
	require.Empty(t, requests.requests)
	require.NoError(t, c.Get(ctx, req.NamespacedName, current))
	{
		state := testInventorySpec(current)
		state.Migration = &grant.Record
		setTestInventorySpec(current, state)
	}
	require.NoError(t, c.Update(ctx, current))
	r.migrations = []migrationGrant{grant}

	reconcile := func(times int) {
		t.Helper()
		for range times {
			_, err := r.Reconcile(ctx, req)
			require.NoError(t, err)
		}
		require.NoError(t, c.Get(ctx, req.NamespacedName, current))
		require.NoError(t, c.Get(ctx, kreq.NamespacedName, kkm))
	}
	reconcile(3)
	require.True(t, migrationMapped(current))
	require.Contains(t, current.Annotations, blockMoveAnnotation)
	require.Equal(t, cluster.UID, testInventorySpec(current).ClusterUID)
	binding := testInventorySpec(current).Bindings["host"]
	require.Equal(t, machine.UID, binding.MachineUID)
	require.Equal(t, kkm.UID, binding.KKMachineUID)
	require.Equal(t, "binding", binding.BindingID)
	require.Equal(t, "192.0.2.12", binding.TargetAddress)
	require.Equal(t, int32(2222), binding.EffectivePort)
	require.Equal(t, binding.ProviderID, *kkm.Spec.ProviderID)
	require.Equal(t, cluster.UID, kkm.Spec.CleanupInfo.ClusterUID)
	require.Equal(t, string(inv.UID), kkm.Annotations[inventoryIdentityAnnotation])
	require.Equal(t, []string{"host"}, current.Spec.Groups[getWorkerGroupName()].Hosts)
	require.Equal(t, capkkinfrav1beta1.InventoryHostBindingQuarantined, testInventorySpec(current).Bindings["conflict"].State)
	require.True(t, delivered(kkm))
	require.False(t, kkm.Status.Ready)
	require.Equal(t, "CredentialsUnavailable", testInventoryStatus(current).Hosts["host"].FailureReason)
	require.Len(t, inventoryPlaybooks(t, c, inv.Namespace), 1, "missing Secret never falls back to the default key")

	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "ssh", Namespace: inv.Namespace}, Data: map[string][]byte{"wrong": []byte("placeholder")}}
	require.NoError(t, c.Create(ctx, sec))
	reconcile(1)
	require.Equal(t, "CredentialsUnavailable", testInventoryStatus(current).Hosts["host"].FailureReason)
	require.Len(t, inventoryPlaybooks(t, c, inv.Namespace), 1)
	sec.Data["key"] = []byte("staged")
	require.NoError(t, c.Update(ctx, sec))
	reconcile(2)
	pbs := inventoryPlaybooks(t, c, inv.Namespace)
	var count int
	for i := range pbs {
		pb := &pbs[i]
		switch pb.Name {
		case historical.Name:
			require.Empty(t, pb.Status.Phase)
			require.Empty(t, pb.Status.Phase)
		default:
			count++
			require.Equal(t, hostCheckAction, testPlaybookMetadata(pb).Action)
			require.Equal(t, inv.UID, testPlaybookMetadata(pb).OwnerUID)
			finishHostCheck(t, c, pb)
		}
	}
	require.Equal(t, 1, count, "only the fresh host check is dispatched")
	reconcile(8)
	require.True(t, migrationComplete(current))
	require.True(t, testInventoryStatus(current).Hosts["host"].Reachable)
	require.True(t, delivered(kkm))
	require.True(t, kkm.Status.Ready)
	require.Equal(t, "source-provision", kkm.Spec.Operation.PlaybookName)
	machineController := &KKMachineReconciler{Client: c}
	for range 2 {
		_, err := machineController.Reconcile(ctx, kreq)
		require.NoError(t, err)
	}
	require.NoError(t, c.Get(ctx, kreq.NamespacedName, kkm))
	require.True(t, kkm.Status.Ready)
	require.Len(t, inventoryPlaybooks(t, c, inv.Namespace), 2)
}

func TestCAPKKMigrationAdmissionRetry(t *testing.T) {
	cluster, kk, _, _, inv, grant := migrationFixture(t, false)
	t.Setenv("CAPKK_INVENTORY_MIGRATION_SCOPES", "")
	t.Run("scope decoding", func(t *testing.T) {
		config, err := json.Marshal([]migrationGrant{grant})
		require.NoError(t, err)
		t.Setenv("CAPKK_INVENTORY_MIGRATION_SCOPES", string(config))
		grants, err := migrationGrants()
		require.NoError(t, err)
		require.Len(t, grants, 1)
		require.Equal(t, grant.Username, grants[0].Username)
		require.Equal(t, grant.TargetClusterUID, grants[0].TargetClusterUID)
	})
	user := authv1.UserInfo{Username: grant.Username, UID: grant.UID, Groups: []string{grant.Group}}
	scheme := clusterTestScheme(t)
	c := clusterTestClient(scheme, cluster, kk).Build()
	w := &capkkMigrationWebhook{CAPKKValidatingWebhook: CAPKKValidatingWebhook{reader: c}, grants: []migrationGrant{grant}}
	handler := admission.WithValidator(scheme, migrationInventoryValidator{w}).Handler

	admit(t, handler, user, "", nil, inv, true)
	admit(t, handler, authv1.UserInfo{Username: user.Username}, "", nil, inv, false)
	for _, phase := range []capkkinfrav1beta1.InventoryHostBindingState{capkkinfrav1beta1.InventoryHostBindingQuarantined, capkkinfrav1beta1.InventoryHostBindingReclaiming} {
		old := inv.DeepCopy()
		b := testInventorySpec(old).Bindings["host"]
		b.State, b.TargetAddress = phase, ""
		b.Quarantine = &capkkinfrav1beta1.HostQuarantineRecord{Reason: "NewEvidence", VerificationPending: true}
		b.CleanupEvidence = &capkkinfrav1beta1.HostCleanupEvidence{OperationID: "newer-cleanup"}
		{
			state := testInventorySpec(old)
			state.Bindings["host"] = b
			setTestInventorySpec(old, state)
		}
		next := old.DeepCopy()
		b.TargetAddress = testInventorySpec(inv).Bindings["host"].TargetAddress
		{
			state := testInventorySpec(next)
			state.Bindings["host"] = b
			setTestInventorySpec(next, state)
		}
		admit(t, handler, user, "", old, next, true)
		admit(t, handler, user, "", next, next, true)
		admit(t, handler, user, "", next, inv, false)
		foreign := old.DeepCopy()
		foreign.OwnerReferences[0].UID = "different-owner"
		admit(t, handler, user, "", foreign, next, false)
		conflict := next.DeepCopy()
		b.EffectivePort++
		{
			state := testInventorySpec(conflict)
			state.Bindings["host"] = b
			setTestInventorySpec(conflict, state)
		}
		admit(t, handler, user, "", next, conflict, false)
		conflict = next.DeepCopy()
		{
			state := testInventorySpec(conflict)
			state.Bindings["another"] = b
			setTestInventorySpec(conflict, state)
		}
		admit(t, handler, user, "", next, conflict, false)
	}
	w.grants[0].ExpiresAt = ptr.To(metav1.NewTime(time.Now().Add(-time.Hour)))
	admit(t, handler, user, "", nil, inv, false)
	w.grants[0] = grant
	w.grants[0].Revoked = true
	admit(t, handler, user, "", nil, inv, false)
	w.grants[0] = grant
	receipt := grant.receipt()
	receipt.Data = map[string][]byte{"inventoryUID": []byte(inv.UID)}
	require.NoError(t, c.Create(t.Context(), receipt))
	admit(t, handler, user, "", inv, inv, false)
	admit(t, handler, user, "", nil, inv, false)
}
