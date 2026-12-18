package infrastructure

import (
	"context"

	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

// +kubebuilder:webhookconfiguration:mutating=true,name=default-capkk
// +kubebuilder:webhook:mutating=true,name=default.kkcluster.infrastructure.cluster.x-k8s.io,serviceName=capkk-webhook-service,serviceNamespace=capkk-system,path=/mutate-infrastructure-cluster-x-k8s-io-v1beta1-kkcluster,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=kkclusters,verbs=create;update,versions=v1beta1,admissionReviewVersions=v1

// KKClusterWebhook reconciles a KKCluster object
type KKClusterWebhook struct {
}

var _ admission.Defaulter[*capkkinfrav1beta1.KKCluster] = &KKClusterWebhook{}
var _ options.Controller = &KKClusterWebhook{}

// Default implements admission.Defaulter.
func (w *KKClusterWebhook) Default(ctx context.Context, kkcluster *capkkinfrav1beta1.KKCluster) error {
	endpoint := kkcluster.Spec.ControlPlaneEndpoint
	if endpoint != (clusterv1.APIEndpoint{}) && !validClusterEndpoint(endpoint) {
		return apierrors.NewInvalid(capkkinfrav1beta1.SchemeGroupVersion.WithKind("KKCluster").GroupKind(), kkcluster.Name,
			field.ErrorList{field.Invalid(field.NewPath("spec", "controlPlaneEndpoint"), endpoint, "requires an IP address or DNS name and a port in 1-65535")})
	}
	if kkcluster.Spec.HostCheckGroup == "" {
		kkcluster.Spec.HostCheckGroup = _const.VariableUnGrouped
	}
	if kkcluster.Spec.ControlPlaneEndpointType == "" {
		kkcluster.Spec.ControlPlaneEndpointType = capkkinfrav1beta1.ControlPlaneEndpointTypeVIP
	}

	return nil
}

// Name implements controllers.Controller.
func (w *KKClusterWebhook) Name() string {
	return "kkcluster-webhook"
}

func (w *KKClusterWebhook) SetupWithManager(mgr ctrl.Manager, o options.ControllerManagerServerOptions) error {
	return ctrl.NewWebhookManagedBy(mgr, &capkkinfrav1beta1.KKCluster{}).
		WithDefaulter(w).
		Complete()
}
