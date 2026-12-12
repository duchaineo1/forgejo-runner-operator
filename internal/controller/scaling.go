package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

// failedRunnerRetention is how long Failed EphemeralRunners stay around to be
// inspected before the scale set deletes them.
const failedRunnerRetention = time.Hour

// labelNames returns the names of forgejo-runner labels ("name:scheme://…").
func labelNames(labels []string) []string {
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		name, _, _ := strings.Cut(l, ":")
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// servable reports whether every runs-on label of job is one of names.
func servable(job forgejo.Job, names []string) bool {
	if len(job.RunsOn) == 0 {
		return false
	}
	for _, l := range job.RunsOn {
		if !slices.Contains(names, l) {
			return false
		}
	}
	return true
}

// boundRunnerName names the runner for one job attempt.
func boundRunnerName(scaleSet, handle string) string {
	sum := sha256.Sum256([]byte(handle))
	return scaleSet + "-" + hex.EncodeToString(sum[:])[:10]
}

// idleRunnerNames returns n free idle-slot names ("<set>-idle-<i>"), skipping
// slots any existing runner (even one being deleted) still holds.
func idleRunnerNames(scaleSet string, runners []*actionsv1alpha1.EphemeralRunner, n int) []string {
	taken := map[string]bool{}
	for _, er := range runners {
		taken[er.Name] = true
	}
	var names []string
	for i := 0; len(names) < n; i++ {
		name := fmt.Sprintf("%s-idle-%d", scaleSet, i)
		if !taken[name] {
			names = append(names, name)
		}
	}
	return names
}

// templateHash identifies the runner settings an EphemeralRunner was built from.
func templateHash(t *actionsv1alpha1.RunnerTemplate, cache *actionsv1alpha1.RunnerCacheRef) string {
	b, _ := json.Marshal(t)
	if cache != nil {
		// Only when set, so turning the cache on doesn't change the hash
		// of sets without one.
		c, _ := json.Marshal(cache)
		b = append(b, c...)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:10]
}

func finished(er *actionsv1alpha1.EphemeralRunner) bool {
	return er.Status.Phase == actionsv1alpha1.EphemeralRunnerSucceeded ||
		er.Status.Phase == actionsv1alpha1.EphemeralRunnerFailed
}

// scalePlan is what one reconcile of a RunnerScaleSet should change.
type scalePlan struct {
	// BindJobs are waiting jobs that get a new runner bound to their handle.
	BindJobs []forgejo.Job
	// NewIdle is how many handle-less runners to add for minRunners.
	NewIdle int
	// Delete are runners to remove now: finished ones, and idle ones built
	// from an outdated template.
	Delete []*actionsv1alpha1.EphemeralRunner
	// CheckBound are bound runners whose job is no longer waiting and that
	// have not reported running it. They may have lost their job to another
	// runner, or it was cancelled; the caller asks Forgejo before deleting.
	CheckBound []*actionsv1alpha1.EphemeralRunner

	// For status.
	Waiting, Current, Idle, Running int
}

// planScale decides how a scale set moves towards its waiting jobs. jobs must
// already be filtered to the ones the set can serve.
func planScale(
	jobs []forgejo.Job, runners []*actionsv1alpha1.EphemeralRunner,
	minRunners, maxRunners int, hash string, now time.Time,
) scalePlan {
	var p scalePlan

	waiting := map[string]bool{}
	var waitingJobs []forgejo.Job
	for _, j := range jobs {
		if j.Status == forgejo.JobStatusWaiting && j.Handle != "" && !waiting[j.Handle] {
			waiting[j.Handle] = true
			waitingJobs = append(waitingJobs, j)
		}
	}
	p.Waiting = len(waitingJobs)
	// Oldest job first, so a capped set works through the queue in order.
	slices.SortFunc(waitingJobs, func(a, b forgejo.Job) int { return int(a.ID - b.ID) })

	bound := map[string]bool{}
	active, idle := 0, 0
	for _, er := range runners {
		if !er.DeletionTimestamp.IsZero() {
			continue
		}
		if finished(er) {
			keep := er.Status.Phase == actionsv1alpha1.EphemeralRunnerFailed &&
				now.Sub(er.CreationTimestamp.Time) < failedRunnerRetention
			if !keep {
				p.Delete = append(p.Delete, er)
			}
			continue
		}
		running := er.Status.Phase == actionsv1alpha1.EphemeralRunnerRunning
		switch {
		case running:
			p.Running++
		case er.Spec.JobHandle == "" && er.Spec.TemplateHash != hash:
			// An idle runner from an old template: replace it.
			p.Delete = append(p.Delete, er)
			continue
		case er.Spec.JobHandle == "":
			idle++
		case !waiting[er.Spec.JobHandle]:
			p.CheckBound = append(p.CheckBound, er)
		}
		if er.Spec.JobHandle != "" {
			bound[er.Spec.JobHandle] = true
		}
		active++
	}
	p.Idle = idle
	p.Current = active

	free := maxRunners - active
	for _, j := range waitingJobs {
		if free <= 0 {
			break
		}
		if !bound[j.Handle] {
			p.BindJobs = append(p.BindJobs, j)
			free--
		}
	}
	if need := minRunners - idle; need > 0 {
		p.NewIdle = min(need, max(free, 0))
	}
	return p
}
