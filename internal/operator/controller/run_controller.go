package controller

import (
	"context"
	"fmt"
	"math"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

const (
	finalizerName = "runs.marmotdata.io/finalizer"

	annotationTrigger = "runs.marmotdata.io/trigger"

	conditionTypeReady = "Ready"
	// conditionTypeSandboxReady is set on Runs that use a community plugin: False when the image's plugin sandbox failed its self-test on the node the last Job ran on.
	conditionTypeSandboxReady = "SandboxReady"

	requeueRunning = 30 * time.Second
	requeueIdle    = 5 * time.Minute
)

// RunReconciler reconciles a Run object.
type RunReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Config OperatorConfig
}

// +kubebuilder:rbac:groups=runs.marmotdata.io,resources=runs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=runs.marmotdata.io,resources=runs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=runs.marmotdata.io,resources=runs/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch

// Reconcile handles a single reconciliation loop for a Run resource.
func (r *RunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var run runsv1alpha1.Run
	if err := r.Get(ctx, req.NamespacedName, &run); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !run.DeletionTimestamp.IsZero() {
		return r.handleDeletion(ctx, &run)
	}

	teardown := run.Spec.TeardownOnDelete == nil || *run.Spec.TeardownOnDelete
	if teardown {
		if !controllerutil.ContainsFinalizer(&run, finalizerName) {
			controllerutil.AddFinalizer(&run, finalizerName)
			if err := r.Update(ctx, &run); err != nil {
				return ctrl.Result{}, err
			}
		}
	} else {
		if controllerutil.ContainsFinalizer(&run, finalizerName) {
			controllerutil.RemoveFinalizer(&run, finalizerName)
			if err := r.Update(ctx, &run); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	if err := validateVolumes(run.Spec.Volumes); err != nil {
		return ctrl.Result{}, r.markInvalid(ctx, &run, "InvalidVolumes", err)
	}
	if err := validateAllow(run.Spec.Allow); err != nil {
		return ctrl.Result{}, r.markInvalid(ctx, &run, "InvalidAllow", err)
	}

	if err := r.reconcileConfigMap(ctx, &run); err != nil {
		logger.Error(err, "failed to reconcile ConfigMap")
		return ctrl.Result{}, err
	}

	var result ctrl.Result
	var err error
	if !run.Spec.Serve {
		if err := r.deleteOwned(ctx, client.ObjectKeyFromObject(&run), &appsv1.Deployment{}); err != nil {
			return ctrl.Result{}, err
		}
	}
	switch {
	case run.Spec.Serve:
		result, err = r.reconcileDeployment(ctx, &run)
	case run.Spec.Schedule != "":
		result, err = r.reconcileCronJob(ctx, &run)
	default:
		result, err = r.reconcileJob(ctx, &run)
	}
	if err != nil {
		logger.Error(err, "failed to reconcile workload")
		return ctrl.Result{}, err
	}

	if err := r.updateStatus(ctx, &run); err != nil {
		logger.Error(err, "failed to update status")
		return ctrl.Result{}, err
	}

	if run.Annotations[annotationTrigger] == "true" {
		if err := r.handleAnnotationTrigger(ctx, &run); err != nil {
			logger.Error(err, "failed to handle annotation trigger")
			return ctrl.Result{}, err
		}
	}

	return result, nil
}

// markInvalid reports a spec the CRD's validation should have refused and builds nothing, so an invalid Run is not retried until it is edited.
func (r *RunReconciler) markInvalid(ctx context.Context, run *runsv1alpha1.Run, reason string, cause error) error {
	log.FromContext(ctx).Error(cause, "invalid spec, not reconciling", "reason", reason)
	run.Status.ObservedGeneration = run.Generation
	run.Status.Phase = runsv1alpha1.RunPhaseFailed
	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            cause.Error(),
		ObservedGeneration: run.Generation,
	})
	return r.Status().Update(ctx, run)
}

