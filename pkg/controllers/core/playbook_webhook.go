package core

import (
	"context"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
)

// +kubebuilder:webhook:mutating=true,name=default.playbook.kubekey.kubesphere.io,serviceName=kk-webhook-service,serviceNamespace=capkk-system,path=/mutate-kubekey-kubesphere-io-v1-playbook,failurePolicy=fail,sideEffects=None,groups=kubekey.kubesphere.io,resources=playbooks,verbs=create;update,versions=v1,admissionReviewVersions=v1

// PlaybookWebhook handles mutating webhooks for Playbooks.
type PlaybookWebhook struct{}

var _ admission.Defaulter[*kkcorev1.Playbook] = &PlaybookWebhook{}
var _ options.Controller = &PlaybookWebhook{}

// Name implements controllers.Controller.
func (w *PlaybookWebhook) Name() string {
	return "playbook-webhook"
}

// SetupWithManager implements controllers.Controller.
func (w *PlaybookWebhook) SetupWithManager(mgr ctrl.Manager, _ options.ControllerManagerServerOptions) error {
	return ctrl.NewWebhookManagedBy(mgr, &kkcorev1.Playbook{}).
		WithDefaulter(w).
		Complete()
}

// Default implements admission.Defaulter.
func (w *PlaybookWebhook) Default(_ context.Context, playbook *kkcorev1.Playbook) error {
	if kkcorev1.SourceOf(playbook) != "" {
		return nil
	}
	if playbook.Spec.ServiceAccountName == "" {
		playbook.Spec.ServiceAccountName = "default"
	}
	return nil
}
