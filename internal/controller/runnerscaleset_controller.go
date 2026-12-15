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
	"math"
	"net/http"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

const (
	// ConditionReady is True when Forgejo answers the scale set's queries.
	ConditionReady = "Ready"

	// boundRunnerGrace is how long a new bound runner may go without its job
	// before it is checked for having lost it: the time for Forgejo to hand
	// the job over and for the runner to report it.
	boundRunnerGrace = 30 * time.Second

	// orphanSweepInterval is how often runners registered by this scale set
	// but known to no EphemeralRunner are deleted from Forgejo.
	orphanSweepInterval = 10 * time.Minute

	defaultPollInterval = 3 * time.Second
)

// RunnerScaleSetReconciler keeps one EphemeralRunner per waiting job a
// RunnerScaleSet can serve, plus minRunners idle ones, up to maxRunners.
type RunnerScaleSetReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// NewForgejoClient defaults to NewForgejoClient.
	NewForgejoClient ForgejoClientFactory
	// Now defaults to time.Now.
	Now func() time.Time

	sweepMu   sync.Mutex
	lastSweep map[types.UID]time.Time

	jobs jobTracker
}

// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=runnerscalesets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=runnerscalesets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=runnerscalesets/finalizers,verbs=update
// +kubebuilder:rbac:groups=actions.duchaine.dev,resources=ephemeralrunners,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=services;persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete

