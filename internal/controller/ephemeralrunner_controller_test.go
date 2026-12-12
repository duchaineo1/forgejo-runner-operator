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
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
)

var _ = Describe("EphemeralRunner controller", func() {
	var (
		ctx        context.Context
		fake       *fakeForgejo
		reconciler *EphemeralRunnerReconciler
		namespace  string
	)

	newRunner := func(name, handle string) *actionsv1alpha1.EphemeralRunner {
		return &actionsv1alpha1.EphemeralRunner{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: actionsv1alpha1.EphemeralRunnerSpec{
				RunnerTemplate: actionsv1alpha1.RunnerTemplate{
					Forgejo: actionsv1alpha1.ForgejoConfig{
						URL:            fake.URL,
						Scope:          actionsv1alpha1.ForgejoScope{Kind: actionsv1alpha1.ScopeInstance},
						TokenSecretRef: actionsv1alpha1.SecretKeyRef{Name: "forgejo-token"},
					},
					Labels: []string{"docker:docker://node:24"},
				},
				ScaleSetName: "linux",
				JobHandle:    handle,
				JobID:        42,
				TemplateHash: "abc",
			},
		}
	}

	reconcileRunner := func(er *actionsv1alpha1.EphemeralRunner) (reconcile.Result, error) {
		return reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(er)})
	}

	get := func(er *actionsv1alpha1.EphemeralRunner) *actionsv1alpha1.EphemeralRunner {
		out := &actionsv1alpha1.EphemeralRunner{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(er), out)).To(Succeed())
		return out
	}

	// setPodPhase stands in for the kubelet, which envtest does not run.
	setPodPhase := func(er *actionsv1alpha1.EphemeralRunner, phase corev1.PodPhase, exitCode int32) {
		pod := &corev1.Pod{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(er), pod)).To(Succeed())
		pod.Status.Phase = phase
		if phase == corev1.PodSucceeded || phase == corev1.PodFailed {
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
				Name:  RunnerContainerName,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exitCode, Reason: "Completed"}},
			}}
		}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	}

	BeforeEach(func() {
		ctx = context.Background()
		fake = newFakeForgejo()
		DeferCleanup(fake.Close)

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "er-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		namespace = ns.Name
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "forgejo-token", Namespace: namespace},
			StringData: map[string]string{"token": "test-token"},
		})).To(Succeed())

		reconciler = &EphemeralRunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
	})

	It("registers an ephemeral runner, stores its credentials and starts a pod bound to the job", func() {
		er := newRunner("linux-abcde", "handle-1")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())

		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		got := get(er)
		Expect(got.Finalizers).To(ContainElement(RunnerFinalizer))
		Expect(got.Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerRegistered))
		Expect(got.Status.RunnerID).To(BeEquivalentTo(1))
		Expect(got.Status.RunnerUUID).To(Equal("uuid-1"))
		Expect(got.Status.PodName).To(Equal(er.Name))

		rn, ok := fake.runner(1)
		Expect(ok).To(BeTrue())
		Expect(rn.Ephemeral).To(BeTrue())
		Expect(rn.Name).To(Equal(er.Name))
		Expect(rn.Description).To(Equal(ManagedByPrefix + namespace + "/linux"))

		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(er), secret)).To(Succeed())
		Expect(string(secret.Data[SecretKeyToken])).To(Equal("token-1"))
		Expect(secret.OwnerReferences).To(HaveLen(1))

		pod := &corev1.Pod{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(er), pod)).To(Succeed())
		Expect(pod.OwnerReferences).To(HaveLen(1))
		runner := findRunnerContainer(pod.Spec.Containers)
		Expect(runner).NotTo(BeNil())
		cmd := strings.Join(runner.Command, " ")
		Expect(cmd).To(ContainSubstring("one-job --url " + fake.URL + " --uuid uuid-1"))
		Expect(cmd).To(ContainSubstring("--handle handle-1 --wait"))
		Expect(cmd).NotTo(ContainSubstring("token-1"), "the token must not be in the pod spec")
	})

	It("gives a runner the shared cache settings and secret", func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "linux-cache", Namespace: namespace},
			StringData: map[string]string{CacheSecretKey: "shared-secret"},
		})).To(Succeed())
		er := newRunner("linux-cached", "handle-1")
		er.Spec.Config = "runner:\n  timeout: 1h\n"
		er.Spec.Cache = &actionsv1alpha1.RunnerCacheRef{
			URL:       "http://linux-cache." + namespace + ".svc:4000",
			SecretRef: actionsv1alpha1.SecretKeyRef{Name: "linux-cache", Key: CacheSecretKey},
		}
		Expect(k8sClient.Create(ctx, er)).To(Succeed())

		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(er), secret)).To(Succeed())
		Expect(string(secret.Data[SecretKeyCacheSecret])).To(Equal("shared-secret"))
		config := string(secret.Data[SecretKeyConfig])
		Expect(config).To(ContainSubstring("external_server: http://linux-cache." + namespace + ".svc:4000"))
		Expect(config).To(ContainSubstring("secret_url: file:/run/forgejo-runner/cache-secret"))
		Expect(config).To(ContainSubstring("timeout: 1h"))
		Expect(config).NotTo(ContainSubstring("shared-secret"), "the secret is read from a file, not written in the config")
	})

	It("fails without registering when the config can't take the cache settings", func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "linux-cache", Namespace: namespace},
			StringData: map[string]string{CacheSecretKey: "shared-secret"},
		})).To(Succeed())
		er := newRunner("linux-badcfg", "")
		er.Spec.Config = "runner: [unclosed"
		er.Spec.Cache = &actionsv1alpha1.RunnerCacheRef{
			URL:       "http://linux-cache:4000",
			SecretRef: actionsv1alpha1.SecretKeyRef{Name: "linux-cache", Key: CacheSecretKey},
		}
		Expect(k8sClient.Create(ctx, er)).To(Succeed())

		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred(), "a permanent failure is recorded, not retried")
		got := get(er)
		Expect(got.Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerFailed))
		Expect(got.Status.Reason).To(Equal("InvalidConfig"))
		_, registered := fake.runner(1)
		Expect(registered).To(BeFalse())
	})

	It("waits for the cache Secret without registering", func() {
		er := newRunner("linux-nocache", "")
		er.Spec.Cache = &actionsv1alpha1.RunnerCacheRef{
			URL:       "http://linux-cache:4000",
			SecretRef: actionsv1alpha1.SecretKeyRef{Name: "linux-cache", Key: CacheSecretKey},
		}
		Expect(k8sClient.Create(ctx, er)).To(Succeed())

		_, err := reconcileRunner(er)
		Expect(err).To(MatchError(ContainSubstring(`reading cache Secret "linux-cache"`)))
		Expect(get(er).Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerPending))
		_, registered := fake.runner(1)
		Expect(registered).To(BeFalse())
	})

	It("does not register twice when the status write was lost", func() {
		er := newRunner("linux-lost1", "")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		// Forget the registration in status, as if the update had failed.
		got := get(er)
		got.Status = actionsv1alpha1.EphemeralRunnerStatus{}
		Expect(k8sClient.Status().Update(ctx, got)).To(Succeed())

		_, err = reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.registered()).To(Equal(1))
		Expect(get(er).Status.RunnerID).To(BeEquivalentTo(1))
	})

	It("tracks the job through Running to Succeeded", func() {
		er := newRunner("linux-run01", "handle-2")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		setPodPhase(er, corev1.PodRunning, 0)
		fake.setRunnerStatus(1, "active")
		res, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(get(er).Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerRunning))

		setPodPhase(er, corev1.PodSucceeded, 0)
		_, err = reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		Expect(get(er).Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerSucceeded))
	})

	It("marks the runner Failed when the runner exits non-zero", func() {
		er := newRunner("linux-fail1", "handle-3")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		setPodPhase(er, corev1.PodFailed, 3)
		_, err = reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		got := get(er)
		Expect(got.Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerFailed))
		Expect(got.Status.Message).To(ContainSubstring("code 3"))
	})

	It("marks the runner Failed when its pod disappears", func() {
		er := newRunner("linux-gone1", "handle-4")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: er.Name, Namespace: namespace}})).To(Succeed())
		_, err = reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		Expect(get(er).Status.Reason).To(Equal("PodDeleted"))
	})

	It("deletes the Forgejo registration on deletion", func() {
		er := newRunner("linux-del01", "handle-5")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Delete(ctx, er)).To(Succeed())
		_, err = reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.wasDeleted(1)).To(BeTrue())
		err = k8sClient.Get(ctx, client.ObjectKeyFromObject(er), &actionsv1alpha1.EphemeralRunner{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), fmt.Sprintf("still there: %v", err))
	})

	It("lets go once the token Secret is gone", func() {
		er := newRunner("linux-orph1", "handle-6")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "forgejo-token", Namespace: namespace}})).To(Succeed())
		Expect(k8sClient.Delete(ctx, er)).To(Succeed())
		_, err = reconcileRunner(er)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, client.ObjectKeyFromObject(er), &actionsv1alpha1.EphemeralRunner{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("reports a Degraded condition and retries when Forgejo refuses the registration", func() {
		fake.failRegister = true
		er := newRunner("linux-err01", "handle-7")
		Expect(k8sClient.Create(ctx, er)).To(Succeed())
		_, err := reconcileRunner(er)
		Expect(err).To(HaveOccurred())

		got := get(er)
		Expect(got.Status.Phase).To(Equal(actionsv1alpha1.EphemeralRunnerPending))
		Expect(got.Status.Reason).To(Equal("RegistrationFailed"))
		Expect(got.Status.Conditions).To(ContainElement(HaveField("Type", "Degraded")))
	})
})
