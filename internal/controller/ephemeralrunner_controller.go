/*
Copyright 2026.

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

package controller

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

const (
	// RunnerFinalizer makes sure the Forgejo registration is deleted with the
	// EphemeralRunner. Forgejo only removes ephemeral runners that ran a job.
	RunnerFinalizer = "actions.duchaine.dev/runner-registration"

	// ManagedByPrefix starts the description of every runner the operator
	// registers, so orphans can be found and swept.
	ManagedByPrefix = "managed-by=forgejo-runner-operator/"

	// How often a live runner's Forgejo status is refreshed.
	runnerStatusInterval = 15 * time.Second

	// While a runner created for a job has not been seen busy yet, its
	// status is refreshed this often, for up to jobPickupWindow after its
	// creation: the moment it starts the job is what the startup and queue
	// time metrics measure, and the pod is usually up within seconds.
	jobPickupInterval = 2 * time.Second
	jobPickupWindow   = 2 * time.Minute
)

// EphemeralRunnerReconciler registers one ephemeral Forgejo runner per
// EphemeralRunner, runs its pod, and tracks it until the job is done.
type EphemeralRunnerReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
	// NewForgejoClient defaults to NewForgejoClient.
	NewForgejoClient ForgejoClientFactory
}

// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=ephemeralrunners,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=ephemeralrunners/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=ephemeralrunners/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile drives an EphemeralRunner through register → pod → job → done.
func (r *EphemeralRunnerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var er actionsv1alpha1.EphemeralRunner
	if err := r.Get(ctx, req.NamespacedName, &er); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !er.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, &er)
	}
	if controllerutil.AddFinalizer(&er, RunnerFinalizer) {
		if err := r.Update(ctx, &er); err != nil {
			return ctrl.Result{}, err
		}
	}

	switch er.Status.Phase {
	case actionsv1alpha1.EphemeralRunnerSucceeded, actionsv1alpha1.EphemeralRunnerFailed:
		// Done; the scale set deletes it.
		return ctrl.Result{}, nil
	}

	fc, err := r.forgejoClient(ctx, &er)
	if err != nil {
		return ctrl.Result{}, r.fail(ctx, &er, "ForgejoUnavailable", err, true)
	}
	scope := forgejoScope(er.Spec.Forgejo.Scope)

	uuid, err := r.ensureRegistration(ctx, &er, fc, scope)
	if errors.Is(err, errInvalidConfig) {
		return ctrl.Result{}, r.fail(ctx, &er, "InvalidConfig", err, false)
	}
	if err != nil {
		return ctrl.Result{}, r.fail(ctx, &er, "RegistrationFailed", err, true)
	}

	var pod corev1.Pod
	err = r.Get(ctx, client.ObjectKeyFromObject(&er), &pod)
	switch {
	case apierrors.IsNotFound(err) && er.Status.PodName != "":
		// We created it and it is gone before finishing: someone deleted it,
		// or it was evicted and garbage collected.
		return ctrl.Result{}, r.setPhase(ctx, &er, actionsv1alpha1.EphemeralRunnerFailed,
			"PodDeleted", "the runner pod disappeared before its job finished")
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, r.createPod(ctx, &er, uuid)
	case err != nil:
		return ctrl.Result{}, err
	}

	switch pod.Status.Phase {
	case corev1.PodSucceeded:
		return ctrl.Result{}, r.setPhase(ctx, &er, actionsv1alpha1.EphemeralRunnerSucceeded,
			"JobFinished", "the runner exited after its job")
	case corev1.PodFailed:
		return ctrl.Result{}, r.setPhase(ctx, &er, actionsv1alpha1.EphemeralRunnerFailed,
			"RunnerFailed", runnerTermination(&pod))
	}

	// The pod is pending or running: ask Forgejo whether a job was assigned.
	runner, err := fc.GetRunner(ctx, scope, er.Status.RunnerID)
	switch {
	case forgejo.IsNotFound(err):
		// Forgejo deletes ephemeral runners once their job is done; the
		// pod exits shortly after.
		log.V(1).Info("runner gone from Forgejo, waiting for the pod to exit")
	case err != nil:
		log.Error(err, "reading runner status from Forgejo")
	case runner.Status == "active" && er.Status.Phase != actionsv1alpha1.EphemeralRunnerRunning:
		if err := r.setPhase(ctx, &er, actionsv1alpha1.EphemeralRunnerRunning, "JobAssigned",
			"Forgejo assigned a job to the runner"); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: statusInterval(&er, time.Now())}, nil
}

// statusInterval is how long to wait before refreshing a live runner's
// Forgejo status.
func statusInterval(er *actionsv1alpha1.EphemeralRunner, now time.Time) time.Duration {
	if er.Spec.JobHandle != "" &&
		er.Status.Phase != actionsv1alpha1.EphemeralRunnerRunning &&
		now.Sub(er.CreationTimestamp.Time) < jobPickupWindow {
		return jobPickupInterval
	}
	return runnerStatusInterval
}

// ensureRegistration registers the runner once and returns its uuid. The
// credentials Secret is written before the status, and status is rebuilt
// from it, so a crash in between does not register a second runner.
func (r *EphemeralRunnerReconciler) ensureRegistration(
	ctx context.Context, er *actionsv1alpha1.EphemeralRunner, fc *forgejo.Client, scope forgejo.Scope,
) (string, error) {
	if er.Status.RunnerID != 0 {
		return er.Status.RunnerUUID, nil
	}

	var secret corev1.Secret
	err := r.Get(ctx, client.ObjectKeyFromObject(er), &secret)
	switch {
	case err == nil:
		id, perr := strconv.ParseInt(string(secret.Data[SecretKeyRunnerID]), 10, 64)
		if perr != nil {
			return "", fmt.Errorf("credentials Secret has a bad %s: %w", SecretKeyRunnerID, perr)
		}
		return string(secret.Data[SecretKeyUUID]), r.recordRegistration(ctx, er, id, string(secret.Data[SecretKeyUUID]))
	case !apierrors.IsNotFound(err):
		return "", err
	}

	// Before registering: a config that can't be built must not leave a
	// registration behind.
	config, cacheSecret, err := r.runnerFiles(ctx, er)
	if err != nil {
		return "", err
	}

	description := ManagedByPrefix + er.Namespace + "/" + er.Spec.ScaleSetName
	reg, err := fc.RegisterRunner(ctx, scope, er.Name, description, true)
	if err != nil {
		return "", err
	}
	secret = corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      er.Name,
			Namespace: er.Namespace,
			Labels: map[string]string{
				LabelScaleSet:        er.Spec.ScaleSetName,
				LabelEphemeralRunner: er.Name,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			SecretKeyToken:    []byte(reg.Token),
			SecretKeyUUID:     []byte(reg.UUID),
			SecretKeyRunnerID: []byte(strconv.FormatInt(reg.ID, 10)),
			SecretKeyConfig:   []byte(config),
		},
	}
	if cacheSecret != nil {
		secret.Data[SecretKeyCacheSecret] = cacheSecret
	}
	if err := controllerutil.SetControllerReference(er, &secret, r.Scheme); err != nil {
		return "", err
	}
	if err := r.Create(ctx, &secret); err != nil {
		// Don't leave a registration nobody knows about.
		if derr := fc.DeleteRunner(ctx, scope, reg.ID); derr != nil {
			logf.FromContext(ctx).Error(derr, "deleting runner after failing to store its credentials", "runnerId", reg.ID)
		}
		return "", fmt.Errorf("storing runner credentials: %w", err)
	}
	r.event(er, corev1.EventTypeNormal, "Registered", "Registered runner %d in Forgejo", reg.ID)
	return reg.UUID, r.recordRegistration(ctx, er, reg.ID, reg.UUID)
}

// runnerFiles returns the runner's config file and, when it uses a shared
// cache, the secret it signs cache requests with.
func (r *EphemeralRunnerReconciler) runnerFiles(
	ctx context.Context, er *actionsv1alpha1.EphemeralRunner,
) (string, []byte, error) {
	if er.Spec.Cache == nil {
		return runnerConfig(er), nil, nil
	}
	ref := er.Spec.Cache.SecretRef
	var s corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: er.Namespace, Name: ref.Name}, &s); err != nil {
		return "", nil, fmt.Errorf("reading cache Secret %q: %w", ref.Name, err)
	}
	cacheSecret := s.Data[ref.Key]
	if len(cacheSecret) == 0 {
		return "", nil, fmt.Errorf("cache Secret %q has no key %q", ref.Name, ref.Key)
	}
	config, err := runnerConfigWithCache(er.Spec.Config, er.Spec.Cache)
	if err != nil {
		return "", nil, err
	}
	return config, cacheSecret, nil
}

func (r *EphemeralRunnerReconciler) recordRegistration(
	ctx context.Context, er *actionsv1alpha1.EphemeralRunner, id int64, uuid string,
) error {
	er.Status.RunnerID = id
	er.Status.RunnerUUID = uuid
	er.Status.RunnerName = er.Name
	er.Status.Phase = actionsv1alpha1.EphemeralRunnerRegistered
	er.Status.Reason = "Registered"
	er.Status.Message = "registered in Forgejo"
	meta.RemoveStatusCondition(&er.Status.Conditions, "Degraded")
	return r.Status().Update(ctx, er)
}

func (r *EphemeralRunnerReconciler) createPod(ctx context.Context, er *actionsv1alpha1.EphemeralRunner, uuid string) error {
	pod := buildRunnerPod(er, uuid)
	if err := controllerutil.SetControllerReference(er, pod, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, pod); err != nil && !apierrors.IsAlreadyExists(err) {
		er.Status.Failures++
		_ = r.Status().Update(ctx, er)
		return fmt.Errorf("creating runner pod: %w", err)
	}
	er.Status.PodName = pod.Name
	return r.Status().Update(ctx, er)
}

// finalize deletes the Forgejo registration, then lets the object go.
func (r *EphemeralRunnerReconciler) finalize(ctx context.Context, er *actionsv1alpha1.EphemeralRunner) error {
	if !controllerutil.ContainsFinalizer(er, RunnerFinalizer) {
		return nil
	}
	if er.Status.RunnerID != 0 {
		fc, err := r.forgejoClient(ctx, er)
		switch {
		case apierrors.IsNotFound(err):
			// The token Secret is gone (namespace teardown): nothing left to
			// delete with. The scale set's orphan sweep is the safety net.
			logf.FromContext(ctx).Info("token Secret gone; leaving the Forgejo runner to the orphan sweep",
				"runnerId", er.Status.RunnerID)
		case err != nil:
			return err
		default:
			if err := fc.DeleteRunner(ctx, forgejoScope(er.Spec.Forgejo.Scope), er.Status.RunnerID); err != nil {
				return fmt.Errorf("deleting Forgejo runner %d: %w", er.Status.RunnerID, err)
			}
		}
	}
	controllerutil.RemoveFinalizer(er, RunnerFinalizer)
	return r.Update(ctx, er)
}

// fail records err on the status. With retry, the phase is kept and err is
// returned for backoff; without, the runner moves to Failed.
func (r *EphemeralRunnerReconciler) fail(
	ctx context.Context, er *actionsv1alpha1.EphemeralRunner, reason string, err error, retry bool,
) error {
	meta.SetStatusCondition(&er.Status.Conditions, metav1.Condition{
		Type: "Degraded", Status: metav1.ConditionTrue, Reason: reason, Message: err.Error(),
		ObservedGeneration: er.Generation,
	})
	if er.Status.Phase == "" {
		er.Status.Phase = actionsv1alpha1.EphemeralRunnerPending
	}
	if !retry {
		er.Status.Phase = actionsv1alpha1.EphemeralRunnerFailed
	}
	er.Status.Reason = reason
	er.Status.Message = err.Error()
	if uerr := r.Status().Update(ctx, er); uerr != nil {
		return uerr
	}
	if !retry {
		recordRunnerFinished(er)
	}
	r.event(er, corev1.EventTypeWarning, reason, "%s", err.Error())
	if retry {
		return err
	}
	return nil
}

func (r *EphemeralRunnerReconciler) setPhase(
	ctx context.Context, er *actionsv1alpha1.EphemeralRunner, phase actionsv1alpha1.EphemeralRunnerPhase,
	reason, message string,
) error {
	er.Status.Phase = phase
	er.Status.Reason = reason
	er.Status.Message = message
	if err := r.Status().Update(ctx, er); err != nil {
		return err
	}
	switch phase {
	case actionsv1alpha1.EphemeralRunnerRunning:
		recordJobStarted(er, time.Now())
	case actionsv1alpha1.EphemeralRunnerSucceeded, actionsv1alpha1.EphemeralRunnerFailed:
		recordRunnerFinished(er)
	}
	eventType := corev1.EventTypeNormal
	if phase == actionsv1alpha1.EphemeralRunnerFailed {
		eventType = corev1.EventTypeWarning
	}
	r.event(er, eventType, reason, "%s", message)
	return nil
}

func (r *EphemeralRunnerReconciler) forgejoClient(
	ctx context.Context, er *actionsv1alpha1.EphemeralRunner,
) (*forgejo.Client, error) {
	factory := r.NewForgejoClient
	if factory == nil {
		factory = NewForgejoClient
	}
	return factory(ctx, r.Client, er.Namespace, er.Spec.Forgejo)
}

func (r *EphemeralRunnerReconciler) event(obj runtime.Object, eventType, reason, format string, args ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(obj, nil, eventType, reason, reason, format, args...)
	}
}

// runnerTermination describes why the runner container ended.
func runnerTermination(pod *corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == RunnerContainerName && cs.State.Terminated != nil {
			t := cs.State.Terminated
			return fmt.Sprintf("runner exited with code %d (%s) %s", t.ExitCode, t.Reason, t.Message)
		}
	}
	if pod.Status.Message != "" {
		return pod.Status.Message
	}
	return "the runner pod failed"
}

// SetupWithManager sets up the controller with the Manager.
func (r *EphemeralRunnerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&actionsv1alpha1.EphemeralRunner{}).
		Owns(&corev1.Pod{}).
		Owns(&corev1.Secret{}).
		Named("ephemeralrunner").
		Complete(r)
}
