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

// Machine inputs and their durable operation records are shared across both versions.
type (
	KKMachineSpec            = capkkinfrav1beta1.KKMachineSpec
	KKMachineOperationRecord = capkkinfrav1beta1.KKMachineOperationRecord
	KKMachineOperationAction = capkkinfrav1beta1.KKMachineOperationAction
	KKMachineCleanupInfo     = capkkinfrav1beta1.KKMachineCleanupInfo
	MachineAddress           = clusterv1beta1.MachineAddress
)

const (
	KKMachineOperationActionProvision = capkkinfrav1beta1.KKMachineOperationActionProvision
	KKMachineOperationActionCleanup   = capkkinfrav1beta1.KKMachineOperationActionCleanup
)

// KKMachineInitializationStatus records whether CAPKK has delivered the bound host.
// +kubebuilder:validation:MinProperties=1
type KKMachineInitializationStatus struct {
	Provisioned *bool `json:"provisioned,omitempty"`
}

type KKMachineStatus struct {
	Initialization KKMachineInitializationStatus `json:"initialization,omitempty,omitzero"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions             []metav1.Condition                      `json:"conditions,omitempty"`
	ObservedGeneration     int64                                   `json:"observedGeneration,omitempty"`
	Addresses              []MachineAddress                        `json:"addresses,omitempty"`
	FailureReason          capkkinfrav1beta1.KKMachineFailedReason `json:"failureReason,omitempty"`
	FailureMessage         string                                  `json:"failureMessage,omitempty"`
	CertificatesExpiryDate *metav1.Time                            `json:"certificatesExpiryDate,omitempty"`
	Deprecated             *KKMachineDeprecatedStatus              `json:"deprecated,omitempty"`
}

type KKMachineDeprecatedStatus struct {
	V1Beta1 *KKMachineV1Beta1DeprecatedStatus `json:"v1beta1,omitempty"`
}

type KKMachineV1Beta1DeprecatedStatus struct {
	Ready          bool                                             `json:"ready,omitempty"`
	Conditions     clusterv1beta1.Conditions                        `json:"conditions,omitempty"`
	Initialization *capkkinfrav1beta1.KKMachineInitializationStatus `json:"initialization,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta1=v1beta1"
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta2=v1beta2"
// +kubebuilder:resource:scope=Namespaced,categories=cluster-api,shortName=kkm
// +kubebuilder:subresource:status

// KKMachine represents the infrastructure for a Cluster API Machine.
type KKMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              KKMachineSpec   `json:"spec,omitempty"`
	Status            KKMachineStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

type KKMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KKMachine `json:"items"`
}

func (k *KKMachine) GetConditions() []metav1.Condition           { return k.Status.Conditions }
func (k *KKMachine) SetConditions(conditions []metav1.Condition) { k.Status.Conditions = conditions }