func (r *RunReconciler) handleDeletion(ctx context.Context, run *runsv1alpha1.Run) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(run, finalizerName) {
		return ctrl.Result{}, nil
	}

	teardown := run.Spec.TeardownOnDelete == nil || *run.Spec.TeardownOnDelete
	if teardown {
		teardownJob := buildTeardownJob(run, r.Config)
		if err := ctrl.SetControllerReference(run, teardownJob, r.Scheme); err != nil {
			return ctrl.Result{}, fmt.Errorf("setting owner reference on teardown job: %w", err)
		}

		existing := &batchv1.Job{}
		err := r.Get(ctx, client.ObjectKeyFromObject(teardownJob), existing)
		if apierrors.IsNotFound(err) {
			if err := r.Create(ctx, teardownJob); err != nil {
				return ctrl.Result{}, fmt.Errorf("creating teardown job: %w", err)
			}
			// Requeue to wait for job completion
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		} else if err != nil {
			return ctrl.Result{}, err
		}

		if existing.Status.Succeeded == 0 && existing.Status.Failed == 0 {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
	}

	controllerutil.RemoveFinalizer(run, finalizerName)
	if err := r.Update(ctx, run); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *RunReconciler) reconcileConfigMap(ctx context.Context, run *runsv1alpha1.Run) error {
	desired := buildConfigMap(run)
	if err := ctrl.SetControllerReference(run, desired, r.Scheme); err != nil {
		return fmt.Errorf("setting owner reference on configmap: %w", err)
	}

	existing := &corev1.ConfigMap{}
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}

	// Update if data changed
	if !equality.Semantic.DeepEqual(existing.Data, desired.Data) {
		existing.Data = desired.Data
		return r.Update(ctx, existing)
	}
	return nil
}

func (r *RunReconciler) reconcileCronJob(ctx context.Context, run *runsv1alpha1.Run) (ctrl.Result, error) {
	desired := buildCronJob(run, r.Config)
	if err := ctrl.SetControllerReference(run, desired, r.Scheme); err != nil {
		return ctrl.Result{}, fmt.Errorf("setting owner reference on cronjob: %w", err)
	}

	existing := &batchv1.CronJob{}
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueIdle}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	// Update mutable fields
	existing.Spec.Schedule = desired.Spec.Schedule
	existing.Spec.Suspend = desired.Spec.Suspend
	existing.Spec.ConcurrencyPolicy = desired.Spec.ConcurrencyPolicy
	existing.Spec.SuccessfulJobsHistoryLimit = desired.Spec.SuccessfulJobsHistoryLimit
	existing.Spec.FailedJobsHistoryLimit = desired.Spec.FailedJobsHistoryLimit
	existing.Spec.JobTemplate = desired.Spec.JobTemplate
	if err := r.Update(ctx, existing); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: requeueIdle}, nil
}

func (r *RunReconciler) reconcileJob(ctx context.Context, run *runsv1alpha1.Run) (ctrl.Result, error) {
	desired := buildJob(run, r.Config)
	if err := ctrl.SetControllerReference(run, desired, r.Scheme); err != nil {
		return ctrl.Result{}, fmt.Errorf("setting owner reference on job: %w", err)
	}

	existing := &batchv1.Job{}
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueRunning}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	// For one-shot jobs, if spec generation changed, delete old and create new
	if run.Generation != run.Status.ObservedGeneration && run.Status.ObservedGeneration != 0 {
		if err := r.Delete(ctx, existing, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, desired); err != nil {
			return ctrl.Result{}, err
		}
	}

	if existing.Status.Active > 0 {
		return ctrl.Result{RequeueAfter: requeueRunning}, nil
	}
	return ctrl.Result{}, nil
}

// reconcileDeployment keeps a serving Run's Deployment in step with the Run and removes the Job or CronJob it had before it was switched to serving.
func (r *RunReconciler) reconcileDeployment(ctx context.Context, run *runsv1alpha1.Run) (ctrl.Result, error) {
	key := client.ObjectKey{Namespace: run.Namespace, Name: run.Name}
	for _, stale := range []client.Object{&batchv1.CronJob{}, &batchv1.Job{}} {
		if err := r.deleteOwned(ctx, key, stale); err != nil {
			return ctrl.Result{}, err
		}
	}

	desired := buildDeployment(run, r.Config)
	if err := ctrl.SetControllerReference(run, desired, r.Scheme); err != nil {
		return ctrl.Result{}, fmt.Errorf("setting owner reference on deployment: %w", err)
	}

	existing := &appsv1.Deployment{}
	err := r.Get(ctx, key, existing)
	if apierrors.IsNotFound(err) {
		return ctrl.Result{RequeueAfter: requeueIdle}, r.Create(ctx, desired)
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	existing.Spec.Replicas = desired.Spec.Replicas
	existing.Spec.Template = desired.Spec.Template
	return ctrl.Result{RequeueAfter: requeueIdle}, r.Update(ctx, existing)
}

// deleteOwned deletes the object of obj's kind at key when this Run owns it, so switching a Run between serving and running leaves nothing behind.
func (r *RunReconciler) deleteOwned(ctx context.Context, key client.ObjectKey, obj client.Object) error {
	if err := r.Get(ctx, key, obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if obj.GetLabels()["app.kubernetes.io/managed-by"] != "marmot-operator" {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, obj, client.PropagationPolicy(metav1.DeletePropagationBackground)))
}

func (r *RunReconciler) updateStatus(ctx context.Context, run *runsv1alpha1.Run) error {
	run.Status.ObservedGeneration = run.Generation
	if err := r.setSandboxCondition(ctx, run); err != nil {
		return err
	}

	if run.Spec.Serve {
		return r.updateStatusFromDeployment(ctx, run)
	}
	if run.Spec.Schedule != "" {
		return r.updateStatusFromCronJob(ctx, run)
	}
	return r.updateStatusFromJob(ctx, run)
}

func (r *RunReconciler) updateStatusFromCronJob(ctx context.Context, run *runsv1alpha1.Run) error {
	var cj batchv1.CronJob
	if err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Name}, &cj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	active := len(cj.Status.Active)
	if active > math.MaxInt32 {
		active = math.MaxInt32
	}
	run.Status.Active = int32(active) //nolint:gosec // bounds-checked above
	run.Status.LastRunTime = cj.Status.LastScheduleTime
	run.Status.LastSuccessfulTime = cj.Status.LastSuccessfulTime

	switch {
	case run.Spec.Suspend != nil && *run.Spec.Suspend:
		run.Status.Phase = runsv1alpha1.RunPhaseSuspended
	case run.Status.Active > 0:
		run.Status.Phase = runsv1alpha1.RunPhaseRunning
	default:
		run.Status.Phase = runsv1alpha1.RunPhaseScheduled
	}

	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             metav1.ConditionTrue,
		Reason:             "CronJobCreated",
		Message:            fmt.Sprintf("CronJob %s is active", run.Name),
		ObservedGeneration: run.Generation,
	})

	return r.Status().Update(ctx, run)
}

