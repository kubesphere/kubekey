/*
Copyright 2024 The KubeSphere Authors.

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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
)

const (
	// KKClusterFinalizer allows ReconcileKKCluster to clean up KK resources associated with KKCluster before
	// removing it from the API server.
	KKClusterFinalizer = "kkcluster.infrastructure.cluster.x-k8s.io"

	// KKClusterSSHPrivateKeyAnnotation is the annotation for the secret used for SSH authentication. It contains the SSH private key
	// and will be mounted in the executor pod.
	KKClusterSSHPrivateKeyAnnotation = "kkcluster.infrastructure.cluster.x-k8s.io/ssh-auth"
)

const (
	// KKClusterNodeReachedCondition represents the condition type indicating whether the hosts
	// defined in the inventory are reachable.
	KKClusterNodeReachedCondition clusterv1beta1.ConditionType = "NodeReached"
	// KKClusterNodeReachedConditionReasonWaiting indicates that the node reachability check is pending.
	// This check is triggered when the corresponding inventory host's configuration changes.
	KKClusterNodeReachedConditionReasonWaiting = "waiting for node status check"
	// KKClusterNodeReachedConditionReasonUnreached indicates that the node reachability check has failed.
	// This means the node is currently offline or inaccessible.
	KKClusterNodeReachedConditionReasonUnreached = "node is unreachable"

	// KKClusterKKMachineConditionReady represents the condition type indicating whether the associated inventory
	// has been successfully marked as ready.
	KKClusterKKMachineConditionReady clusterv1beta1.ConditionType = "KKClusterMachineReady"
	// KKClusterKKMachineConditionReadyReasonWaiting indicates that the associated inventory is still being synchronized.
	KKClusterKKMachineConditionReadyReasonWaiting = "waiting for kkmachine sync"
	// KKMachineKKMachineConditionReasonSyncing indicates that the associated inventory has been successfully synchronized.
	KKMachineKKMachineConditionReasonSyncing = "syncing for kkmachine"
	// KKMachineKKMachineConditionReasonFailed indicates that the associated inventory synchronization process has failed.
	KKMachineKKMachineConditionReasonFailed = "kkmachine run failed"
)

const (
	// KKClusterPausedCondition reports whether cluster reconciliation is paused.
	KKClusterPausedCondition clusterv1beta1.ConditionType = "Paused"
	// KKClusterReadyCondition reports the current health of the cluster infrastructure.
	KKClusterReadyCondition clusterv1beta1.ConditionType = clusterv1beta1.ReadyCondition
	// KKClusterComponentsReadyCondition reports whether the requested cluster components are ready.
	KKClusterComponentsReadyCondition clusterv1beta1.ConditionType = "ClusterComponentsReady"

	// KKClusterPausedReason indicates that a pause was requested for the cluster.
	KKClusterPausedReason = "Paused"
	// KKClusterWaitingForControlPlaneEndpointReason indicates that the cluster lacks a valid API endpoint.
	KKClusterWaitingForControlPlaneEndpointReason = "WaitingForControlPlaneEndpoint"
	// KKClusterInsufficientCapacityReason indicates that there are too few eligible hosts for machine requests.
	KKClusterInsufficientCapacityReason = "InsufficientCapacity"
	// KKClusterHostCheckFailedReason indicates that a required host check failed.
	KKClusterHostCheckFailedReason = "HostCheckFailed"
	// KKClusterComponentsFailedReason indicates that a component operation failed.
	KKClusterComponentsFailedReason = "ClusterComponentsFailed"
	// KKClusterMigrationBlockedReason indicates that prerequisites for a management cluster move are unmet.
	KKClusterMigrationBlockedReason = "MigrationBlocked"
)

type KKClusterFailedReason string

const (
	// KKClusterFailedReasonUnknown like cannot get resource from kubernetes.
	KKClusterFailedUnknown KKClusterFailedReason = "unknown"
	// KKClusterFailedReasonInvalidHosts like hosts defined in kkcluster is invalid.
	KKClusterFailedInvalidHosts KKClusterFailedReason = "hosts defined in kkcluster is invalid."
	// KKClusterFailedReasonSyncInventory like failed to sync inventory.
	KKClusterFailedSyncInventory KKClusterFailedReason = "failed to sync inventory"
	// KKClusterFailedReasonSyncCPKKMachine like failed to sync control_plane kkmachine.
	KKClusterFailedSyncCPKKMachine KKClusterFailedReason = "sync control_plane kkmachine failed."
	// KKClusterFailedReasonSyncWorkerKKMachine like failed to sync worker kkmachine.
	KKClusterFailedSyncWorkerKKMachine KKClusterFailedReason = "sync worker kkmachine failed."
)

// ControlPlaneEndpointType defines the type of control plane endpoint used for communication with the cluster.
type ControlPlaneEndpointType string

const (
	// ControlPlaneEndpointTypeDNS indicates the control plane endpoint is a globally resolvable DNS entry.
	// ensuring that the configuration always points to the control plane nodes.
	ControlPlaneEndpointTypeDNS ControlPlaneEndpointType = "dns"
	// ControlPlaneEndpointTypeVIP(DEFAULT) indicates the control plane endpoint is a Virtual IP (VIP).
	// - ARP Mode: Requires the management cluster and worker cluster nodes to be in the same network segment.
	// - BGP Mode: Requires a network environment that supports BGP, with proper configuration in both
	//   the management and worker clusters.
	ControlPlaneEndpointTypeVIP ControlPlaneEndpointType = "kube_vip"
)

type InventoryHostConnector struct {
	// Type to connector the host.
	Type string `json:"type,omitempty"`
	// Host address. default use host.name.
	Host string `json:"host,omitempty"`
	// Port is the SSH port. It defaults to 22 when omitted.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`
	// User is the user name of the host. default is root.
	// +optional
	User string `json:"user,omitempty"`
	// Password is the password of the host.
	// +optional
	Password string `json:"password,omitempty"`
	// PrivateKey is the private key of the host. default is ~/.ssh/id_rsa.
	// +optional
	PrivateKey string `json:"privateKey,omitempty"`
	// SecretRef selects SSH credentials in the KKCluster's namespace.
	// +optional
	SecretRef *InventoryHostSecretRef `json:"secretRef,omitempty"`
}

// InventoryHostSecretRef identifies a same-namespace Secret and its credential keys.
type InventoryHostSecretRef struct {
	// Name is the name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// PasswordKey selects the SSH password from the Secret.
	// +optional
	PasswordKey string `json:"passwordKey,omitempty"`
	// PrivateKeyKey selects the SSH private key from the Secret.
	// +optional
	PrivateKeyKey string `json:"privateKeyKey,omitempty"`
}

type InventoryHost struct {
	// Name of the host.
	Name string `json:"name,omitempty"`
	// Connector to connect the host.
	Connector InventoryHostConnector `json:"connector,omitempty"`
	// Vars for the host.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Vars runtime.RawExtension `json:"vars,omitempty"`
}

// KKClusterSpec defines the desired state of KKCluster.
type KKClusterSpec struct {
	// InventoryHosts contains all hosts of the cluster.
	InventoryHosts []InventoryHost `json:"inventory,omitempty"`
	// which Group defined in Inventory will be checked. there is some default group by system:
	// - all: contains all hosts
	// - ungrouped: contains hosts which do not belong to any groups.
	// if the value is empty, "ungrouped" will be used.
	HostCheckGroup string `json:"hostCheckGroup,omitempty"`
	// tolerate defines if tolerate host check if failed.
	Tolerate bool `json:"tolerate,omitempty"`
	// ControlPlaneEndpointType defines the type of control plane endpoint. such as dns, vip.
	// when use vip, it will deploy kube-vip in each control_plane node. the default value is vip.
	ControlPlaneEndpointType ControlPlaneEndpointType `json:"controlPlaneEndpointType,omitempty"`
	// ControlPlaneEndpoint is the endpoint for the workload cluster's Kubernetes API.
	// +optional
	ControlPlaneEndpoint clusterv1beta1.APIEndpoint `json:"controlPlaneEndpoint,omitempty,omitzero"`
	// Components contains overrides for shared cluster components.
	// +optional
	Components *KKClusterComponentsSpec `json:"components,omitempty"`
}

// KKClusterComponentsSpec configures cluster-wide components independently of node bootstrap.
type KKClusterComponentsSpec struct {
	// CNI holds overrides for the shared cni configuration.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	CNI *runtime.RawExtension `json:"cni,omitempty"`
	// StorageClass holds overrides for the shared storage_class configuration.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	StorageClass *runtime.RawExtension `json:"storageClass,omitempty"`
	// NodeLabelPolicy controls CAPKK's management of node roles after registration.
	// +optional
	NodeLabelPolicy *KKClusterNodeLabelPolicy `json:"nodeLabelPolicy,omitempty"`
}

// KKClusterNodeLabelPolicy configures the handling of nodes with both control-plane and worker roles.
type KKClusterNodeLabelPolicy struct {
	// RemoveControlPlaneTaintForWorkers allows scheduling on control-plane nodes explicitly assigned the worker role.
	// +optional
	RemoveControlPlaneTaintForWorkers bool `json:"removeControlPlaneTaintForWorkers,omitempty"`
}

// ComponentOperationStatus tracks the desired configuration, the current attempt, and the last verified application.
type ComponentOperationStatus struct {
	DesiredVersion     string                 `json:"desiredVersion,omitempty"`
	DesiredDigest      string                 `json:"desiredDigest,omitempty"`
	AppliedVersion     string                 `json:"appliedVersion,omitempty"`
	AppliedDigest      string                 `json:"appliedDigest,omitempty"`
	OperationID        string                 `json:"operationID,omitempty"`
	InputDigest        string                 `json:"inputDigest,omitempty"`
	Attempt            int32                  `json:"attempt,omitempty"`
	PlaybookName       string                 `json:"playbookName,omitempty"`
	PlaybookUID        types.UID              `json:"playbookUID,omitempty"`
	Phase              string                 `json:"phase,omitempty"`
	LastVerifiedAt     *metav1.Time           `json:"lastVerifiedAt,omitempty"`
	RetryCount         int32                  `json:"retryCount,omitempty"`
	NextRetryAt        *metav1.Time           `json:"nextRetryAt,omitempty"`
	FailureReason      string                 `json:"failureReason,omitempty"`
	FailureMessage     string                 `json:"failureMessage,omitempty"`
	PendingRevocations []PendingRevocationRef `json:"pendingRevocations,omitempty"`
}

// KKClusterStatus defines the observed state of KKCluster.
type KKClusterStatus struct {
	// if Ready to create cluster. usage after inventory is ready.
	Ready bool `json:"ready,omitempty"`

	// FailureReason
	FailureReason KKClusterFailedReason `json:"failureReason,omitempty"`

	FailureMessage string `json:"failureMessage,omitempty"`

	// Conditions defines current service state of the KKCluster.
	// +optional
	Conditions clusterv1beta1.Conditions `json:"conditions,omitempty"`
	// Components records operation status by component name.
	// +optional
	Components map[string]ComponentOperationStatus `json:"components,omitempty"`
	// ObservedGeneration is the most recent KKCluster generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// ControlPlaneInitialized records that the endpoint and required host checks were verified.
	// +optional
	ControlPlaneInitialized bool `json:"controlPlaneInitialized,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:openapi-gen=true
// +kubebuilder:resource:scope=Namespaced,categories=cluster-api,shortName=kkc
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta1=v1beta1"
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta2=v1beta2"
// +kubebuilder:printcolumn:name="Cluster",type="string",JSONPath=".metadata.labels.cluster\\.x-k8s\\.io/cluster-name",description="Cluster to which this KKClusters belongs"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.ready",description="Cluster infrastructure is ready for SSH instances"
// +kubebuilder:printcolumn:name="ControlPlaneEndpointType",type="string",JSONPath=".spec.controlPlaneEndpointType",description="the ControlPlaneEndpointType to connect workload cluster"

// KKCluster resource maps a kubernetes cluster, manage and reconcile cluster status.
type KKCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KKClusterSpec   `json:"spec,omitempty"`
	Status KKClusterStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// KKClusterList of KKCluster
type KKClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KKCluster `json:"items"`
}

// GetConditions returns the observations of the operational state of the KKCluster resource.
func (k *KKCluster) GetConditions() clusterv1beta1.Conditions {
	return k.Status.Conditions
}

// SetConditions sets the underlying service state of the KKCluster to the predescribed clusterv1beta1.Conditions.
func (k *KKCluster) SetConditions(conditions clusterv1beta1.Conditions) {
	k.Status.Conditions = conditions
}
