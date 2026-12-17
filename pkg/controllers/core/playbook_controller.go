/*
Copyright 2023 The KubeSphere Authors.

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

package core

import (
	"context"
	"time"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kubesphere/kubekey/v4/cmd/controller-manager/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/executorpod"
	"github.com/kubesphere/kubekey/v4/pkg/controllers/ownerref"
)

// PlaybookCancelledAnnotation closes an attempt before CAPKK revokes its credentials.
const PlaybookCancelledAnnotation = "kubekey.kubesphere.io/dispatch-cancelled"

// PlaybookPodCreatingAnnotation holds completion cleanup until a Pod Create settles.
const PlaybookPodCreatingAnnotation = "kubekey.kubesphere.io/executor-pod-creating"

const (
	HostCheckDeadline = 5 * time.Minute
	ComponentDeadline = 30 * time.Minute
)

// PlaybookReconciler runs CAPKK Playbooks in executor Pods.
type PlaybookReconciler struct {
	client.Client
	reader client.Reader
}

var _ options.Controller = &PlaybookReconciler{}
var _ reconcile.Reconciler = &PlaybookReconciler{}

func (*PlaybookReconciler) Name() string { return "playbook-reconciler" }

func (r *PlaybookReconciler) SetupWithManager(mgr manager.Manager, o options.ControllerManagerServerOptions) error {
	r.Client = mgr.GetClient()
	r.reader = mgr.GetAPIReader()

	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: o.MaxConcurrentReconciles}).
		For(&kkcorev1.Playbook{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			return kkcorev1.SourceOf(obj) == kkcorev1.SourceCapkk
		}))).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
			pb := &kkcorev1.Playbook{}
			if ownerref.GetOwnerFromObject(ctx, r.Client, obj, pb) == nil &&
				kkcorev1.SourceOf(pb) == kkcorev1.SourceCapkk && ownerref.HasControllerOwner(obj, pb) {
				return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(pb)}}
			}
			return nil
		})).
		Complete(r)
}

// +kubebuilder:rbac:groups=kubekey.kubesphere.io,resources=playbooks;playbooks/status;playbooks/finalizers;inventories;inventories/status;tasks;tasks/status,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods;events,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="coordination.k8s.io",resources=leases,verbs=get;list;watch;create;update;patch;delete

func (r *PlaybookReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	reader := r.reader
	if reader == nil {
		reader = r.Client
	}
	pb := &kkcorev1.Playbook{}
	if err := reader.Get(ctx, req.NamespacedName, pb); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if kkcorev1.SourceOf(pb) != kkcorev1.SourceCapkk {
		return reconcile.Result{}, nil
	}
	if !pb.DeletionTimestamp.IsZero() || pb.Annotations[PlaybookCancelledAnnotation] != "" ||
		pb.Status.Phase == kkcorev1.PlaybookPhaseSucceeded || pb.Status.Phase == kkcorev1.PlaybookPhaseFailed {
		return reconcile.Result{}, r.setPodCreating(ctx, pb, false)
	}

	meta, err := capkkinfrav1beta1.GetPlaybookCAPKKMetadata(pb)
	if err != nil {
		return reconcile.Result{}, err
	}
	if meta != nil {
		owner := metav1.GetControllerOfNoCopy(pb)
		if owner == nil || owner.UID != meta.OwnerUID || owner.Kind != meta.OwnerKind || owner.Name != meta.OwnerName ||
			!controllerutil.ContainsFinalizer(pb, kkcorev1.PlaybookCompletedFinalizer) {
			return reconcile.Result{}, nil
		}
	}

	pod, err := executorPod(ctx, reader, pb, meta != nil && meta.OwnerKind != "KKMachine")
	if err != nil {
		return reconcile.Result{}, err
	}
	if pod == nil {
		if pb.Status.Phase == kkcorev1.PlaybookPhaseRunning {
			return reconcile.Result{}, r.setPodCreating(ctx, pb, false)
		}
		return reconcile.Result{}, r.createExecutorPod(ctx, pb, meta != nil)
	}

	switch pod.Status.Phase {
	case corev1.PodSucceeded:
		pb.Status.Phase = kkcorev1.PlaybookPhaseSucceeded
	case corev1.PodFailed:
		pb.Status.Phase = kkcorev1.PlaybookPhaseFailed
		pb.Status.FailureReason = kkcorev1.PlaybookFailedReasonPodFailed
		pb.Status.FailureMessage = pod.Status.Message
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name == "executor" && cs.State.Terminated != nil {
				pb.Status.FailureMessage = cs.State.Terminated.Reason + ": " + cs.State.Terminated.Message
			}
		}
	default:
		if pb.Status.Phase == kkcorev1.PlaybookPhaseRunning {
			return reconcile.Result{}, r.setPodCreating(ctx, pb, false)
		}
		pb.Status.Phase = kkcorev1.PlaybookPhaseRunning
	}
	if err := r.Status().Update(ctx, pb); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{}, r.setPodCreating(ctx, pb, false)
}

func executorPod(ctx context.Context, reader client.Reader, pb *kkcorev1.Playbook, legacyName bool) (*corev1.Pod, error) {
	names := []string{pb.Name + "-pod"}
	if legacyName {
		names = append(names, pb.Name)
	}
	for _, name := range names {
		pod := &corev1.Pod{}
		key := client.ObjectKey{Namespace: pb.Namespace, Name: name}
		if err := reader.Get(ctx, key, pod); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if !ownerref.HasControllerOwner(pod, pb) {
			if name == pb.Name {
				continue
			}
			return nil, errors.Errorf("executor Pod %s has a different owner", key)
		}
		return pod, nil
	}
	return nil, nil
}

func (r *PlaybookReconciler) createExecutorPod(ctx context.Context, pb *kkcorev1.Playbook, managed bool) error {
	pod, err := executorpod.BuildExecutorPod(pb, executorpod.LoadExecutorPodConfig())
	if err != nil {
		return err
	}
	pod.Name, pod.GenerateName = pb.Name+"-pod", ""
	if managed {
		switch pb.Spec.Playbook {
		case _const.CAPKKPlaybookHostCheck:
			pod.Spec.ActiveDeadlineSeconds = ptr.To(int64(HostCheckDeadline / time.Second))
		case _const.CAPKKPlaybookClusterComponents:
			pod.Spec.ActiveDeadlineSeconds = ptr.To(int64(ComponentDeadline / time.Second))
		}
		// This resource-version check races safely with cancellation. Cleanup can
		// revoke grants during Create and waits for the Pod reconciler to settle it.
		if err := r.setPodCreating(ctx, pb, true); err != nil {
			return err
		}
	}
	if err := r.Create(ctx, pod); err != nil && !apierrors.IsAlreadyExists(err) {
		return errors.Wrapf(err, "create executor Pod for %s", client.ObjectKeyFromObject(pb))
	}
	return nil
}

func (r *PlaybookReconciler) setPodCreating(ctx context.Context, pb *kkcorev1.Playbook, creating bool) error {
	_, active := pb.Annotations[PlaybookPodCreatingAnnotation]
	if active == creating {
		return nil
	}
	before := pb.DeepCopy()
	if creating {
		if pb.Annotations == nil {
			pb.Annotations = make(map[string]string)
		}
		pb.Annotations[PlaybookPodCreatingAnnotation] = ""
	} else {
		delete(pb.Annotations, PlaybookPodCreatingAnnotation)
	}
	return r.Patch(ctx, pb, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}
