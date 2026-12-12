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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

var _ = Describe("RunnerScaleSet controller", func() {
	var (
		ctx        context.Context
		fake       *fakeForgejo
		reconciler *RunnerScaleSetReconciler
		namespace  string
		now        time.Time
	)

	newScaleSet := func(minRunners, maxRunners int32) *actionsv1alpha1.RunnerScaleSet {
		return &actionsv1alpha1.RunnerScaleSet{
			ObjectMeta: metav1.ObjectMeta{Name: "linux", Namespace: namespace},
			Spec: actionsv1alpha1.RunnerScaleSetSpec{
				RunnerTemplate: actionsv1alpha1.RunnerTemplate{
					Forgejo: actionsv1alpha1.ForgejoConfig{
						URL:            fake.URL,
						Scope:          actionsv1alpha1.ForgejoScope{Kind: actionsv1alpha1.ScopeInstance},
						TokenSecretRef: actionsv1alpha1.SecretKeyRef{Name: "forgejo-token"},
					},
					Labels: []string{"docker:docker://node:24"},
				},
				MinRunners: minRunners,
				MaxRunners: maxRunners,
			},
		}
	}

	job := func(id int64, handle string, runsOn ...string) forgejo.Job {
		if len(runsOn) == 0 {
			runsOn = []string{"docker"}
		}
		return forgejo.Job{ID: id, Handle: handle, Status: forgejo.JobStatusWaiting, RunsOn: runsOn}
	}

	reconcileSet := func(rss *actionsv1alpha1.RunnerScaleSet) reconcile.Result {
		res, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rss)})
		Expect(err).NotTo(HaveOccurred())
		return res
	}

	runners := func() []actionsv1alpha1.EphemeralRunner {
		var list actionsv1alpha1.EphemeralRunnerList
		Expect(k8sClient.List(ctx, &list, client.InNamespace(namespace))).To(Succeed())
		var live []actionsv1alpha1.EphemeralRunner
		for _, er := range list.Items {
			if er.DeletionTimestamp.IsZero() {
				live = append(live, er)
			}
		}
		return live
	}

	runnerHandles := func() []string {
		var out []string
		for _, er := range runners() {
			out = append(out, er.Spec.JobHandle)
		}
		return out
	}

	setPhase := func(name string, phase actionsv1alpha1.EphemeralRunnerPhase, runnerID int64) {
		er := &actionsv1alpha1.EphemeralRunner{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, er)).To(Succeed())
		er.Status.Phase = phase
		er.Status.RunnerID = runnerID
		Expect(k8sClient.Status().Update(ctx, er)).To(Succeed())
	}

	BeforeEach(func() {
		ctx = context.Background()
		fake = newFakeForgejo()
		DeferCleanup(fake.Close)
		now = time.Now()

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "rss-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		namespace = ns.Name
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "forgejo-token", Namespace: namespace},
			StringData: map[string]string{"token": "test-token"},
		})).To(Succeed())

		reconciler = &RunnerScaleSetReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Now: func() time.Time { return now },
		}
	})

	It("creates one runner per waiting job it can serve, bound to the job's handle", func() {
		rss := newScaleSet(0, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		fake.setJobs(job(1, "h-1"), job(2, "h-2"), job(3, "h-gpu", "docker", "gpu"))

		res := reconcileSet(rss)
		Expect(res.RequeueAfter).To(Equal(10 * time.Second))
		Expect(runnerHandles()).To(ConsistOf("h-1", "h-2"))

		er := runners()[0]
		Expect(er.Name).To(HavePrefix("linux-"))
		Expect(er.Spec.ScaleSetName).To(Equal("linux"))
		Expect(er.Spec.Labels).To(Equal(rss.Spec.Labels))
		Expect(er.Spec.Forgejo.URL).To(Equal(fake.URL))
		Expect(er.Labels).To(HaveKeyWithValue(LabelScaleSet, "linux"))
		Expect(metav1.IsControlledBy(&er, rss)).To(BeTrue())

		got := &actionsv1alpha1.RunnerScaleSet{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rss), got)).To(Succeed())
		Expect(got.Status.WaitingJobs).To(BeEquivalentTo(2))
		Expect(got.Status.CurrentRunners).To(BeEquivalentTo(2))
		Expect(meta.IsStatusConditionTrue(got.Status.Conditions, ConditionReady)).To(BeTrue())
	})

	It("does not create a second runner for the same job", func() {
		rss := newScaleSet(0, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		fake.setJobs(job(1, "h-1"))
		reconcileSet(rss)
		reconcileSet(rss)
		Expect(runners()).To(HaveLen(1))
	})

	It("stops at maxRunners, oldest jobs first", func() {
		rss := newScaleSet(0, 2)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		fake.setJobs(job(3, "h-3"), job(1, "h-1"), job(2, "h-2"))
		reconcileSet(rss)
		Expect(runnerHandles()).To(ConsistOf("h-1", "h-2"))
	})

	It("keeps minRunners idle runners", func() {
		rss := newScaleSet(2, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		reconcileSet(rss)
		var names []string
		for _, er := range runners() {
			Expect(er.Spec.JobHandle).To(BeEmpty())
			names = append(names, er.Name)
		}
		Expect(names).To(ConsistOf("linux-idle-0", "linux-idle-1"))
	})

	It("deletes runners that finished their job", func() {
		rss := newScaleSet(0, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		fake.setJobs(job(1, "h-1"))
		reconcileSet(rss)
		name := runners()[0].Name

		fake.setJobs()
		setPhase(name, actionsv1alpha1.EphemeralRunnerSucceeded, 0)
		reconcileSet(rss)
		Expect(runners()).To(BeEmpty())
	})

	It("deletes a bound runner that lost its job, but not one that is running it", func() {
		rss := newScaleSet(0, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		fake.setJobs(job(1, "h-lost"), job(2, "h-busy"))
		reconcileSet(rss)
		lost, busy := boundRunnerName("linux", "h-lost"), boundRunnerName("linux", "h-busy")
		lostID, busyID := fake.addRunner(lost, ""), fake.addRunner(busy, "")
		setPhase(lost, actionsv1alpha1.EphemeralRunnerRegistered, lostID)
		setPhase(busy, actionsv1alpha1.EphemeralRunnerRegistered, busyID)

		// Both jobs leave the queue. Forgejo says one runner is busy; its
		// EphemeralRunner just hasn't noticed yet.
		fake.setJobs()
		fake.setRunnerStatus(busyID, "active")

		By("waiting out the grace period first")
		reconcileSet(rss)
		Expect(runners()).To(HaveLen(2))

		now = now.Add(boundRunnerGrace + time.Second)
		reconcileSet(rss)
		Expect(runners()).To(HaveLen(1))
		Expect(runners()[0].Name).To(Equal(busy))
	})

	It("deletes orphaned registrations it made, and nothing else", func() {
		rss := newScaleSet(0, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		marker := ManagedByPrefix + namespace + "/linux"
		orphan := fake.addRunner("linux-gone", marker)
		other := fake.addRunner("static-runner", "")
		otherSet := fake.addRunner("other-x", ManagedByPrefix+namespace+"/other")

		reconcileSet(rss)
		Expect(fake.wasDeleted(orphan)).To(BeTrue())
		Expect(fake.wasDeleted(other)).To(BeFalse())
		Expect(fake.wasDeleted(otherSet)).To(BeFalse())
	})

	It("reports why Forgejo refused, and keeps polling", func() {
		rss := newScaleSet(0, 10)
		Expect(k8sClient.Create(ctx, rss)).To(Succeed())
		fake.setForbid(true)

		res := reconcileSet(rss)
		Expect(res.RequeueAfter).To(Equal(10 * time.Second))
		got := &actionsv1alpha1.RunnerScaleSet{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rss), got)).To(Succeed())
		cond := meta.FindStatusCondition(got.Status.Conditions, ConditionReady)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("owner of the scope"))
		Expect(runners()).To(BeEmpty())
	})

	It("rejects names too long for runner names", func() {
		rss := newScaleSet(0, 1)
		rss.Name = "a-scale-set-name-that-is-far-too-long-for-runners"
		Expect(k8sClient.Create(ctx, rss)).NotTo(Succeed())
	})
})
