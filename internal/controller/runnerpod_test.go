package controller

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
)

func testRunner() *actionsv1alpha1.EphemeralRunner {
	return &actionsv1alpha1.EphemeralRunner{
		ObjectMeta: metav1.ObjectMeta{Name: "linux-x1", Namespace: "ci"},
		Spec: actionsv1alpha1.EphemeralRunnerSpec{
			RunnerTemplate: actionsv1alpha1.RunnerTemplate{
				Forgejo: actionsv1alpha1.ForgejoConfig{URL: "https://code.example.com"},
				Labels: []string{
					"docker:docker://node:24",
					"ubuntu-latest:docker://node:24",
				},
				RunnerImage:   "code.forgejo.org/forgejo/runner:13.3.0",
				ContainerMode: actionsv1alpha1.ContainerModeDinD,
			},
			ScaleSetName: "linux",
			JobHandle:    "h-1",
			TemplateHash: "abc",
		},
	}
}

func TestBuildRunnerPodDinD(t *testing.T) {
	er := testRunner()
	er.Spec.DinD = &actionsv1alpha1.DinDConfig{MTU: ptr.To[int32](1450)}
	pod := buildRunnerPod(er, "uuid-1")

	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %s", pod.Spec.RestartPolicy)
	}
	if !ptr.Equal(pod.Spec.AutomountServiceAccountToken, ptr.To(false)) {
		t.Error("service account token is mounted")
	}
	for k, v := range map[string]string{LabelScaleSet: "linux", LabelEphemeralRunner: "linux-x1", LabelTemplateHash: "abc"} {
		if pod.Labels[k] != v {
			t.Errorf("label %s = %q, want %q", k, pod.Labels[k], v)
		}
	}

	runner := findRunnerContainer(pod.Spec.Containers)
	if runner == nil {
		t.Fatal("no runner container")
	}
	want := "forgejo-runner --config /run/forgejo-runner/config.yaml one-job --url https://code.example.com " +
		"--uuid uuid-1 --token-url file:/run/forgejo-runner/token " +
		"--label docker:docker://node:24 --label ubuntu-latest:docker://node:24 --handle h-1 --wait"
	if got := strings.Join(runner.Command, " "); got != want {
		t.Errorf("command =\n  %s\nwant\n  %s", got, want)
	}
	if !slices.Contains(runner.Env, corev1.EnvVar{Name: "DOCKER_HOST", Value: "unix:///run/dind/docker.sock"}) {
		t.Errorf("runner env = %v", runner.Env)
	}
	if sc := runner.SecurityContext; sc == nil || !ptr.Equal(sc.RunAsNonRoot, ptr.To(true)) {
		t.Error("runner is not forced non-root")
	}

	if len(pod.Spec.InitContainers) != 1 {
		t.Fatalf("init containers = %d", len(pod.Spec.InitContainers))
	}
	dind := pod.Spec.InitContainers[0]
	if !ptr.Equal(dind.RestartPolicy, ptr.To(corev1.ContainerRestartPolicyAlways)) {
		t.Error("dind is not a native sidecar")
	}
	if dind.Args[0] != "dockerd" {
		t.Errorf("dind args must start with dockerd to skip the TCP listener: %v", dind.Args)
	}
	for _, a := range dind.Args {
		if strings.Contains(a, "tcp://") {
			t.Errorf("dind listens on TCP: %s", a)
		}
	}
	for _, a := range []string{"--mtu=1450", "--default-network-opt=bridge=com.docker.network.driver.mtu=1450", "--group=1000"} {
		if !slices.Contains(dind.Args, a) {
			t.Errorf("dind args %v lack %s", dind.Args, a)
		}
	}
}

func TestBuildRunnerPodHostMode(t *testing.T) {
	er := testRunner()
	er.Spec.ContainerMode = actionsv1alpha1.ContainerModeHost
	er.Spec.JobHandle = ""
	pod := buildRunnerPod(er, "uuid-1")

	if len(pod.Spec.InitContainers) != 0 {
		t.Errorf("host mode has init containers: %v", pod.Spec.InitContainers)
	}
	runner := findRunnerContainer(pod.Spec.Containers)
	if slices.Contains(runner.Command, "--handle") {
		t.Error("idle runner got a handle")
	}
	for _, e := range runner.Env {
		if e.Name == "DOCKER_HOST" {
			t.Error("host mode sets DOCKER_HOST")
		}
	}
}

func TestBuildRunnerPodMergesTemplate(t *testing.T) {
	er := testRunner()
	er.Spec.Template = corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"team": "infra"}},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"kubernetes.io/arch": "amd64"},
			Containers: []corev1.Container{
				{Name: "sidecar", Image: "busybox"},
				{
					Name:      RunnerContainerName,
					Image:     "registry.example.com/runner:custom",
					Env:       []corev1.EnvVar{{Name: "FOO", Value: "bar"}},
					Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}},
				},
			},
		},
	}
	pod := buildRunnerPod(er, "uuid-1")

	if pod.Labels["team"] != "infra" || pod.Spec.NodeSelector["kubernetes.io/arch"] != "amd64" {
		t.Error("template metadata or spec dropped")
	}
	if len(pod.Spec.Containers) != 2 {
		t.Fatalf("containers = %d", len(pod.Spec.Containers))
	}
	runner := findRunnerContainer(pod.Spec.Containers)
	if runner.Image != "registry.example.com/runner:custom" {
		t.Errorf("image = %s", runner.Image)
	}
	if !slices.Contains(runner.Env, corev1.EnvVar{Name: "FOO", Value: "bar"}) {
		t.Error("template env dropped")
	}
	if runner.Resources.Limits.Memory().String() != "2Gi" {
		t.Error("template resources dropped")
	}
	if len(er.Spec.Template.Spec.Containers[1].Env) != 1 {
		t.Error("buildRunnerPod mutated the template")
	}
}

func TestBuildRunnerPodCABundle(t *testing.T) {
	er := testRunner()
	er.Spec.Forgejo.CABundleRef = &corev1.ConfigMapKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "internal-ca"}, Key: "ca.pem",
	}
	pod := buildRunnerPod(er, "uuid-1")
	runner := findRunnerContainer(pod.Spec.Containers)
	if !slices.Contains(runner.Env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/etc/ssl/certs:/run/forgejo-ca"}) {
		t.Errorf("env = %v", runner.Env)
	}
}
