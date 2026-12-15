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
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

// The operator's own metrics, served with controller-runtime's on the
// manager's metrics endpoint. Documented in docs/metrics.md.
const (
	metricsNamespace  = "forgejo_runner_operator"
	scaleSetSubsystem = "scaleset"
)

// Metric label names.
const (
	metricLabelNamespace = "namespace"
	metricLabelScaleSet  = "scaleset"
)

// AnnotationJobFirstSeen records on a bound EphemeralRunner when the scale set
// first saw its job waiting, so queue time can be measured when the job starts.
const AnnotationJobFirstSeen = "actions.duchaine.dev/job-first-seen"

var (
	scaleSetLabels = []string{metricLabelNamespace, metricLabelScaleSet}

	scaleSetWaitingJobs = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricsNamespace, Subsystem: scaleSetSubsystem, Name: "waiting_jobs",
		Help: "Jobs waiting in Forgejo that the scale set can serve.",
	}, scaleSetLabels)
	scaleSetRunners = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricsNamespace, Subsystem: scaleSetSubsystem, Name: "runners",
		Help: "The scale set's runners, by state: idle (started, no job yet) or running.",
	}, append(scaleSetLabels, "state"))
	scaleSetMinRunners = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricsNamespace, Subsystem: scaleSetSubsystem, Name: "min_runners",
		Help: "The scale set's minRunners.",
	}, scaleSetLabels)
	scaleSetMaxRunners = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricsNamespace, Subsystem: scaleSetSubsystem, Name: "max_runners",
		Help: "The scale set's maxRunners.",
	}, scaleSetLabels)
	scaleSetReady = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricsNamespace, Subsystem: scaleSetSubsystem, Name: "ready",
		Help: "1 when the scale set's last poll of Forgejo succeeded, 0 otherwise.",
	}, scaleSetLabels)

	runnersCompleted = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: metricsNamespace, Name: "runners_completed_total",
		Help: "EphemeralRunners that finished, by phase (Succeeded, Failed) and reason.",
	}, append(scaleSetLabels, "phase", "reason"))
	runnerStartup = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: metricsNamespace, Name: "runner_startup_seconds",
		Help: "For runners created for a job: time from the EphemeralRunner's " +
			"creation until Forgejo reports the runner busy with the job.",
		Buckets: []float64{1, 2, 3, 5, 7.5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300, 600},
	}, scaleSetLabels)
	jobQueue = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: metricsNamespace, Name: "job_queue_seconds",
		Help: "Time from the scale set first seeing a job waiting until a runner " +
			"it created starts the job.",
		Buckets: []float64{1, 2, 3, 5, 7.5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300, 600, 1200, 1800, 3600},
	}, scaleSetLabels)

	forgejoRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: metricsNamespace, Subsystem: "forgejo", Name: "requests_total",
		Help: "Forgejo API calls, by operation and HTTP status code (\"error\" when no answer came).",
	}, []string{"operation", "code"})
	forgejoRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: metricsNamespace, Subsystem: "forgejo", Name: "request_duration_seconds",
		Help:    "Forgejo API call latency, by operation.",
		Buckets: prometheus.DefBuckets,
	}, []string{"operation"})

	// The vectors labelled by scale set, cleared when one is deleted.
	scaleSetVecs = []interface {
		DeletePartialMatch(prometheus.Labels) int
	}{
		scaleSetWaitingJobs, scaleSetRunners, scaleSetMinRunners, scaleSetMaxRunners,
		scaleSetReady, runnersCompleted, runnerStartup, jobQueue,
	}
)

func init() {
	ctrlmetrics.Registry.MustRegister(
		scaleSetWaitingJobs, scaleSetRunners, scaleSetMinRunners, scaleSetMaxRunners, scaleSetReady,
		runnersCompleted, runnerStartup, jobQueue,
		forgejoRequests, forgejoRequestDuration,
	)
}

