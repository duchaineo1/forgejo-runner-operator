package controller

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

var planNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func waitingJob(id int64, handle string) forgejo.Job {
	return forgejo.Job{ID: id, Handle: handle, Status: forgejo.JobStatusWaiting, RunsOn: []string{"docker"}}
}

func runnerFor(name, handle, hash string, phase actionsv1alpha1.EphemeralRunnerPhase, age time.Duration) *actionsv1alpha1.EphemeralRunner {
	return &actionsv1alpha1.EphemeralRunner{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.Time{Time: planNow.Add(-age)}},
		Spec:       actionsv1alpha1.EphemeralRunnerSpec{JobHandle: handle, TemplateHash: hash},
		Status:     actionsv1alpha1.EphemeralRunnerStatus{Phase: phase},
	}
}

func handles(jobs []forgejo.Job) []string {
	var out []string
	for _, j := range jobs {
		out = append(out, j.Handle)
	}
	return out
}

func names(ers []*actionsv1alpha1.EphemeralRunner) []string {
	var out []string
	for _, er := range ers {
		out = append(out, er.Name)
	}
	return out
}

func TestPlanScaleBindsWaitingJobsOldestFirstUpToMax(t *testing.T) {
	jobs := []forgejo.Job{waitingJob(3, "c"), waitingJob(1, "a"), waitingJob(2, "b"), waitingJob(4, "d")}
	runners := []*actionsv1alpha1.EphemeralRunner{
		runnerFor("r-a", "a", "h", actionsv1alpha1.EphemeralRunnerRegistered, time.Second),
	}
	p := planScale(jobs, runners, 0, 3, "h", planNow)

	if got := handles(p.BindJobs); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("BindJobs = %v, want [b c] (a is bound, max 3)", got)
	}
	if p.Waiting != 4 || p.Current != 1 {
		t.Errorf("Waiting=%d Current=%d", p.Waiting, p.Current)
	}
}

func TestPlanScaleIgnoresRunningJobsAndDuplicates(t *testing.T) {
	running := waitingJob(5, "e")
	running.Status = "running"
	jobs := []forgejo.Job{waitingJob(1, "a"), waitingJob(1, "a"), running}
	p := planScale(jobs, nil, 0, 10, "h", planNow)
	if got := handles(p.BindJobs); !slices.Equal(got, []string{"a"}) {
		t.Errorf("BindJobs = %v", got)
	}
}

func TestPlanScaleKeepsMinRunnersIdleWithinMax(t *testing.T) {
	runners := []*actionsv1alpha1.EphemeralRunner{
		runnerFor("idle-0", "", "h", actionsv1alpha1.EphemeralRunnerRegistered, time.Minute),
		runnerFor("busy", "", "h", actionsv1alpha1.EphemeralRunnerRunning, time.Minute),
	}
	if p := planScale(nil, runners, 3, 10, "h", planNow); p.NewIdle != 2 {
		t.Errorf("NewIdle = %d, want 2 (a running runner is not idle)", p.NewIdle)
	}
	if p := planScale(nil, runners, 3, 3, "h", planNow); p.NewIdle != 1 {
		t.Errorf("NewIdle = %d, want 1 (capped by max)", p.NewIdle)
	}
}

func TestPlanScaleDeletesFinishedRunners(t *testing.T) {
	runners := []*actionsv1alpha1.EphemeralRunner{
		runnerFor("ok", "a", "h", actionsv1alpha1.EphemeralRunnerSucceeded, time.Minute),
		runnerFor("failed-new", "b", "h", actionsv1alpha1.EphemeralRunnerFailed, time.Minute),
		runnerFor("failed-old", "c", "h", actionsv1alpha1.EphemeralRunnerFailed, 2*time.Hour),
	}
	p := planScale(nil, runners, 0, 10, "h", planNow)
	if got := names(p.Delete); !slices.Equal(got, []string{"ok", "failed-old"}) {
		t.Errorf("Delete = %v, want [ok failed-old] (failed runners are kept an hour)", got)
	}
	if p.Current != 0 {
		t.Errorf("Current = %d, finished runners don't count", p.Current)
	}
}

func TestPlanScaleReplacesOnlyIdleRunnersOnTemplateChange(t *testing.T) {
	runners := []*actionsv1alpha1.EphemeralRunner{
		runnerFor("idle-old", "", "old", actionsv1alpha1.EphemeralRunnerRegistered, time.Minute),
		runnerFor("busy-old", "", "old", actionsv1alpha1.EphemeralRunnerRunning, time.Minute),
		runnerFor("bound-old", "a", "old", actionsv1alpha1.EphemeralRunnerRegistered, time.Minute),
	}
	p := planScale([]forgejo.Job{waitingJob(1, "a")}, runners, 1, 10, "new", planNow)
	if got := names(p.Delete); !slices.Equal(got, []string{"idle-old"}) {
		t.Errorf("Delete = %v, want only the idle runner", got)
	}
	if p.NewIdle != 1 {
		t.Errorf("NewIdle = %d, want 1 to replace it", p.NewIdle)
	}
}

func TestPlanScaleChecksBoundRunnersWhoseJobStoppedWaiting(t *testing.T) {
	runners := []*actionsv1alpha1.EphemeralRunner{
		runnerFor("lost", "gone", "h", actionsv1alpha1.EphemeralRunnerRegistered, time.Minute),
		runnerFor("busy", "gone2", "h", actionsv1alpha1.EphemeralRunnerRunning, time.Minute),
		runnerFor("waiting", "a", "h", actionsv1alpha1.EphemeralRunnerRegistered, time.Minute),
	}
	p := planScale([]forgejo.Job{waitingJob(1, "a")}, runners, 0, 10, "h", planNow)
	if got := names(p.CheckBound); !slices.Equal(got, []string{"lost"}) {
		t.Errorf("CheckBound = %v, want [lost]", got)
	}
	if len(p.BindJobs) != 0 || p.Running != 1 {
		t.Errorf("BindJobs=%v Running=%d", handles(p.BindJobs), p.Running)
	}
}

func TestServable(t *testing.T) {
	names := labelNames([]string{"docker:docker://node:24", "ubuntu-latest:docker://x", "native:host", "docker:docker://dup"})
	if !slices.Equal(names, []string{"docker", "ubuntu-latest", "native"}) {
		t.Fatalf("labelNames = %v", names)
	}
	for _, tc := range []struct {
		runsOn []string
		want   bool
	}{
		{[]string{"docker"}, true},
		{[]string{"docker", "ubuntu-latest"}, true},
		{[]string{"docker", "gpu"}, false},
		{nil, false},
	} {
		if got := servable(forgejo.Job{RunsOn: tc.runsOn}, names); got != tc.want {
			t.Errorf("servable(%v) = %v", tc.runsOn, got)
		}
	}
}

func TestRunnerNames(t *testing.T) {
	if a, b := boundRunnerName("linux", "h1"), boundRunnerName("linux", "h1"); a != b || len(a) != len("linux-")+10 {
		t.Errorf("boundRunnerName not stable or wrong length: %s %s", a, b)
	}
	if boundRunnerName("linux", "h1") == boundRunnerName("linux", "h2") {
		t.Error("different handles share a name")
	}
	existing := []*actionsv1alpha1.EphemeralRunner{{ObjectMeta: metav1.ObjectMeta{Name: "linux-idle-1"}}}
	if got := idleRunnerNames("linux", existing, 2); !slices.Equal(got, []string{"linux-idle-0", "linux-idle-2"}) {
		t.Errorf("idleRunnerNames = %v", got)
	}
}
