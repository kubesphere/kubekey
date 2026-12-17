package core

import (
	"encoding/json"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestPlaybookWebhookDefault(t *testing.T) {
	// A leftover setting from a prior release must have no effect. The
	// defaulting webhook has no client, including when invoked via admission.
	t.Setenv("EXECUTOR_CLUSTERROLE", "old-executor-role")
	webhook := admission.WithDefaulter(coreScheme(), &PlaybookWebhook{})
	for _, dryRun := range []bool{false, true} {
		for _, tc := range []struct {
			name, source, account, want string
		}{
			{name: "ordinary", want: "default"},
			{name: "explicit service account", account: "static-executor", want: "static-executor"},
			{name: "CAPKK source", source: kkcorev1.SourceCapkk},
			{name: "other driver", source: kkcorev1.SourceKubesphereNexus},
		} {
			mode := "admission"
			if dryRun {
				mode = "dry-run"
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				pb := &kkcorev1.Playbook{
					TypeMeta: metav1.TypeMeta{APIVersion: kkcorev1.SchemeGroupVersion.String(), Kind: "Playbook"},
					Spec: kkcorev1.PlaybookSpec{
						ServiceAccountName: tc.account,
						Config:             kkcorev1.Config{Spec: runtime.RawExtension{Raw: []byte(`{}`)}},
					},
				}
				if tc.source != "" {
					kkcorev1.SetSource(pb, tc.source)
				}
				raw, err := json.Marshal(pb)
				if err != nil {
					t.Fatal(err)
				}
				resp := webhook.Handler.Handle(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: admissionv1.Create, DryRun: ptr.To(dryRun), Object: runtime.RawExtension{Raw: raw},
				}})
				if !resp.Allowed {
					t.Fatalf("admission denied: %+v", resp.Result)
				}
				if tc.account == tc.want {
					if len(resp.Patches) != 0 {
						t.Fatalf("unexpected patches: %+v", resp.Patches)
					}
				} else if len(resp.Patches) != 1 || resp.Patches[0].Path != "/spec/serviceAccountName" || resp.Patches[0].Value != tc.want {
					t.Fatalf("unexpected defaulting patch: %+v", resp.Patches)
				}
			})
		}
	}
}