func (r *RunReconciler) updateStatusFromDeployment(ctx context.Context, run *runsv1alpha1.Run) error {
	var deployment appsv1.Deployment
	if err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Name}, &deployment); err != nil {
		return client.IgnoreNotFound(err)
	}

	run.Status.Active = deployment.Status.AvailableReplicas
	run.Status.Phase = runsv1alpha1.RunPhaseIdle
	status, reason := metav1.ConditionFalse, "DeploymentUnavailable"
	if deployment.Status.AvailableReplicas > 0 {
		run.Status.Phase = runsv1alpha1.RunPhaseRunning
		status, reason = metav1.ConditionTrue, "DeploymentAvailable"
	}

	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             status,
		Reason:             reason,
		Message:            fmt.Sprintf("Deployment %s has %d available replicas", run.Name, deployment.Status.AvailableReplicas),
		ObservedGeneration: run.Generation,
	})
	return r.Status().Update(ctx, run)
}

func (r *RunReconciler) updateStatusFromJob(ctx context.Context, run *runsv1alpha1.Run) error {
	var job batchv1.Job
	if err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Name}, &job); err != nil {
		if apierrors.IsNotFound(err) {
			run.Status.Phase = runsv1alpha1.RunPhaseIdle
			return r.Status().Update(ctx, run)
		}
		return err
	}

	run.Status.Active = job.Status.Active

	switch {
	case job.Status.Succeeded > 0:
		run.Status.Phase = runsv1alpha1.RunPhaseSucceeded
		now := metav1.Now()
		run.Status.LastSuccessfulTime = &now
	case job.Status.Failed > 0:
		run.Status.Phase = runsv1alpha1.RunPhaseFailed
	case job.Status.Active > 0:
		run.Status.Phase = runsv1alpha1.RunPhaseRunning
	default:
		run.Status.Phase = runsv1alpha1.RunPhaseIdle
	}

	reason := "JobCreated"
	status := metav1.ConditionTrue
	message := fmt.Sprintf("Job %s phase: %s", run.Name, run.Status.Phase)
	if run.Status.Phase == runsv1alpha1.RunPhaseFailed {
		reason = "JobFailed"
		status = metav1.ConditionFalse
	}

	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionTypeReady,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: run.Generation,
	})

	return r.Status().Update(ctx, run)
}

// setSandboxCondition reports on a Run that uses a community plugin whether the plugin sandbox worked the last time it was started. marmot ingest exits with exitSandboxUnavailable when the image's sandbox fails its self-test: for a Job the pod failure policy turns that into a Failed condition with the PodFailurePolicy reason, and for a serving Run's Deployment, whose pods restart instead, the exit code is read from the pods. A Run without a community plugin gets no such condition.
func (r *RunReconciler) setSandboxCondition(ctx context.Context, run *runsv1alpha1.Run) error {
	if !usesCommunityPlugin(run) {
		meta.RemoveStatusCondition(&run.Status.Conditions, conditionTypeSandboxReady)
		return nil
	}
	var (
		failed, known bool
		err           error
	)
	if run.Spec.Serve {
		failed, known, err = r.servingSandboxFailed(ctx, run)
	} else {
		failed, known, err = r.jobSandboxFailed(ctx, run)
	}
	if err != nil || !known {
		return err
	}
	if failed {
		meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
			Type:               conditionTypeSandboxReady,
			Status:             metav1.ConditionFalse,
			Reason:             "SandboxSelfTestFailed",
			Message:            "The plugin sandbox failed its self-test on the node, so the community plugin was not run. kubectl logs on the Run's pod says why; the node's kernel, seccomp profile or container runtime may need to allow it.",
			ObservedGeneration: run.Generation,
		})
		return nil
	}
	message := "The last Job finished without the plugin sandbox refusing to start"
	if run.Spec.Serve {
		message = "The serving pod started without the plugin sandbox refusing to start"
	}
	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionTypeSandboxReady,
		Status:             metav1.ConditionTrue,
		Reason:             "SandboxAvailable",
		Message:            message,
		ObservedGeneration: run.Generation,
	})
	return nil
}

