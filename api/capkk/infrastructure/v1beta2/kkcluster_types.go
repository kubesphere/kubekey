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

package v1beta2

import (
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
)

// The host and component configuration formats are shared across both versions.
type (
	ControlPlaneEndpointType = capkkinfrav1beta1.ControlPlaneEndpointType
	InventoryHost            = capkkinfrav1beta1.InventoryHost
	InventoryHostConnector   = capkkinfrav1beta1.InventoryHostConnector
	InventoryHostSecretRef   = capkkinfrav1beta1.InventoryHostSecretRef
	KKClusterComponentsSpec  = capkkinfrav1beta1.KKClusterComponentsSpec
	KKClusterNodeLabelPolicy = capkkinfrav1beta1.KKClusterNodeLabelPolicy
	ComponentOperationStatus = capkkinfrav1beta1.ComponentOperationStatus
)

const (
	ControlPlaneEndpointTypeDNS = capkkinfrav1beta1.ControlPlaneEndpointTypeDNS
	ControlPlaneEndpointTypeVIP = capkkinfrav1beta1.ControlPlaneEndpointTypeVIP
)

// APIEndpoint is the address of the workload Kubernetes API.
// +kubebuilder:validation:MinProperties=1
type APIEndpoint struct {
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Host string `json:"host,omitempty"`
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`
}

type KKClusterSpec struct {
	ControlPlaneEndpoint     APIEndpoint              `json:"controlPlaneEndpoint,omitempty,omitzero"`
	ControlPlaneEndpointType ControlPlaneEndpointType `json:"controlPlaneEndpointType,omitempty"`
	InventoryHosts           []InventoryHost          `json:"inventory,omitempty"`
	HostCheckGroup           string                   `json:"hostCheckGroup,omitempty"`
	Tolerate                 bool                     `json:"tolerate,omitempty"`
	Components               *KKClusterComponentsSpec `json:"components,omitempty"`
}

// KKClusterInitializationStatus records one-time verification of the endpoint and host checks.
// +kubebuilder:validation:MinProperties=1
type KKClusterInitializationStatus struct {
	Provisioned *bool `json:"provisioned,omitempty"`
}

// FailureDomain identifies a placement domain for workload machines.
type FailureDomain struct {
	Name         string            `json:"name"`
	ControlPlane *bool             `json:"controlPlane,omitempty"`
	Attributes   map[string]string `json:"attributes,omitempty"`
}

type KKClusterStatus struct {
	Initialization KKClusterInitializationStatus `json:"initialization,omitempty,omitzero"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=name
	// +optional
	FailureDomains []FailureDomain                         `json:"failureDomains,omitempty"`
	Components     map[string]ComponentOperationStatus     `json:"components,omitempty"`
	FailureReason  capkkinfrav1beta1.KKClusterFailedReason `json:"failureReason,omitempty"`
	FailureMessage string                                  `json:"failureMessage,omitempty"`
	Deprecated     *KKClusterDeprecatedStatus              `json:"deprecated,omitempty"`
}

type KKClusterDeprecatedStatus struct {
	V1Beta1 *KKClusterV1Beta1DeprecatedStatus `json:"v1beta1,omitempty"`
}

type KKClusterV1Beta1DeprecatedStatus struct {
	Ready                   bool                      `json:"ready,omitempty"`
	Conditions              clusterv1beta1.Conditions `json:"conditions,omitempty"`
	ControlPlaneInitialized *bool                     `json:"controlPlaneInitialized,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta1=v1beta1"
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta2=v1beta2"
// +kubebuilder:resource:scope=Namespaced,categories=cluster-api,shortName=kkc
// +kubebuilder:subresource:status

// KKCluster represents infrastructure shared by the machines of a workload cluster.
type KKCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              KKClusterSpec   `json:"spec,omitempty"`
	Status            KKClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

type KKClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KKCluster `json:"items"`
}

func (k *KKCluster) GetConditions() []metav1.Condition           { return k.Status.Conditions }
func (k *KKCluster) SetConditions(conditions []metav1.Condition) { k.Status.Conditions = conditions }
