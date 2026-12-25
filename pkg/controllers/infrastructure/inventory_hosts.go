/*
Copyright 2026 The KubeSphere Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/cluster-api/util/secret"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/core"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
	"github.com/kubesphere/kubekey/v4/pkg/variable"
)

// inventoryHostsEqual reports whether both host maps contain the same host
// names and semantically equal JSON values. Comparing runtime.RawExtension
// values with reflect.DeepEqual also compares raw JSON bytes, which change when
// the API server reorders object keys. The configuration is still unchanged,
// so treating those byte differences as a change would reset the Inventory and
// recreate the host-check Playbook indefinitely.
func inventoryHostsEqual(a, b kkcorev1.InventoryHost) bool {
	if len(a) != len(b) {
		return false
	}

	for name, aHost := range a {
		bHost, ok := b[name]
		if !ok || !rawExtensionEqual(aHost, bHost) {
			return false
		}
	}

	return true
}

func rawExtensionEqual(a, b runtime.RawExtension) bool {
	aValue, err := rawExtensionValue(a)
	if err != nil {
		return false
	}
	bValue, err := rawExtensionValue(b)
	if err != nil {
		return false
	}

	return reflect.DeepEqual(aValue, bValue)
}

func rawExtensionValue(ext runtime.RawExtension) (any, error) {
	raw := ext.Raw
	if len(raw) == 0 {
		if ext.Object == nil {
			return nil, nil
		}

		var err error
		if raw, err = json.Marshal(ext.Object); err != nil {
			return nil, err
		}
	}

	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}

	return value, nil
}

type hostTarget struct {
	address string
	port    int32
}

type inventoryHost struct {
	target        hostTarget
	input         converter.HostCheckDigestInput
	status        capkkinfrav1beta1.InventoryHostCheckStatus
	priorDigest   string
	recheck       bool
	passedRecheck bool
}

func inventoryConnectorOptions(inv *kkcorev1.Inventory, name string) (map[string]any, error) {
	var vars map[string]any
	extensions := []runtime.RawExtension{inv.Spec.Vars}
	for _, group := range slices.Sorted(maps.Keys(inv.Spec.Groups)) {
		g := inv.Spec.Groups[group]
		if slices.Contains(g.Hosts, name) {
			extensions = append(extensions, g.Vars)
		}
	}
	extensions = append(extensions, inv.Spec.Hosts[name])
	for _, ext := range extensions {
		value, err := rawExtensionValue(ext)
		if err != nil {
			return nil, errors.New("invalid Inventory variables")
		}
		m, _ := value.(map[string]any)
		vars = variable.CombineVariables(vars, m)
	}
	opts, ok := vars[_const.VariableConnector]
	if !ok {
		return nil, nil
	}
	conn, ok := opts.(map[string]any)
	if !ok {
		return nil, errors.New("connector must be an object")
	}
	return conn, nil
}

func inventorySecretRef(scope *clusterScope, name string, opts map[string]any) (*capkkinfrav1beta1.InventoryHostSecretRef, error) {
	// The KKCluster-to-Inventory converter writes mounted file paths, so the
	// reference itself normally comes from KKCluster's corresponding entry.
	for _, host := range scope.KKCluster.Spec.InventoryHosts {
		if host.Name == name && host.Connector.SecretRef != nil {
			return host.Connector.SecretRef, nil
		}
	}
	for _, key := range []string{"secretRef", "secret_ref"} {
		if value, exists := opts[key]; exists {
			var ref capkkinfrav1beta1.InventoryHostSecretRef
			data, err := json.Marshal(value)
			if err != nil || json.Unmarshal(data, &ref) != nil {
				return nil, errors.New("invalid connector Secret reference")
			}
			return &ref, nil
		}
	}
	if ssh, ok := scope.KKCluster.Annotations[capkkinfrav1beta1.KKClusterSSHPrivateKeyAnnotation]; ok {
		if ssh == "" {
			ssh = secret.Name(scope.Name, "ssh")
		}
		return &capkkinfrav1beta1.InventoryHostSecretRef{Name: ssh}, nil
	}
	return nil, nil
}

// hasInlineSSHCredential recognizes authentication the shared SSH connector can use directly.
func hasInlineSSHCredential(opts map[string]any) bool {
	for _, key := range []string{_const.VariableConnectorPassword, _const.VariableConnectorPrivateKey, _const.VariableConnectorPrivateKeyContent} {
		if value, ok := opts[key].(string); ok && value != "" {
			return true
		}
	}
	return false
}

func inventoryUsesSecret(scope *clusterScope, name string) bool {
	if name == secret.Name(scope.Name, secret.Kubeconfig) {
		return true
	}
	for host := range scope.Inventory.Spec.Hosts {
		opts, _ := inventoryConnectorOptions(scope.Inventory, host)
		ref, _ := inventorySecretRef(scope, host, opts)
		if ref != nil && ref.Name == name {
			return true
		}
	}
	return false
}

func readInventoryTarget(name string, opts map[string]any) (hostTarget, error) {
	addr, ok := opts["host"].(string)
	if opts["host"] != nil && !ok {
		return hostTarget{}, errors.New("connector.host must be a string")
	}
	// The SSH connector expects bracketed IPv6 literals when dialing.
	if strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]") && strings.Contains(addr, ":") {
		addr = addr[1 : len(addr)-1]
	}
	var port int32
	if opts["port"] != nil {
		if value, ok := opts["port"].(float64); ok && value != float64(int(value)) {
			return hostTarget{}, errors.New("invalid SSH port")
		}
		value, err := variable.IntVar(nil, opts, "port")
		if err != nil || *value < 0 || *value > 65535 {
			return hostTarget{}, errors.New("invalid SSH port")
		}
		port = int32(*value)
	}
	addr, port, err := converter.NormalizeHostTarget(name, addr, port)
	return hostTarget{addr, port}, err
}

func (r *InventoryReconciler) inventoryHostChecks(ctx context.Context, scope *clusterScope) (map[string]*inventoryHost, error) {
	inv := scope.Inventory
	if scope.inventoryStatus == nil {
		scope.inventoryStatus = &capkkinfrav1beta1.InventoryCAPKKStatus{}
	}
	prior := scope.inventoryStatus.Hosts
	scope.inventoryStatus.Hosts = make(map[string]capkkinfrav1beta1.InventoryHostCheckStatus, len(inv.Spec.Hosts))
	hosts := make(map[string]*inventoryHost, len(inv.Spec.Hosts))
	for name := range inv.Spec.Hosts {
		h := &inventoryHost{priorDigest: prior[name].ConfigDigest}
		hosts[name] = h
		opts, err := inventoryConnectorOptions(inv, name)
		if err == nil {
			h.target, err = readInventoryTarget(name, opts)
		}
		h.status.TargetAddress, h.status.EffectivePort = h.target.address, h.target.port
		if err != nil {
			h.fail("InvalidTarget", err.Error(), false)
			continue
		}
		if len(validation.IsDNS1123Subdomain(name)) != 0 || name == _const.VariableLocalHost ||
			name == _const.VariableGroupsAll || name == _const.VariableUnGrouped {
			h.fail("InvalidHostName", "Host name must identify a single remote Inventory host.", false)
			continue
		}
		groupHosts := kkcorev1.GetHostsFromGroup(inv, name, map[string]struct{}{}, map[string]struct{}{})
		if slices.ContainsFunc(groupHosts, func(host string) bool { return name != host }) {
			h.fail("InvalidHostName", "Host name overlaps an Inventory group containing other hosts.", false)
			continue
		}
		if typ := opts["type"]; typ != nil && typ != "" && typ != _const.DefaultSSHConnectorType {
			h.fail("InvalidConnector", "CAPKK host checks require an SSH connector.", false)
			continue
		}
		user, _ := opts["user"].(string)
		key, _ := opts[_const.VariableConnectorPrivateKey].(string)
		ref, err := inventorySecretRef(scope, name, opts)
		if err != nil {
			h.fail("InvalidCredentialReference", err.Error(), false)
			continue
		}
		h.input = converter.HostCheckDigestInput{
			HostName: name, Addr: h.target.address, Port: h.target.port,
			User: user, ConnectorType: _const.DefaultSSHConnectorType, ConnectorOptions: opts, PrivateKeyPath: key, SecretRef: ref,
		}
		if ref != nil {
			if ref.PrivateKeyKey == "" && ref.PasswordKey != "" && !hasInlineSSHCredential(opts) {
				h.fail("CredentialsUnavailable", "Use an SSH private key reference or an inline Inventory credential for this host.", false)
				continue
			}
			found := &corev1.Secret{}
			err := r.reader().Get(ctx, ctrlclient.ObjectKey{Namespace: inv.Namespace, Name: ref.Name}, found)
			switch {
			case apierrors.IsNotFound(err):
				h.fail("CredentialsUnavailable", "Referenced SSH Secret "+ref.Name+" does not exist.", false)
			case err != nil:
				return nil, errors.Wrapf(err, "get SSH Secret %q for host %q", ref.Name, name)
			default:
				h.input.SecretUID, h.input.SecretResourceVersion = found.UID, found.ResourceVersion
				if key := ref.PrivateKeyKey; key != "" && len(found.Data[key]) == 0 {
					h.fail("CredentialsUnavailable", "Referenced SSH Secret "+ref.Name+" is missing its private key.", false)
				}
			}
		}
		digest, err := converter.ComputeHostCheckDigest(h.input)
		if err != nil {
			return nil, errors.Wrapf(err, "compute check digest for host %q", name)
		}
		h.status.ConfigDigest = digest
		old := prior[name]
		if h.status.FailureReason == "" && old.ConfigDigest == digest && !old.IdentityMismatch {
			// Configuration errors are recomputed from current inputs.
			if old.CheckedAt != nil {
				h.status = old
			}
		}
	}
	markHostConflicts(scope, hosts)
	for name, host := range hosts {
		scope.inventoryStatus.Hosts[name] = host.status
	}
	return hosts, nil
}

func (h *inventoryHost) fail(reason, message string, mismatch bool) {
	h.status.Reachable, h.status.CheckedAt = false, nil
	h.status.FailureReason, h.status.FailureMessage, h.status.IdentityMismatch = reason, message, mismatch
}

func markHostConflicts(scope *clusterScope, hosts map[string]*inventoryHost) {
	targets := make(map[hostTarget][]string)
	names := make(map[string]int)
	for _, host := range scope.KKCluster.Spec.InventoryHosts {
		names[host.Name]++
	}
	for name, h := range hosts {
		if h.target.address != "" {
			targets[h.target] = append(targets[h.target], name)
		}
	}
	var bindings map[string]capkkinfrav1beta1.InventoryHostBinding
	if scope.inventorySpec != nil {
		bindings = scope.inventorySpec.Bindings
	}
	for name, b := range bindings {
		if !bindingOccupies(b) {
			continue
		}
		target := hostTarget{b.TargetAddress, b.EffectivePort}
		if target.address != "" && !slices.Contains(targets[target], name) {
			targets[target] = append(targets[target], name)
		}
	}
	for target, names := range targets {
		if len(names) < 2 {
			continue
		}
		slices.Sort(names)
		message := fmt.Sprintf("SSH target %s port %d is shared by %s.", target.address, target.port, strings.Join(names, ", "))
		for _, name := range names {
			if h := hosts[name]; h != nil {
				h.fail("DuplicateTarget", message, false)
			}
		}
	}
	for name, count := range names {
		if h := hosts[name]; h != nil && count > 1 {
			h.fail("DuplicateHostName", "Host name appears more than once in KKCluster's Inventory.", false)
		}
	}
	for name, b := range bindings {
		if !bindingOccupies(b) {
			continue
		}
		h := hosts[name]
		if h == nil {
			h = &inventoryHost{}
			hosts[name] = h
		}
		if h.target != (hostTarget{b.TargetAddress, b.EffectivePort}) || h.target.address == "" {
			h.fail("BoundHostChanged", "The occupied host was removed or its address or port changed.", true)
		}
	}
}

const (
	hostCheckAction       = "host-check"
	hostCheckGeneration   = "inventory.kubekey.kubesphere.io/check-generation"
	hostCheckDeadline     = core.HostCheckDeadline
	hostCheckNotSubmitted = "NotSubmitted"
	hostCheckMaxAttempts  = 3
)

type inventoryCheck struct {
	host       string
	bindingID  string
	digest     string
	generation int64
	attempt    int32
}

func (c inventoryCheck) operationID(inv *kkcorev1.Inventory) string {
	return inventoryID(string(inv.UID), c.host, c.bindingID, c.digest, fmt.Sprint(c.generation))
}

func (c inventoryCheck) name(inv *kkcorev1.Inventory) string {
	name := "host-check-" + c.operationID(inv)[:40]
	if c.attempt > 1 {
		return name + "-" + strconv.Itoa(int(c.attempt))
	}
	return name
}

func (c inventoryCheck) matches(inv *kkcorev1.Inventory, pb *kkcorev1.Playbook) bool {
	m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	ref := pb.Spec.InventoryRef
	return ownerref.HasControllerOwner(pb, inv) && kkcorev1.SourceOf(pb) == kkcorev1.SourceCapkk &&
		m != nil && m.OwnerKind == "Inventory" &&
		m.OwnerName == inv.Name && m.OwnerUID == inv.UID && m.Action == hostCheckAction &&
		m.Attempt == c.attempt && pb.Name == c.name(inv) && m.BindingID == c.bindingID && m.TargetHost == c.host &&
		m.InputDigest == c.digest && m.OperationID == c.operationID(inv) && m.StrictSingleTarget &&
		pb.Spec.Playbook == _const.CAPKKPlaybookHostCheck &&
		ref != nil && ref.Name == inv.Name && ref.Namespace == inv.Namespace && ref.UID == inv.UID
}

func checkAllowed(spec *capkkinfrav1beta1.InventoryCAPKKSpec, name string, h *inventoryHost) bool {
	if h.status.ConfigDigest == "" || h.status.IdentityMismatch || h.status.FailureReason != "" && h.status.CheckedAt == nil {
		return false
	}
	if spec == nil {
		return true
	}
	b := spec.Bindings[name]
	switch b.State {
	case capkkinfrav1beta1.InventoryHostBindingCleaning, capkkinfrav1beta1.InventoryHostBindingQuarantined:
		return false
	case capkkinfrav1beta1.InventoryHostBindingReclaiming:
		return h.recheck
	default:
		return b.HandoverAudit == nil
	}
}

func (r *InventoryReconciler) reconcileHostChecks(ctx context.Context, scope *clusterScope, hosts map[string]*inventoryHost, playbooks []kkcorev1.Playbook, stopped bool) ([]inventoryCheck, bool, error) {
	inv := scope.Inventory
	byName := make(map[string]*kkcorev1.Playbook, len(playbooks))
	for i := range playbooks {
		pb := &playbooks[i]
		byName[pb.Name] = pb
	}
	needed := make(map[string]bool)
	var checks []inventoryCheck
	waiting := false
	for _, name := range slices.Sorted(maps.Keys(hosts)) {
		h := hosts[name]
		if !checkAllowed(scope.inventorySpec, name, h) {
			continue
		}
		check := inventoryCheck{host: name, digest: h.status.ConfigDigest, generation: inv.Generation, attempt: 1}
		if h.recheck {
			check.bindingID = scope.inventorySpec.Bindings[name].BindingID
		} else if h.status.CheckedAt != nil {
			continue
		}
		pb := byName[check.name(inv)]
		for check.attempt < hostCheckMaxAttempts && pb != nil && check.matches(inv, pb) &&
			pb.Annotations[dispatchCancelledAnnotation] == hostCheckNotSubmitted {
			check.attempt++
			pb = byName[check.name(inv)]
		}
		// An unrelated binding or group update may advance Inventory generation.
		// Keep observing a consumed attempt if this host's inputs are unchanged.
		if pb == nil && h.priorDigest == check.digest {
			for i := range playbooks {
				candidate := &playbooks[i]
				meta, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(candidate)
				if err != nil || meta == nil || candidate.Annotations[dispatchCancelledAnnotation] == "Obsolete" ||
					candidate.Annotations[dispatchCancelledAnnotation] == hostCheckNotSubmitted {
					continue
				}
				generation, err := strconv.ParseInt(candidate.Annotations[hostCheckGeneration], 10, 64)
				previous := check
				previous.generation = generation
				previous.attempt = meta.Attempt
				if err == nil && generation < inv.Generation && previous.matches(inv, candidate) &&
					(pb == nil || generation > check.generation) {
					pb, check = candidate, previous
				}
			}
		}
		if pb != nil && !check.matches(inv, pb) {
			h.fail("HostCheckIdentityConflict", "The host check Playbook has a conflicting identity.", true)
			continue
		}
		if pb != nil {
			needed[pb.Name] = true
			if observeHostCheck(h, pb) {
				h.passedRecheck = h.recheck && h.status.Reachable
				continue
			}
		}
		if !stopped && pb == nil {
			checks = append(checks, check)
		}
		waiting = true
	}
	for i := range playbooks {
		pb := &playbooks[i]
		m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
		if !ownedInventoryCheck(pb, inv) {
			continue
		}
		// Observe in-flight results while paused. The expected operation is
		// retained until it finishes or its dispatch deadline expires.
		if h := hosts[m.TargetHost]; h != nil && h.status.ConfigDigest == m.InputDigest &&
			inv.DeletionTimestamp.IsZero() && pb.DeletionTimestamp.IsZero() {
			var b capkkinfrav1beta1.InventoryHostBinding
			if scope.inventorySpec != nil {
				b = scope.inventorySpec.Bindings[m.TargetHost]
			}
			if stopped || b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming && b.BindingID == m.BindingID {
				needed[pb.Name] = true
			}
		}
		busy, err := r.retireHostCheck(ctx, inv, pb, !needed[pb.Name] || !pb.DeletionTimestamp.IsZero() || !inv.DeletionTimestamp.IsZero())
		if err != nil {
			return nil, false, err
		}
		waiting = waiting || busy
	}
	for name, host := range hosts {
		scope.inventoryStatus.Hosts[name] = host.status
	}
	return checks, waiting, nil
}

func ownedInventoryCheck(pb *kkcorev1.Playbook, inv ctrlclient.Object) bool {
	m, _ := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	return ownerref.HasControllerOwner(pb, inv) && kkcorev1.SourceOf(pb) == kkcorev1.SourceCapkk &&
		m != nil && m.OwnerUID == inv.GetUID() &&
		m.OwnerKind == "Inventory" && m.OwnerName == inv.GetName() && m.Action == hostCheckAction &&
		pb.Spec.Playbook == _const.CAPKKPlaybookHostCheck && len(m.OperationID) == 64 &&
		(pb.Name == "host-check-"+m.OperationID[:40] && m.Attempt == 1 ||
			pb.Name == "host-check-"+m.OperationID[:40]+"-"+strconv.Itoa(int(m.Attempt)) && m.Attempt > 1)
}

func observeHostCheck(h *inventoryHost, pb *kkcorev1.Playbook) bool {
	meta, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if err != nil || meta == nil {
		return false
	}
	switch pb.Status.Phase {
	case kkcorev1.PlaybookPhaseSucceeded:
		if pb.Status.Statistics.Success < 1 || pb.Status.Statistics.Failed != 0 {
			h.fail("HostCheckFailed", "The check did not report a successful remote task.", false)
		} else if len(pb.Status.Result.Raw) > 0 && !hostCheckResultSucceeded(pb.Status.Result.Raw, meta.TargetHost) {
			h.fail("HostCheckFailed", "The host check reported the host offline. See Playbook "+pb.Name+".", false)
		} else {
			h.status.FailureReason, h.status.FailureMessage = "", ""
			h.status.Reachable = true
		}
	case kkcorev1.PlaybookPhaseFailed:
		h.fail("HostCheckFailed", "The host check failed. See Playbook "+pb.Name+".", pb.Status.FailureReason == "InvalidTarget")
	default:
		if pb.Annotations[dispatchCancelledAnnotation] == "" {
			return false
		}
		h.fail("HostCheckUnconfirmed", "The check did not submit a result before dispatch closed.", false)
	}
	h.status.CheckedAt = pb.CreationTimestamp.DeepCopy()
	if h.status.CheckedAt.IsZero() {
		now := metav1.Now()
		h.status.CheckedAt = &now
	}
	return true
}

func hostCheckResultSucceeded(raw []byte, target string) bool {
	var parsed struct {
		Hosts map[string]struct {
			Status string `json:"status"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false
	}
	entry, ok := parsed.Hosts[target]
	return ok && entry.Status == "success"
}

func (r *InventoryReconciler) retireHostCheck(ctx context.Context, inv *kkcorev1.Inventory, pb *kkcorev1.Playbook, obsolete bool) (bool, error) {
	expired := dispatchTimedOut(pb, time.Now(), hostCheckDeadline+inventoryPollInterval)
	if !obsolete && !expired && !terminalPlaybook(pb) {
		return true, nil
	}
	reason := "HostCheckUnconfirmed"
	if terminalPlaybook(pb) {
		reason = "Completed"
	} else if obsolete {
		reason = "Obsolete"
	}
	d := &ManagedDispatcher{Client: r.Client, APIReader: r.reader()}
	done, err := d.ReconcileManagedPlaybookCleanup(ctx, inv, pb, reason, obsolete || expired, nil, nil)
	return !done, err
}

func (r *InventoryReconciler) retireLegacyHostCheck(ctx context.Context, pb *kkcorev1.Playbook) (bool, error) {
	pods := &corev1.PodList{}
	if err := r.reader().List(ctx, pods, ctrlclient.InNamespace(pb.Namespace)); err != nil {
		return true, errors.Wrap(err, "list legacy host check Pods")
	}
	busy := false
	for i := range pods.Items {
		pod := &pods.Items[i]
		if ownerref.HasControllerOwner(pod, pb) {
			busy = true
			if err := r.deleteOwnedObject(ctx, pb, pod); err != nil {
				return true, err
			}
		}
	}
	if !busy && controllerutil.RemoveFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer) {
		return true, r.Update(ctx, pb)
	}
	return busy, nil
}

func (r *InventoryReconciler) dispatchHostCheck(ctx context.Context, scope *clusterScope, check inventoryCheck) error {
	inv, host, err := r.verifyHostCheck(ctx, scope, check)
	if err != nil || host == nil {
		return err
	}
	pb, err := newHostCheckPlaybook(ctx, scope, inv, check, host)
	if err != nil {
		return err
	}
	d := &ManagedDispatcher{Client: r.Client, APIReader: r.reader(), Config: executorpod.LoadExecutorPodConfig()}
	current := &kkcorev1.Playbook{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(pb), current); !apierrors.IsNotFound(err) {
		return err
	}
	if err := d.prepare(ctx, pb); err != nil {
		return err
	}
	_, host, err = r.verifyHostCheck(ctx, scope, check)
	if err != nil || host == nil {
		return errors.Join(err, d.revokePrepared(ctx, pb))
	}
	_, err = d.publish(ctx, inv, pb)
	return err
}

func (r *InventoryReconciler) verifyHostCheck(ctx context.Context, scope *clusterScope, check inventoryCheck) (*kkcorev1.Inventory, *inventoryHost, error) {
	inv := &kkcorev1.Inventory{}
	if err := r.reader().Get(ctx, ctrlclient.ObjectKeyFromObject(scope.Inventory), inv); err != nil {
		return nil, nil, ctrlclient.IgnoreNotFound(err)
	}
	if inv.UID != scope.Inventory.UID || inv.Generation != check.generation || !inv.DeletionTimestamp.IsZero() ||
		!controllerutil.ContainsFinalizer(inv, capkkinfrav1beta1.InventoryCAPKKFinalizer) {
		return nil, nil, nil
	}
	current, err := r.inventoryScope(ctx, inv)
	if err != nil || current == nil {
		return nil, nil, err
	}
	if current.Cluster.UID != scope.Cluster.UID || current.KKCluster.UID != scope.KKCluster.UID || current.isPaused() ||
		!current.Cluster.DeletionTimestamp.IsZero() || !current.KKCluster.DeletionTimestamp.IsZero() {
		return nil, nil, nil
	}
	hosts, err := r.inventoryHostChecks(ctx, current)
	if err != nil {
		return nil, nil, err
	}
	h := hosts[check.host]
	if h == nil || h.status.ConfigDigest != check.digest {
		return nil, nil, nil
	}
	if check.bindingID != "" {
		if current.inventorySpec == nil {
			return nil, nil, nil
		}
		b := current.inventorySpec.Bindings[check.host]
		h.recheck = b.BindingID == check.bindingID && b.State == capkkinfrav1beta1.InventoryHostBindingReclaiming &&
			cleanupVerified(b) && len(b.PendingRevocations) == 0
		if !h.recheck || !r.oldMachinesExited(ctx, current, b) {
			return nil, nil, nil
		}
		nodes, err := r.workloadNodeReader(ctx, current)
		if err != nil {
			return nil, nil, nil
		}
		if gone, _ := workloadNodeExited(ctx, nodes, b); !gone {
			return nil, nil, nil
		}
	}
	if !checkAllowed(current.inventorySpec, check.host, h) {
		return nil, nil, nil
	}

	return inv, h, nil
}

func newHostCheckPlaybook(ctx context.Context, scope *clusterScope, inv *kkcorev1.Inventory, check inventoryCheck, host *inventoryHost) (*kkcorev1.Playbook, error) {
	ref := host.input.SecretRef
	legacySSH := ref != nil && ref.PrivateKeyKey == "" && strings.HasPrefix(host.input.PrivateKeyPath, _const.CAPKKLegacySSHDir+"/")
	if legacySSH {
		copy := *ref
		copy.PrivateKeyKey = path.Base(host.input.PrivateKeyPath)
		ref = &copy
	}
	volumes, mounts := scope.getVolumeMounts(ctx, executionMounts{playbook: _const.CAPKKPlaybookHostCheck, ssh: ref, legacySSH: legacySSH})
	cfg := _const.LoadCAPKKRuntimeConfig()
	address := host.target.address
	if strings.Contains(address, ":") {
		address = "[" + address + "]"
	}
	conn := map[string]any{"type": _const.DefaultSSHConnectorType, "host": address, "port": host.target.port, "user": host.input.User}
	if host.input.User == "" {
		conn["user"] = _const.DefaultSSHUser
	}
	if ref != nil && ref.PrivateKeyKey != "" && !legacySSH {
		conn[_const.VariableConnectorPrivateKey] = converter.CAPKKHostSecretMountDir(ref.Name) + "/" + ref.PrivateKeyKey
	}
	config, err := json.Marshal(map[string]any{_const.Workdir: cfg.WorkDir, "node_name": check.host, "check_group": check.host, _const.VariableConnector: conn})
	if err != nil {
		return nil, err
	}
	pb := &kkcorev1.Playbook{
		ObjectMeta: metav1.ObjectMeta{
			Name: check.name(inv), Namespace: inv.Namespace,
			Annotations:     map[string]string{hostCheckGeneration: fmt.Sprint(check.generation)},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(inv, kkcorev1.SchemeGroupVersion.WithKind("Inventory"))},
		},
		Spec: kkcorev1.PlaybookSpec{
			Project: kkcorev1.PlaybookProject{Addr: cfg.ProjectDir}, Playbook: _const.CAPKKPlaybookHostCheck,
			InventoryRef: &corev1.ObjectReference{APIVersion: kkcorev1.SchemeGroupVersion.String(), Kind: "Inventory",
				Name: inv.Name, Namespace: inv.Namespace, UID: inv.UID},
			Config:  kkcorev1.Config{Spec: runtime.RawExtension{Raw: config}},
			Volumes: volumes, VolumeMounts: mounts, ServiceAccountName: check.name(inv),
		},
	}
	meta := &capkkinfrav1beta1.PlaybookCAPKKMetadata{
		OwnerKind: "Inventory", OwnerName: inv.Name, OwnerUID: inv.UID,
		Action: hostCheckAction, OperationID: check.operationID(inv), Attempt: check.attempt, BindingID: check.bindingID,
		TargetHost: check.host, InputDigest: check.digest, StrictSingleTarget: true,
	}
	return pb, setManagedMetadata(pb, meta)
}