// jobSandboxFailed reads the latest finished Job of the Run: known is false until one has finished.
func (r *RunReconciler) jobSandboxFailed(ctx context.Context, run *runsv1alpha1.Run) (failed, known bool, err error) {
	var jobs batchv1.JobList
	if err := r.List(ctx, &jobs, client.InNamespace(run.Namespace), client.MatchingLabels(commonLabels(run))); err != nil {
		return false, false, err
	}
	var latest *batchv1.JobCondition
	for i := range jobs.Items {
		for j := range jobs.Items[i].Status.Conditions {
			c := &jobs.Items[i].Status.Conditions[j]
			if c.Status != corev1.ConditionTrue || (c.Type != batchv1.JobComplete && c.Type != batchv1.JobFailed) {
				continue
			}
			if latest == nil || latest.LastTransitionTime.Before(&c.LastTransitionTime) {
				latest = c
			}
		}
	}
	if latest == nil {
		return false, false, nil
	}
	return latest.Type == batchv1.JobFailed && latest.Reason == batchv1.JobReasonPodFailurePolicy, true, nil
}

// servingSandboxFailed reads the pods of a serving Run: failed when the ingest container of any of them last exited with exitSandboxUnavailable, and known otherwise only once one is running and ready.
func (r *RunReconciler) servingSandboxFailed(ctx context.Context, run *runsv1alpha1.Run) (failed, known bool, err error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(run.Namespace), client.MatchingLabels(commonLabels(run))); err != nil {
		return false, false, err
	}
	for i := range pods.Items {
		for _, c := range pods.Items[i].Status.ContainerStatuses {
			if c.Name != ingestContainer {
				continue
			}
			for _, t := range []*corev1.ContainerStateTerminated{c.State.Terminated, c.LastTerminationState.Terminated} {
				if t != nil && t.ExitCode == exitSandboxUnavailable {
					return true, true, nil
				}
			}
			if c.Ready && c.State.Running != nil {
				known = true
			}
		}
	}
	return false, known, nil
}

func (r *RunReconciler) handleAnnotationTrigger(ctx context.Context, run *runsv1alpha1.Run) error {
	logger := log.FromContext(ctx)
	logger.Info("handling annotation trigger", "run", run.Name)

	triggerJob := buildTriggerJob(run, r.Config)
	if err := ctrl.SetControllerReference(run, triggerJob, r.Scheme); err != nil {
		return fmt.Errorf("setting owner reference on trigger job: %w", err)
	}

	existing := &batchv1.Job{}
	err := r.Get(ctx, client.ObjectKeyFromObject(triggerJob), existing)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, triggerJob); err != nil {
			return fmt.Errorf("creating trigger job: %w", err)
		}
		// Update LastRunTime for manual triggers
		now := metav1.Now()
		run.Status.LastRunTime = &now
		if err := r.Status().Update(ctx, run); err != nil {
			logger.Error(err, "failed to update LastRunTime for trigger")
		}
	} else if err != nil {
		return err
	}

	delete(run.Annotations, annotationTrigger)
	return r.Update(ctx, run)
}

// SetupWithManager sets up the controller with the Manager.
func (r *RunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&runsv1alpha1.Run{}).
		Owns(&batchv1.CronJob{}).
		Owns(&batchv1.Job{}).
		// A scheduled Run's Jobs are owned by its CronJob, so they are matched to the Run by label to see a sandbox failure as soon as it happens.
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(runForJob)).
		Owns(&appsv1.Deployment{}).
		// A serving Run's pods restart rather than fail, so their exit codes are watched to see a sandbox failure.
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(runForJob)).
		Owns(&corev1.ConfigMap{}).
		Complete(r)
}

// runForJob maps a Job or pod the operator created to its Run.
func runForJob(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	name := labels["runs.marmotdata.io/run"]
	if name == "" || labels["app.kubernetes.io/managed-by"] != "marmot-operator" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: obj.GetNamespace(), Name: name}}}
}