// observeForgejoRequest is the forgejo.Observer of every client the
// operator builds.
func observeForgejoRequest(op string, code int, d time.Duration) {
	label := "error"
	if code != 0 {
		label = strconv.Itoa(code)
	}
	forgejoRequests.WithLabelValues(op, label).Inc()
	forgejoRequestDuration.WithLabelValues(op).Observe(d.Seconds())
}

var _ forgejo.Observer = observeForgejoRequest

// recordScaleSetStatus publishes a scale set's status counts and limits.
func recordScaleSetStatus(rss *actionsv1alpha1.RunnerScaleSet) {
	ns, name := rss.Namespace, rss.Name
	scaleSetWaitingJobs.WithLabelValues(ns, name).Set(float64(rss.Status.WaitingJobs))
	scaleSetRunners.WithLabelValues(ns, name, "idle").Set(float64(rss.Status.IdleRunners))
	scaleSetRunners.WithLabelValues(ns, name, "running").Set(float64(rss.Status.RunningRunners))
	scaleSetMinRunners.WithLabelValues(ns, name).Set(float64(rss.Spec.MinRunners))
	scaleSetMaxRunners.WithLabelValues(ns, name).Set(float64(rss.Spec.MaxRunners))
}

func setScaleSetReady(rss *actionsv1alpha1.RunnerScaleSet, ready bool) {
	v := 0.0
	if ready {
		v = 1
	}
	scaleSetReady.WithLabelValues(rss.Namespace, rss.Name).Set(v)
}

// forgetScaleSetMetrics drops every series of a deleted scale set, so it
// doesn't keep reporting its last values.
func forgetScaleSetMetrics(key types.NamespacedName) {
	labels := prometheus.Labels{metricLabelNamespace: key.Namespace, metricLabelScaleSet: key.Name}
	for _, v := range scaleSetVecs {
		v.DeletePartialMatch(labels)
	}
}

// recordRunnerFinished counts an EphemeralRunner reaching a final phase.
func recordRunnerFinished(er *actionsv1alpha1.EphemeralRunner) {
	runnersCompleted.WithLabelValues(er.Namespace, er.Spec.ScaleSetName,
		string(er.Status.Phase), er.Status.Reason).Inc()
}

// recordJobStarted observes the startup and queue times of a runner created
// for a job, as it is seen starting it.
func recordJobStarted(er *actionsv1alpha1.EphemeralRunner, now time.Time) {
	if er.Spec.JobHandle == "" {
		// An idle runner: how long it waited for a job says nothing about
		// how fast the operator is.
		return
	}
	ns, name := er.Namespace, er.Spec.ScaleSetName
	created := er.CreationTimestamp.Time
	runnerStartup.WithLabelValues(ns, name).Observe(now.Sub(created).Seconds())

	firstSeen := created
	if s, ok := er.Annotations[AnnotationJobFirstSeen]; ok {
		if t, err := time.Parse(time.RFC3339, s); err == nil && t.Before(created) {
			firstSeen = t
		}
	}
	jobQueue.WithLabelValues(ns, name).Observe(now.Sub(firstSeen).Seconds())
}

// jobTracker remembers when each scale set first saw each waiting job. It
// lives in memory: after a restart, queue time counts from the first poll.
type jobTracker struct {
	mu        sync.Mutex
	firstSeen map[types.NamespacedName]map[string]time.Time
}

// update records the handles waiting now, forgets the ones that no longer
// are, and returns when each waiting handle was first seen.
func (t *jobTracker) update(key types.NamespacedName, waiting []forgejo.Job, now time.Time) map[string]time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.firstSeen == nil {
		t.firstSeen = map[types.NamespacedName]map[string]time.Time{}
	}
	prev := t.firstSeen[key]
	cur := make(map[string]time.Time, len(waiting))
	for _, j := range waiting {
		if j.Status != forgejo.JobStatusWaiting || j.Handle == "" {
			continue
		}
		if seen, ok := prev[j.Handle]; ok {
			cur[j.Handle] = seen
		} else {
			cur[j.Handle] = now
		}
	}
	t.firstSeen[key] = cur
	return cur
}

func (t *jobTracker) forget(key types.NamespacedName) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.firstSeen, key)
}
