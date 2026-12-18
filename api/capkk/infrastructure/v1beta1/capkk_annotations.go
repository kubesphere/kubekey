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

package v1beta1

import (
	"encoding/json"

	"github.com/cockroachdb/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// InventoryCAPKKFinalizer keeps the Inventory available during CAPKK cleanup.
	InventoryCAPKKFinalizer = "capkk.kubekey.kubesphere.io/finalizer"

	// InventoryCAPKKSpecAnnotation stores durable CAPKK host allocations.
	InventoryCAPKKSpecAnnotation = "infrastructure.cluster.x-k8s.io/capkk-spec"
	// InventoryCAPKKStatusAnnotation stores CAPKK host observations.
	InventoryCAPKKStatusAnnotation = "infrastructure.cluster.x-k8s.io/capkk-status"
	// PlaybookCAPKKMetadataAnnotation associates a Playbook with a CAPKK operation.
	PlaybookCAPKKMetadataAnnotation = "infrastructure.cluster.x-k8s.io/capkk-playbook"

	LabelCAPKKOwnerKind  = "infrastructure.cluster.x-k8s.io/capkk-owner-kind"
	LabelCAPKKOwnerName  = "infrastructure.cluster.x-k8s.io/capkk-owner-name"
	LabelCAPKKAction     = "infrastructure.cluster.x-k8s.io/capkk-action"
	LabelCAPKKTargetHost = "infrastructure.cluster.x-k8s.io/capkk-target-host"
)

// InventoryCAPKKSpec contains durable host allocation records that survive clusterctl move.
type InventoryCAPKKSpec struct {
	ClusterUID types.UID `json:"clusterUID"`
	// Migration records the identity and scope of a controlled management cluster move.
	// +optional
	Migration *InventoryMigrationRecord `json:"migration,omitempty"`
	// Bindings are keyed by inventory hostname.
	// +optional
	Bindings map[string]InventoryHostBinding `json:"bindings,omitempty"`
}

// InventoryMigrationRecord identifies the original inventory and its authorized destination.
type InventoryMigrationRecord struct {
	MigrationID             string    `json:"migrationID"`
	SourceClusterUID        types.UID `json:"sourceClusterUID"`
	SourceKKClusterUID      types.UID `json:"sourceKKClusterUID"`
	SourceInventoryUID      types.UID `json:"sourceInventoryUID"`
	SourceNamespace         string    `json:"sourceNamespace"`
	TargetManagementCluster string    `json:"targetManagementCluster"`
	TargetNamespace         string    `json:"targetNamespace"`
	BindingDigest           string    `json:"bindingDigest"`
}

// InventoryHostBindingState is the current lifecycle state of a CAPKK host.
// +kubebuilder:validation:Enum=Available;Reserved;Provisioning;Ready;Cleaning;Reclaiming;Quarantined
type InventoryHostBindingState string

const (
	// InventoryHostBindingAvailable indicates that the host can be claimed once its current check passes.
	InventoryHostBindingAvailable InventoryHostBindingState = "Available"
	// InventoryHostBindingReserved indicates that the host is claimed and awaiting provisioning.
	InventoryHostBindingReserved InventoryHostBindingState = "Reserved"
	// InventoryHostBindingProvisioning indicates that a provision operation is in progress.
	InventoryHostBindingProvisioning InventoryHostBindingState = "Provisioning"
	// InventoryHostBindingReady indicates that the host was verified as provisioned.
	InventoryHostBindingReady InventoryHostBindingState = "Ready"
	// InventoryHostBindingCleaning indicates that a cleanup operation is in progress.
	InventoryHostBindingCleaning InventoryHostBindingState = "Cleaning"
	// InventoryHostBindingReclaiming indicates that cleanup was verified and retirement checks are pending.
	InventoryHostBindingReclaiming InventoryHostBindingState = "Reclaiming"
	// InventoryHostBindingQuarantined indicates that the host is excluded from allocation pending resolution.
	InventoryHostBindingQuarantined InventoryHostBindingState = "Quarantined"
)