// Reconcile polls Forgejo for waiting jobs and sizes the runner pool to them.
func (r *RunnerScaleSetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var rss actionsv1alpha1.RunnerScaleSet
	if err := r.Get(ctx, req.NamespacedName, &rss); err != nil {
		if apierrors.IsNotFound(err) {
			r.forget(req.NamespacedName)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Status is written with a merge patch: this controller is its only
	// writer, and EphemeralRunner events requeue the scale set often, so an
	// update with optimistic locking would mostly produce conflicts.
	statusBase := client.MergeFrom(rss.DeepCopy())
	if !rss.DeletionTimestamp.IsZero() {
		// EphemeralRunners are owned by the scale set: garbage collection
		// deletes them, and their finalizers deregister the runners.
		r.forget(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	poll := rss.Spec.PollInterval.Duration
	if poll <= 0 {
		poll = defaultPollInterval
	}

	// Before Forgejo is asked anything: the cache follows the spec even
	// while Forgejo is unreachable.
	cacheCond, err := r.reconcileCache(ctx, &rss)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cacheCond != nil {
		meta.SetStatusCondition(&rss.Status.Conditions, *cacheCond)
	} else {
		meta.RemoveStatusCondition(&rss.Status.Conditions, ConditionCacheReady)
	}

	fc, err := r.forgejoClient(ctx, &rss)
	if err != nil {
		return ctrl.Result{RequeueAfter: poll}, r.setNotReady(ctx, &rss, statusBase, "ForgejoUnavailable", err)
	}
	scope := forgejoScope(rss.Spec.Forgejo.Scope)
	names := labelNames(rss.Spec.Labels)

	jobs, err := fc.ListJobs(ctx, scope, names)
	if err != nil {
		return ctrl.Result{RequeueAfter: poll}, r.setNotReady(ctx, &rss, statusBase, "ListJobsFailed", explainAPIError(err))
	}
	servableJobs := jobs[:0]
	for _, j := range jobs {
		if servable(j, names) {
			servableJobs = append(servableJobs, j)
		}
	}
	now := r.now()
	firstSeen := r.jobs.update(req.NamespacedName, servableJobs, now)

	runners, err := r.listRunners(ctx, &rss)
	if err != nil {
		return ctrl.Result{}, err
	}
	hash := templateHash(&rss.Spec.RunnerTemplate, runnerCacheRef(&rss))
	plan := planScale(servableJobs, runners, int(rss.Spec.MinRunners), int(rss.Spec.MaxRunners), hash, now)

	for _, er := range plan.Delete {
		if err := r.Delete(ctx, er); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	for _, er := range plan.CheckBound {
		lost, err := r.lostItsJob(ctx, fc, scope, er, now)
		if err != nil {
			log.Error(err, "checking whether a runner lost its job", "ephemeralRunner", er.Name)
			continue
		}
		if lost {
			log.Info("deleting runner whose job is gone or was taken by another runner",
				"ephemeralRunner", er.Name, "jobId", er.Spec.JobID)
			if err := r.Delete(ctx, er); client.IgnoreNotFound(err) != nil {
				return ctrl.Result{}, err
			}
		}
	}
	for _, j := range plan.BindJobs {
		if err := r.createRunner(ctx, &rss, boundRunnerName(rss.Name, j.Handle), hash, j.Handle, j.ID,
			firstSeen[j.Handle]); err != nil {
			return ctrl.Result{}, err
		}
	}
	for _, name := range idleRunnerNames(rss.Name, runners, plan.NewIdle) {
		if err := r.createRunner(ctx, &rss, name, hash, "", 0, time.Time{}); err != nil {
			return ctrl.Result{}, err
		}
	}

	if r.sweepDue(rss.UID, now) {
		if err := r.sweepOrphans(ctx, fc, scope, &rss, runners); err != nil {
			log.Error(err, "sweeping orphaned runner registrations")
		}
	}

	created := len(plan.BindJobs) + plan.NewIdle
	rss.Status.WaitingJobs = clampInt32(plan.Waiting)
	rss.Status.CurrentRunners = clampInt32(plan.Current + created)
	rss.Status.RunningRunners = clampInt32(plan.Running)
	rss.Status.IdleRunners = rss.Status.CurrentRunners - rss.Status.RunningRunners
	rss.Status.LastPollTime = &metav1.Time{Time: now}
	rss.Status.ObservedGeneration = rss.Generation
	meta.SetStatusCondition(&rss.Status.Conditions, metav1.Condition{
		Type: ConditionReady, Status: metav1.ConditionTrue, Reason: "Polling",
		Message: "Forgejo answers job queries", ObservedGeneration: rss.Generation,
	})
	if err := r.Status().Patch(ctx, &rss, statusBase); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	recordScaleSetStatus(&rss)
	setScaleSetReady(&rss, true)
	return ctrl.Result{RequeueAfter: poll}, nil
}

// lostItsJob reports whether a bound runner, whose job is no longer waiting,
// will never run it: it is not busy in Forgejo, and has had time to start.
func (r *RunnerScaleSetReconciler) lostItsJob(
	ctx context.Context, fc *forgejo.Client, scope forgejo.Scope,
	er *actionsv1alpha1.EphemeralRunner, now time.Time,
) (bool, error) {
	if now.Sub(er.CreationTimestamp.Time) < boundRunnerGrace || er.Status.RunnerID == 0 {
		return false, nil
	}
	runner, err := fc.GetRunner(ctx, scope, er.Status.RunnerID)
	switch {
	case forgejo.IsNotFound(err):
		// Forgejo deletes an ephemeral runner after its job: done.
		return true, nil
	case err != nil:
		return false, err
	}
	return runner.Status != "active", nil
}

// createRunner creates an EphemeralRunner with a deterministic name, so a
// reconcile working from a stale cache can't create a second runner for the
// same job or idle slot: the second create fails with AlreadyExists.
// firstSeen, when set, is when the job was first seen waiting.
func (r *RunnerScaleSetReconciler) createRunner(
	ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet, name, hash, handle string, jobID int64,
	firstSeen time.Time,
) error {
	er := &actionsv1alpha1.EphemeralRunner{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: rss.Namespace,
			Labels: map[string]string{
				LabelScaleSet:     rss.Name,
				LabelTemplateHash: hash,
			},
		},
		Spec: actionsv1alpha1.EphemeralRunnerSpec{
			RunnerTemplate: *rss.Spec.RunnerTemplate.DeepCopy(),
			ScaleSetName:   rss.Name,
			JobHandle:      handle,
			JobID:          jobID,
			TemplateHash:   hash,
			Cache:          runnerCacheRef(rss),
		},
	}
	if !firstSeen.IsZero() {
		er.Annotations = map[string]string{AnnotationJobFirstSeen: firstSeen.UTC().Format(time.RFC3339)}
	}
	if err := controllerutil.SetControllerReference(rss, er, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, er); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating EphemeralRunner: %w", err)
	}
	return nil
}

func (r *RunnerScaleSetReconciler) listRunners(
	ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet,
) ([]*actionsv1alpha1.EphemeralRunner, error) {
	var list actionsv1alpha1.EphemeralRunnerList
	if err := r.List(ctx, &list, client.InNamespace(rss.Namespace),
		client.MatchingLabels{LabelScaleSet: rss.Name}); err != nil {
		return nil, err
	}
	out := make([]*actionsv1alpha1.EphemeralRunner, 0, len(list.Items))
	for i := range list.Items {
		if metav1.IsControlledBy(&list.Items[i], rss) {
			out = append(out, &list.Items[i])
		}
	}
	return out, nil
}

// sweepOrphans deletes runners this scale set registered that no
// EphemeralRunner knows about, e.g. after a crash between registering and
// recording the runner. Runners are named after their EphemeralRunner, and
// the EphemeralRunner exists before its runner is registered, so a runner
// whose name matches a live EphemeralRunner is never an orphan.
func (r *RunnerScaleSetReconciler) sweepOrphans(
	ctx context.Context, fc *forgejo.Client, scope forgejo.Scope,
	rss *actionsv1alpha1.RunnerScaleSet, runners []*actionsv1alpha1.EphemeralRunner,
) error {
	known := map[string]bool{}
	for _, er := range runners {
		known[er.Name] = true
	}
	registered, err := fc.ListRunners(ctx, scope)
	if err != nil {
		return err
	}
	marker := ManagedByPrefix + rss.Namespace + "/" + rss.Name
	for _, rn := range registered {
		if rn.Description != marker || known[rn.Name] {
			continue
		}
		logf.FromContext(ctx).Info("deleting orphaned runner registration", "runnerId", rn.ID, "name", rn.Name)
		if err := fc.DeleteRunner(ctx, scope, rn.ID); err != nil {
			return err
		}
	}
	return nil
}

func (r *RunnerScaleSetReconciler) sweepDue(uid types.UID, now time.Time) bool {
	r.sweepMu.Lock()
	defer r.sweepMu.Unlock()
	if r.lastSweep == nil {
		r.lastSweep = map[types.UID]time.Time{}
	}
	if last, ok := r.lastSweep[uid]; ok && now.Sub(last) < orphanSweepInterval {
		return false
	}
	r.lastSweep[uid] = now
	return true
}

func (r *RunnerScaleSetReconciler) setNotReady(
	ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet, base client.Patch, reason string, cause error,
) error {
	// Not an error log: this is an expected state (Forgejo down, a token
	// Secret not synced yet), retried every poll and reported in the Ready
	// condition. Error logs come with a stack trace, which buried the cause.
	logf.FromContext(ctx).Info("Forgejo unavailable, will retry", "reason", reason, "cause", cause.Error())
	meta.SetStatusCondition(&rss.Status.Conditions, metav1.Condition{
		Type: ConditionReady, Status: metav1.ConditionFalse, Reason: reason,
		Message: cause.Error(), ObservedGeneration: rss.Generation,
	})
	rss.Status.ObservedGeneration = rss.Generation
	setScaleSetReady(rss, false)
	if err := r.Status().Patch(ctx, rss, base); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	// Retried on the poll interval, not with error backoff.
	return nil
}

// explainAPIError adds what to do about the Forgejo errors people hit first.
func explainAPIError(err error) error {
	var apiErr *forgejo.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w (the token is invalid or expired)", err)
	case http.StatusForbidden:
		return fmt.Errorf("%w (Forgejo only lets the owner of the scope manage its runners: "+
			"use a token of the repository or organization owner, or of a site administrator for Instance scope)", err)
	}
	return err
}

func (r *RunnerScaleSetReconciler) forgejoClient(
	ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet,
) (*forgejo.Client, error) {
	factory := r.NewForgejoClient
	if factory == nil {
		factory = NewForgejoClient
	}
	return factory(ctx, r.Client, rss.Namespace, rss.Spec.Forgejo)
}

// forget drops what is kept in memory about a deleted scale set.
func (r *RunnerScaleSetReconciler) forget(key types.NamespacedName) {
	r.jobs.forget(key)
	forgetScaleSetMetrics(key)
}

func (r *RunnerScaleSetReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// clampInt32 converts a count for status, saturating instead of overflowing.
func clampInt32(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < 0 {
		return 0
	}
	return int32(n)
}

// SetupWithManager sets up the controller with the Manager.
func (r *RunnerScaleSetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		// Only spec changes (and deletion, which bumps the generation): the
		// status written after every poll must not trigger another poll.
		For(&actionsv1alpha1.RunnerScaleSet{},
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&actionsv1alpha1.EphemeralRunner{}).
		Named("runnerscaleset").
		Complete(r)
}
