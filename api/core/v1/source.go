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

package v1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

const (
	// SourceAnnotation records which component created the object. Playbook and
	// Inventory are shared by more than one driver: capkk runs them in pods
	// inside the cluster, while kubesphere-nexus drives them from outside on a
	// deploy host. Each driver acts on the objects it created only, so that a
	// Playbook is never executed twice.
	SourceAnnotation = "kubekey.kubesphere.io/source"
)

const (
	// SourceCapkk marks objects created by the capkk controllers.
	SourceCapkk = "capkk"
	// SourceKubesphereNexus marks objects created by kubesphere-nexus.
	SourceKubesphereNexus = "kubesphere-nexus"
)

// SourceOf returns the source recorded on an object; empty when unset.
func SourceOf(obj metav1.Object) string {
	if obj == nil {
		return ""
	}

	return obj.GetAnnotations()[SourceAnnotation]
}

// SetSource records the source on an object.
func SetSource(obj metav1.Object, source string) {
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
		obj.SetAnnotations(annotations)
	}
	annotations[SourceAnnotation] = source
}