// InventoryHostBinding records the exclusive claim on a host and any outstanding retirement obligations.
type InventoryHostBinding struct {
	BindingID          string                    `json:"bindingID,omitempty"`
	HostName           string                    `json:"hostName"`
	TargetAddress      string                    `json:"targetAddress"`
	EffectivePort      int32                     `json:"effectivePort"`
	MachineName        string                    `json:"machineName,omitempty"`
	MachineUID         types.UID                 `json:"machineUID,omitempty"`
	KKMachineName      string                    `json:"kkMachineName,omitempty"`
	KKMachineUID       types.UID                 `json:"kkMachineUID,omitempty"`
	Roles              []string                  `json:"roles,omitempty"`
	State              InventoryHostBindingState `json:"state"`
	ProviderID         string                    `json:"providerID,omitempty"`
	ObservedNodeName   string                    `json:"observedNodeName,omitempty"`
	ObservedNodeUID    types.UID                 `json:"observedNodeUID,omitempty"`
	ProvisionedAt      *metav1.Time              `json:"provisionedAt,omitempty"`
	CleanupEvidence    *HostCleanupEvidence      `json:"cleanupEvidence,omitempty"`
	Quarantine         *HostQuarantineRecord     `json:"quarantine,omitempty"`
	HandoverAudit      *HostHandoverAudit        `json:"handoverAudit,omitempty"`
	PendingRevocations []PendingRevocationRef    `json:"pendingRevocations,omitempty"`
	UpdatedAt          *metav1.Time              `json:"updatedAt,omitempty"`
}

// HostCleanupEvidence identifies the verified cleanup attempt for a binding.
type HostCleanupEvidence struct {
	BindingID    string      `json:"bindingID"`
	OperationID  string      `json:"operationID"`
	Attempt      int32       `json:"attempt"`
	PlaybookName string      `json:"playbookName,omitempty"`
	PlaybookUID  types.UID   `json:"playbookUID,omitempty"`
	VerifiedAt   metav1.Time `json:"verifiedAt"`
}

// HostQuarantineRecord records why a host is unavailable and which operation requires follow-up.
type HostQuarantineRecord struct {
	OperationID         string      `json:"operationID,omitempty"`
	Action              string      `json:"action,omitempty"`
	Attempt             int32       `json:"attempt,omitempty"`
	Reason              string      `json:"reason"`
	Message             string      `json:"message,omitempty"`
	QuarantinedAt       metav1.Time `json:"quarantinedAt"`
	VerificationPending bool        `json:"verificationPending,omitempty"`
}

// HostHandoverAudit identifies the operator and the independently retained record of a manual handover.
type HostHandoverAudit struct {
	OperationID  string      `json:"operationID,omitempty"`
	Actor        string      `json:"actor"`
	Reason       string      `json:"reason"`
	AuditRef     string      `json:"auditRef"`
	HandedOverAt metav1.Time `json:"handedOverAt"`
}

// PendingRevocationRef identifies a temporary authorization resource by operation, cluster, and UID.
// Cluster selects the management or workload cluster for the owning operation.
type PendingRevocationRef struct {
	OperationID string    `json:"operationID"`
	Attempt     int32     `json:"attempt"`
	PlaybookUID types.UID `json:"playbookUID"`
	Cluster     string    `json:"cluster"`
	APIVersion  string    `json:"apiVersion"`
	Kind        string    `json:"kind"`
	Namespace   string    `json:"namespace,omitempty"`
	Name        string    `json:"name"`
	UID         types.UID `json:"uid"`
}

// InventoryCAPKKStatus contains observations that CAPKK can rebuild from the current inventory.
type InventoryCAPKKStatus struct {
	ObservedGeneration int64                               `json:"observedGeneration,omitempty"`
	Hosts              map[string]InventoryHostCheckStatus `json:"hosts,omitempty"`
	CapacityShortage   []string                            `json:"capacityShortage,omitempty"`
	BlockedReason      string                              `json:"blockedReason,omitempty"`
}

