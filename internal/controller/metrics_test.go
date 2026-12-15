package controller

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

func TestJobTracker(t *testing.T) {
	var tr jobTracker
	key := types.NamespacedName{Namespace: "ns", Name: "set"}
	t0 := planNow
	t1 := t0.Add(time.Minute)

	seen := tr.update(key, []forgejo.Job{waitingJob(1, "a"), waitingJob(2, "b")}, t0)
	if !seen["a"].Equal(t0) || !seen["b"].Equal(t0) {
		t.Fatalf("first poll: %v", seen)
	}

	// "a" keeps its first-seen time, "b" is gone, "c" is new; a running job
	// is not waiting.
	running := forgejo.Job{ID: 4, Handle: "d", Status: "running"}
	seen = tr.update(key, []forgejo.Job{waitingJob(1, "a"), waitingJob(3, "c"), running}, t1)
	if len(seen) != 2 || !seen["a"].Equal(t0) || !seen["c"].Equal(t1) {
		t.Fatalf("second poll: %v", seen)
	}

	// A job that comes back after going away counts from its return.
	seen = tr.update(key, []forgejo.Job{waitingJob(2, "b")}, t1)
	if !seen["b"].Equal(t1) {
		t.Fatalf("third poll: %v", seen)
	}

	tr.forget(key)
	if _, ok := tr.firstSeen[key]; ok {
		t.Fatal("forget kept the scale set")
	}
}

func TestRecordJobStarted(t *testing.T) {
	const ns = "metrics-job-started"
	created := planNow
	er := &actionsv1alpha1.EphemeralRunner{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns, CreationTimestamp: metav1.Time{Time: created},
			Annotations: map[string]string{
				AnnotationJobFirstSeen: created.Add(-2 * time.Minute).Format(time.RFC3339),
			},
		},
		Spec: actionsv1alpha1.EphemeralRunnerSpec{ScaleSetName: "set", JobHandle: "h"},
	}
	recordJobStarted(er, created.Add(30*time.Second))

	// An idle runner is not observed.
	idle := er.DeepCopy()
	idle.Spec.JobHandle = ""
	recordJobStarted(idle, created.Add(time.Hour))

	// Without the annotation, queue time counts from creation.
	bare := er.DeepCopy()
	bare.Annotations = nil
	recordJobStarted(bare, created.Add(10*time.Second))

	startup := histogram(t, runnerStartup.WithLabelValues(ns, "set"))
	if startup.count != 2 || startup.sum != 40 {
		t.Fatalf("startup = %+v, want 2 samples summing to 40s", startup)
	}
	queue := histogram(t, jobQueue.WithLabelValues(ns, "set"))
	if queue.count != 2 || queue.sum != 150+10 {
		t.Fatalf("queue = %+v, want 2 samples summing to 160s", queue)
	}
}

func TestRecordRunnerFinished(t *testing.T) {
	const ns = "metrics-finished"
	er := &actionsv1alpha1.EphemeralRunner{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns},
		Spec:       actionsv1alpha1.EphemeralRunnerSpec{ScaleSetName: "set"},
		Status: actionsv1alpha1.EphemeralRunnerStatus{
			Phase: actionsv1alpha1.EphemeralRunnerFailed, Reason: "RunnerFailed",
		},
	}
	recordRunnerFinished(er)
	recordRunnerFinished(er)
	if v := testutil.ToFloat64(runnersCompleted.WithLabelValues(ns, "set", "Failed", "RunnerFailed")); v != 2 {
		t.Fatalf("runners_completed_total = %v, want 2", v)
	}

	forgetScaleSetMetrics(types.NamespacedName{Namespace: ns, Name: "set"})
	if v := testutil.ToFloat64(runnersCompleted.WithLabelValues(ns, "set", "Failed", "RunnerFailed")); v != 0 {
		t.Fatalf("after forgetting the set: %v, want 0", v)
	}
}

func TestObserveForgejoRequest(t *testing.T) {
	before := testutil.ToFloat64(forgejoRequests.WithLabelValues("metrics_test_op", "error"))
	observeForgejoRequest("metrics_test_op", 0, time.Second)
	observeForgejoRequest("metrics_test_op", 404, time.Second)
	if v := testutil.ToFloat64(forgejoRequests.WithLabelValues("metrics_test_op", "error")); v != before+1 {
		t.Fatalf("error count = %v", v)
	}
	if v := testutil.ToFloat64(forgejoRequests.WithLabelValues("metrics_test_op", "404")); v != 1 {
		t.Fatalf("404 count = %v", v)
	}
}

type histogramValue struct {
	count uint64
	sum   float64
}

func histogram(t *testing.T, o prometheus.Observer) histogramValue {
	t.Helper()
	var m dto.Metric
	if err := o.(prometheus.Metric).Write(&m); err != nil {
		t.Fatal(err)
	}
	h := m.GetHistogram()
	return histogramValue{count: h.GetSampleCount(), sum: h.GetSampleSum()}
}

func TestStatusInterval(t *testing.T) {
	created := planNow
	er := &actionsv1alpha1.EphemeralRunner{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.Time{Time: created}},
		Spec:       actionsv1alpha1.EphemeralRunnerSpec{JobHandle: "h"},
		Status:     actionsv1alpha1.EphemeralRunnerStatus{Phase: actionsv1alpha1.EphemeralRunnerRegistered},
	}
	idle := er.DeepCopy()
	idle.Spec.JobHandle = ""
	running := er.DeepCopy()
	running.Status.Phase = actionsv1alpha1.EphemeralRunnerRunning

	for _, tc := range []struct {
		name string
		er   *actionsv1alpha1.EphemeralRunner
		age  time.Duration
		want time.Duration
	}{
		{"bound, waiting for its job", er, 5 * time.Second, jobPickupInterval},
		{"bound, past the pickup window", er, jobPickupWindow, runnerStatusInterval},
		{"bound, already running", running, 5 * time.Second, runnerStatusInterval},
		{"idle", idle, 5 * time.Second, runnerStatusInterval},
	} {
		if got := statusInterval(tc.er, created.Add(tc.age)); got != tc.want {
			t.Errorf("%s: statusInterval = %v, want %v", tc.name, got, tc.want)
		}
	}
}
