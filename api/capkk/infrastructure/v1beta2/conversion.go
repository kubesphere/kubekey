package v1beta2

import (
	"encoding/json"
	"regexp"
	"slices"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/conversion"
)

const conversionData = "infrastructure.cluster.x-k8s.io/conversion-data"

var (
	_ conversion.Convertible = (*KKCluster)(nil)
	_ conversion.Convertible = (*KKMachine)(nil)
	_ conversion.Convertible = (*KKMachineTemplate)(nil)

	conditionReason = regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`)
)

// conditionData stores the projections used to recognize updates made by v1beta1 controllers.
type conditionData struct {
	Conditions     []metav1.Condition
	HubConditions  clusterv1beta1.Conditions
	HubReady       bool
	HubProvisioned *bool
	Provisioned    *bool
}

type clusterData struct {
	conditionData
	FailureDomains []FailureDomain
	Deprecated     *KKClusterDeprecatedStatus
}

type machineData struct {
	conditionData
	Addresses  []MachineAddress
	Deprecated *KKMachineDeprecatedStatus
}

func writeData(obj metav1.Object, data any) error {
	value, err := json.Marshal(data)
	if err != nil {
		return errors.Wrap(err, "encode v1beta2 conversion status")
	}
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[conversionData] = string(value)
	obj.SetAnnotations(annotations)
	return nil
}

func readData(obj metav1.Object, data any) (bool, error) {
	annotations := obj.GetAnnotations()
	value, present := annotations[conversionData]
	if !present {
		return false, nil
	}
	if err := json.Unmarshal([]byte(value), data); err != nil {
		return false, errors.Wrap(err, "decode v1beta2 conversion status")
	}
	delete(annotations, conversionData)
	if len(annotations) == 0 {
		obj.SetAnnotations(nil)
	}
	return true, nil
}

func projectConditions(legacy clusterv1beta1.Conditions, generation int64) []metav1.Condition {
	if legacy == nil {
		return nil
	}
	result := make([]metav1.Condition, 0, len(legacy))
	seen := make(map[clusterv1beta1.ConditionType]bool)
	for _, c := range legacy {
		if seen[c.Type] || len(validation.IsQualifiedName(string(c.Type))) != 0 {
			continue
		}
		seen[c.Type] = true
		result = append(result, projectCondition(c, generation))
	}
	return result
}

func projectCondition(c clusterv1beta1.Condition, generation int64) metav1.Condition {
	reason := c.Reason
	if len(reason) > 1024 || !conditionReason.MatchString(reason) {
		reason = "LegacyCondition"
	}
	return metav1.Condition{
		Type: string(c.Type), Status: metav1.ConditionStatus(c.Status),
		Reason: reason, Message: c.Message, LastTransitionTime: c.LastTransitionTime, ObservedGeneration: generation,
	}
}

func legacyConditions(current []metav1.Condition, previous clusterv1beta1.Conditions, gen int64) clusterv1beta1.Conditions {
	if apiequality.Semantic.DeepEqual(current, projectConditions(previous, gen)) {
		return previous
	}
	if current == nil {
		return nil
	}
	result := make(clusterv1beta1.Conditions, 0, len(current))
	for _, c := range current {
		legacy := clusterv1beta1.Condition{
			Type: clusterv1beta1.ConditionType(c.Type), Status: corev1.ConditionStatus(c.Status),
			Reason: c.Reason, Message: c.Message, LastTransitionTime: c.LastTransitionTime,
		}
		for _, old := range previous {
			if old.Type != legacy.Type {
				continue
			}
			if projectCondition(old, c.ObservedGeneration).Reason == c.Reason {
				legacy.Reason = old.Reason
			}
			if old.Status == legacy.Status {
				legacy.Severity = old.Severity
			}
			break
		}
		result = append(result, legacy)
	}
	return result
}

func (d conditionData) conditions(current clusterv1beta1.Conditions, generation int64) []metav1.Condition {
	if apiequality.Semantic.DeepEqual(current, d.HubConditions) {
		return d.Conditions
	}
	result := projectConditions(current, generation)
	for i := range result {
		typ := result[i].Type
		old := slices.IndexFunc(d.HubConditions, func(c clusterv1beta1.Condition) bool { return string(c.Type) == typ })
		saved := slices.IndexFunc(d.Conditions, func(c metav1.Condition) bool { return c.Type == typ })
		live := slices.IndexFunc(current, func(c clusterv1beta1.Condition) bool { return string(c.Type) == typ })
		if old >= 0 && saved >= 0 && apiequality.Semantic.DeepEqual(d.HubConditions[old], current[live]) {
			result[i] = d.Conditions[saved]
		}
	}
	return result
}

func (d conditionData) matches(ready bool, provisioned *bool, conditions clusterv1beta1.Conditions) bool {
	return ready == d.HubReady && ptr.Equal(provisioned, d.HubProvisioned) &&
		apiequality.Semantic.DeepEqual(conditions, d.HubConditions)
}

func readyStatus(conditions []metav1.Condition, provisioned *bool) bool {
	for _, c := range conditions {
		if c.Type == string(clusterv1beta1.ReadyCondition) {
			return c.Status == metav1.ConditionTrue
		}
	}
	return ptr.Deref(provisioned, false)
}

func typeMeta(src metav1.TypeMeta, version string) metav1.TypeMeta {
	if src.APIVersion != "" {
		src.APIVersion = version
	}
	return src
}

func (src *KKCluster) ConvertTo(hub conversion.Hub) error {
	dst, ok := hub.(*capkkinfrav1beta1.KKCluster)
	if !ok {
		return errors.Errorf("cannot convert KKCluster to %T", hub)
	}
	copy := src.DeepCopy()
	spec, status := copy.Spec, copy.Status
	provisioned := ptr.Deref(status.Initialization.Provisioned, false)
	ready := readyStatus(status.Conditions, status.Initialization.Provisioned)
	var legacy clusterv1beta1.Conditions
	if status.Deprecated != nil && status.Deprecated.V1Beta1 != nil {
		old := status.Deprecated.V1Beta1
		ready, legacy = old.Ready, old.Conditions
		if old.ControlPlaneInitialized != nil && provisioned == (*old.ControlPlaneInitialized || old.Ready) {
			provisioned = *old.ControlPlaneInitialized
		}
	}
	*dst = capkkinfrav1beta1.KKCluster{
		TypeMeta: typeMeta(src.TypeMeta, capkkinfrav1beta1.SchemeGroupVersion.String()), ObjectMeta: copy.ObjectMeta,
		Spec: capkkinfrav1beta1.KKClusterSpec{
			ControlPlaneEndpoint:     clusterv1beta1.APIEndpoint(spec.ControlPlaneEndpoint),
			ControlPlaneEndpointType: spec.ControlPlaneEndpointType, InventoryHosts: spec.InventoryHosts,
			HostCheckGroup: spec.HostCheckGroup, Tolerate: spec.Tolerate, Components: spec.Components,
		},
		Status: capkkinfrav1beta1.KKClusterStatus{
			Ready: ready, ControlPlaneInitialized: provisioned,
			Conditions:         legacyConditions(status.Conditions, legacy, status.ObservedGeneration),
			ObservedGeneration: status.ObservedGeneration, Components: status.Components,
			FailureReason: status.FailureReason, FailureMessage: status.FailureMessage,
		},
	}
	canonical := clusterStatus(dst.Status)
	if apiequality.Semantic.DeepEqual(status, canonical) {
		return nil
	}
	return writeData(dst, clusterData{
		conditionData:  conditionData{status.Conditions, dst.Status.Conditions, ready, &provisioned, status.Initialization.Provisioned},
		FailureDomains: status.FailureDomains, Deprecated: status.Deprecated,
	})
}

func clusterStatus(status capkkinfrav1beta1.KKClusterStatus) KKClusterStatus {
	return KKClusterStatus{
		Initialization: KKClusterInitializationStatus{Provisioned: ptr.To(status.ControlPlaneInitialized || status.Ready)},
		Conditions:     projectConditions(status.Conditions, status.ObservedGeneration), ObservedGeneration: status.ObservedGeneration,
		Components: status.Components, FailureReason: status.FailureReason, FailureMessage: status.FailureMessage,
		Deprecated: &KKClusterDeprecatedStatus{V1Beta1: &KKClusterV1Beta1DeprecatedStatus{
			Ready: status.Ready, Conditions: status.Conditions, ControlPlaneInitialized: ptr.To(status.ControlPlaneInitialized),
		}},
	}
}

func (dst *KKCluster) ConvertFrom(hub conversion.Hub) error {
	src, ok := hub.(*capkkinfrav1beta1.KKCluster)
	if !ok {
		return errors.Errorf("cannot convert %T to KKCluster", hub)
	}
	copy := src.DeepCopy()
	*dst = KKCluster{
		TypeMeta: typeMeta(src.TypeMeta, SchemeGroupVersion.String()), ObjectMeta: copy.ObjectMeta,
		Spec: KKClusterSpec{
			ControlPlaneEndpoint: APIEndpoint(copy.Spec.ControlPlaneEndpoint), ControlPlaneEndpointType: copy.Spec.ControlPlaneEndpointType,
			InventoryHosts: copy.Spec.InventoryHosts, HostCheckGroup: copy.Spec.HostCheckGroup,
			Tolerate: copy.Spec.Tolerate, Components: copy.Spec.Components,
		},
		Status: clusterStatus(copy.Status),
	}
	var data clusterData
	found, err := readData(dst, &data)
	if !found || err != nil {
		return err
	}
	dst.Status.FailureDomains = data.FailureDomains
	dst.Status.Conditions = data.conditions(copy.Status.Conditions, copy.Status.ObservedGeneration)
	provisioned := ptr.To(copy.Status.ControlPlaneInitialized)
	if ptr.Equal(provisioned, data.HubProvisioned) {
		dst.Status.Initialization.Provisioned = data.Provisioned
	}
	if data.matches(copy.Status.Ready, provisioned, copy.Status.Conditions) {
		dst.Status.Deprecated = data.Deprecated
	}
	return nil
}

func (src *KKMachine) ConvertTo(hub conversion.Hub) error {
	dst, ok := hub.(*capkkinfrav1beta1.KKMachine)
	if !ok {
		return errors.Errorf("cannot convert KKMachine to %T", hub)
	}
	copy := src.DeepCopy()
	status := copy.Status
	provisioned := status.Initialization.Provisioned
	ready := readyStatus(status.Conditions, provisioned)
	var legacy clusterv1beta1.Conditions
	if status.Deprecated != nil && status.Deprecated.V1Beta1 != nil {
		old := status.Deprecated.V1Beta1
		ready, legacy = old.Ready, old.Conditions
		if old.Initialization == nil && ptr.Equal(provisioned, &old.Ready) {
			provisioned = nil
		}
	}
	*dst = capkkinfrav1beta1.KKMachine{
		TypeMeta: typeMeta(src.TypeMeta, capkkinfrav1beta1.SchemeGroupVersion.String()), ObjectMeta: copy.ObjectMeta, Spec: copy.Spec,
		Status: capkkinfrav1beta1.KKMachineStatus{
			Ready: ready, Conditions: legacyConditions(status.Conditions, legacy, status.ObservedGeneration),
			ObservedGeneration: status.ObservedGeneration, CertificatesExpiryDate: status.CertificatesExpiryDate,
			FailureReason: status.FailureReason, FailureMessage: status.FailureMessage,
		},
	}
	if provisioned != nil {
		dst.Status.Initialization = &capkkinfrav1beta1.KKMachineInitializationStatus{Provisioned: *provisioned}
	}
	if apiequality.Semantic.DeepEqual(status, machineStatus(dst.Status)) {
		return nil
	}
	return writeData(dst, machineData{
		conditionData: conditionData{status.Conditions, dst.Status.Conditions, ready, provisioned, status.Initialization.Provisioned},
		Addresses:     status.Addresses, Deprecated: status.Deprecated,
	})
}

func machineStatus(status capkkinfrav1beta1.KKMachineStatus) KKMachineStatus {
	provisioned := status.Ready
	if status.Initialization != nil {
		provisioned = status.Initialization.Provisioned
	}
	return KKMachineStatus{
		Initialization: KKMachineInitializationStatus{Provisioned: &provisioned},
		Conditions:     projectConditions(status.Conditions, status.ObservedGeneration), ObservedGeneration: status.ObservedGeneration,
		FailureReason: status.FailureReason, FailureMessage: status.FailureMessage, CertificatesExpiryDate: status.CertificatesExpiryDate,
		Deprecated: &KKMachineDeprecatedStatus{V1Beta1: &KKMachineV1Beta1DeprecatedStatus{
			Ready: status.Ready, Conditions: status.Conditions, Initialization: status.Initialization,
		}},
	}
}

func (dst *KKMachine) ConvertFrom(hub conversion.Hub) error {
	src, ok := hub.(*capkkinfrav1beta1.KKMachine)
	if !ok {
		return errors.Errorf("cannot convert %T to KKMachine", hub)
	}
	copy := src.DeepCopy()
	*dst = KKMachine{
		TypeMeta: typeMeta(src.TypeMeta, SchemeGroupVersion.String()), ObjectMeta: copy.ObjectMeta, Spec: copy.Spec,
		Status: machineStatus(copy.Status),
	}
	var data machineData
	found, err := readData(dst, &data)
	if !found || err != nil {
		return err
	}
	dst.Status.Addresses = data.Addresses
	dst.Status.Conditions = data.conditions(copy.Status.Conditions, copy.Status.ObservedGeneration)
	var provisioned *bool
	if copy.Status.Initialization != nil {
		provisioned = &copy.Status.Initialization.Provisioned
	}
	if ptr.Equal(provisioned, data.HubProvisioned) && (provisioned != nil || copy.Status.Ready == data.HubReady) {
		dst.Status.Initialization.Provisioned = data.Provisioned
	}
	if data.matches(copy.Status.Ready, provisioned, copy.Status.Conditions) {
		dst.Status.Deprecated = data.Deprecated
	}
	return nil
}

func (src *KKMachineTemplate) ConvertTo(hub conversion.Hub) error {
	dst, ok := hub.(*capkkinfrav1beta1.KKMachineTemplate)
	if !ok {
		return errors.Errorf("cannot convert KKMachineTemplate to %T", hub)
	}
	*dst = capkkinfrav1beta1.KKMachineTemplate{
		TypeMeta: typeMeta(src.TypeMeta, capkkinfrav1beta1.SchemeGroupVersion.String()), ObjectMeta: *src.ObjectMeta.DeepCopy(), Spec: *src.Spec.DeepCopy(),
	}
	return nil
}

func (dst *KKMachineTemplate) ConvertFrom(hub conversion.Hub) error {
	src, ok := hub.(*capkkinfrav1beta1.KKMachineTemplate)
	if !ok {
		return errors.Errorf("cannot convert %T to KKMachineTemplate", hub)
	}
	*dst = KKMachineTemplate{
		TypeMeta: typeMeta(src.TypeMeta, SchemeGroupVersion.String()), ObjectMeta: *src.ObjectMeta.DeepCopy(), Spec: *src.Spec.DeepCopy(),
	}
	return nil
}