// InventoryHostCheckStatus records observations for a host's current connection configuration.
type InventoryHostCheckStatus struct {
	TargetAddress    string       `json:"targetAddress,omitempty"`
	EffectivePort    int32        `json:"effectivePort,omitempty"`
	ConfigDigest     string       `json:"configDigest,omitempty"`
	Reachable        bool         `json:"reachable"`
	CheckedAt        *metav1.Time `json:"checkedAt,omitempty"`
	FailureReason    string       `json:"failureReason,omitempty"`
	FailureMessage   string       `json:"failureMessage,omitempty"`
	IdentityMismatch bool         `json:"identityMismatch,omitempty"`
}

// PlaybookCAPKKMetadata identifies the operation and target associated with a Playbook.
type PlaybookCAPKKMetadata struct {
	OwnerKind          string    `json:"ownerKind"`
	OwnerName          string    `json:"ownerName"`
	OwnerUID           types.UID `json:"ownerUID"`
	BindingID          string    `json:"bindingID,omitempty"`
	OperationID        string    `json:"operationID"`
	Action             string    `json:"action"`
	Attempt            int32     `json:"attempt"`
	InputDigest        string    `json:"inputDigest"`
	TargetHost         string    `json:"targetHost,omitempty"`
	StrictSingleTarget bool      `json:"strictSingleTarget,omitempty"`
	PlaybookUID        types.UID `json:"playbookUID,omitempty"`
}

// GetInventoryCAPKKSpec reads the CAPKK spec annotation, returning nil if absent.
func GetInventoryCAPKKSpec(inv metav1.Object) (*InventoryCAPKKSpec, error) {
	return getCAPKKAnnotation[InventoryCAPKKSpec](inv, InventoryCAPKKSpecAnnotation)
}

// SetInventoryCAPKKSpec stores the CAPKK spec annotation. A nil spec removes it.
func SetInventoryCAPKKSpec(inv metav1.Object, spec *InventoryCAPKKSpec) error {
	return setCAPKKAnnotation(inv, InventoryCAPKKSpecAnnotation, spec)
}

// GetInventoryCAPKKStatus reads the CAPKK status annotation, returning nil if absent.
func GetInventoryCAPKKStatus(inv metav1.Object) (*InventoryCAPKKStatus, error) {
	return getCAPKKAnnotation[InventoryCAPKKStatus](inv, InventoryCAPKKStatusAnnotation)
}

// SetInventoryCAPKKStatus stores the CAPKK status annotation. A nil status removes it.
func SetInventoryCAPKKStatus(inv metav1.Object, status *InventoryCAPKKStatus) error {
	return setCAPKKAnnotation(inv, InventoryCAPKKStatusAnnotation, status)
}

// GetPlaybookCAPKKMetadata reads the CAPKK Playbook annotation, returning nil if absent.
func GetPlaybookCAPKKMetadata(pb metav1.Object) (*PlaybookCAPKKMetadata, error) {
	return getCAPKKAnnotation[PlaybookCAPKKMetadata](pb, PlaybookCAPKKMetadataAnnotation)
}

// SetPlaybookCAPKKMetadata stores the CAPKK Playbook annotation. Nil metadata removes it.
func SetPlaybookCAPKKMetadata(pb metav1.Object, meta *PlaybookCAPKKMetadata) error {
	return setCAPKKAnnotation(pb, PlaybookCAPKKMetadataAnnotation, meta)
}

func getCAPKKAnnotation[T any](obj metav1.Object, key string) (*T, error) {
	if obj == nil {
		return nil, errors.Errorf("cannot read annotation %q on a nil object", key)
	}
	raw := obj.GetAnnotations()[key]
	if raw == "" {
		return nil, nil
	}
	var value *T
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, errors.Wrapf(err, "decode annotation %q", key)
	}

	return value, nil
}

func setCAPKKAnnotation[T any](obj metav1.Object, key string, value *T) error {
	if obj == nil {
		return errors.Errorf("cannot update annotation %q on a nil object", key)
	}
	annotations := obj.GetAnnotations()
	if value == nil {
		if _, ok := annotations[key]; ok {
			delete(annotations, key)
			obj.SetAnnotations(annotations)
		}
		return nil
	}

	raw, err := json.Marshal(value)
	if err != nil {
		return errors.Wrapf(err, "encode annotation %q", key)
	}
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[key] = string(raw)
	obj.SetAnnotations(annotations)

	return nil
}
