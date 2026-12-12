package controller

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
)

const (
	// RunnerContainerName is the container the operator runs forgejo-runner in.
	// A container with this name in the user's template is merged into it.
	RunnerContainerName = "runner"
	// DinDContainerName is the docker:dind native sidecar.
	DinDContainerName = "dind"

	// Labels on everything the operator creates.
	LabelScaleSet        = "actions.duchaine.dev/scale-set"
	LabelEphemeralRunner = "actions.duchaine.dev/ephemeral-runner"
	LabelTemplateHash    = "actions.duchaine.dev/template-hash"

	// Keys of the per-runner credentials Secret (key names, not credentials).
	SecretKeyToken    = "token"
	SecretKeyUUID     = "uuid"
	SecretKeyRunnerID = "runner-id"
	SecretKeyConfig   = "config.yaml" // #nosec G101 -- a key name

	credentialsVolume = "runner-credentials"
	credentialsPath   = "/run/forgejo-runner" // #nosec G101 -- a mount path
	dindSocketVolume  = "dind-socket"
	dindSocketDir     = "/run/dind"
	dindStorageVolume = "dind-storage"
	caVolume          = "forgejo-ca"
	caDir             = "/run/forgejo-ca"

	// runnerUID is the forgejo-runner image's user; dockerd gives this group
	// the socket so the runner never needs root.
	runnerUID = 1000

	defaultDinDImage = "docker:29-dind"
)

// buildRunnerPod returns the pod that runs er's single job. uuid is the
// runner's Forgejo registration; its token is read from the credentials
// Secret named after er.
func buildRunnerPod(er *actionsv1alpha1.EphemeralRunner, uuid string) *corev1.Pod {
	tmpl := er.Spec.Template.DeepCopy()

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        er.Name,
			Namespace:   er.Namespace,
			Labels:      tmpl.Labels,
			Annotations: tmpl.Annotations,
		},
		Spec: tmpl.Spec,
	}
	if pod.Labels == nil {
		pod.Labels = map[string]string{}
	}
	pod.Labels[LabelScaleSet] = er.Spec.ScaleSetName
	pod.Labels[LabelEphemeralRunner] = er.Name
	pod.Labels[LabelTemplateHash] = er.Spec.TemplateHash

	spec := &pod.Spec
	spec.RestartPolicy = corev1.RestartPolicyNever
	if spec.AutomountServiceAccountToken == nil {
		spec.AutomountServiceAccountToken = ptr.To(false)
	}
	spec.Volumes = append(spec.Volumes, corev1.Volume{
		Name: credentialsVolume,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  er.Name,
			DefaultMode: ptr.To[int32](0o440),
		}},
	})
	if spec.SecurityContext == nil {
		spec.SecurityContext = &corev1.PodSecurityContext{}
	}
	if spec.SecurityContext.FSGroup == nil {
		// Lets the non-root runner read the credentials volume.
		spec.SecurityContext.FSGroup = ptr.To[int64](runnerUID)
	}

	runner := runnerContainer(er, uuid, findRunnerContainer(spec.Containers))
	spec.Containers = upsertContainer(spec.Containers, runner)

	if ca := er.Spec.Forgejo.CABundleRef; ca != nil {
		spec.Volumes = append(spec.Volumes, corev1.Volume{
			Name: caVolume,
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: ca.LocalObjectReference,
				Items:                []corev1.KeyToPath{{Key: ca.Key, Path: "ca.crt"}},
			}},
		})
	}

	if er.Spec.ContainerMode != actionsv1alpha1.ContainerModeHost {
		spec.Volumes = append(spec.Volumes,
			corev1.Volume{Name: dindSocketVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			corev1.Volume{Name: dindStorageVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		)
		// A native sidecar: it starts (and its startupProbe passes) before
		// the runner, and is stopped once the runner exits, so the pod
		// completes when the job does.
		spec.InitContainers = append(spec.InitContainers, dindContainer(er.Spec.DinD))
	}
	return pod
}

func runnerContainer(er *actionsv1alpha1.EphemeralRunner, uuid string, base *corev1.Container) corev1.Container {
	c := corev1.Container{Name: RunnerContainerName}
	if base != nil {
		c = *base.DeepCopy()
	}
	if c.Image == "" {
		c.Image = er.Spec.RunnerImage
	}
	args := []string{
		"forgejo-runner",
		"--config", credentialsPath + "/" + SecretKeyConfig,
		"one-job",
		"--url", er.Spec.Forgejo.URL,
		"--uuid", uuid,
		"--token-url", "file:" + credentialsPath + "/" + SecretKeyToken,
	}
	for _, l := range er.Spec.Labels {
		args = append(args, "--label", l)
	}
	if er.Spec.JobHandle != "" {
		args = append(args, "--handle", er.Spec.JobHandle)
	}
	// Wait for the job: a waiting job may still be held back by a
	// concurrency group, and idle runners wait for any job.
	args = append(args, "--wait")
	c.Command = args
	c.Args = nil

	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
		Name: credentialsVolume, MountPath: credentialsPath, ReadOnly: true,
	})
	if er.Spec.Forgejo.CABundleRef != nil {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: caVolume, MountPath: caDir, ReadOnly: true})
		// Go reads every directory in SSL_CERT_DIR, so the system CAs stay trusted.
		c.Env = append(c.Env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/etc/ssl/certs:" + caDir})
	}
	if er.Spec.ContainerMode != actionsv1alpha1.ContainerModeHost {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: dindSocketVolume, MountPath: dindSocketDir})
		c.Env = append(c.Env, corev1.EnvVar{Name: "DOCKER_HOST", Value: "unix://" + dindSocketDir + "/docker.sock"})
	}
	if c.SecurityContext == nil {
		c.SecurityContext = &corev1.SecurityContext{
			RunAsNonRoot:             ptr.To(true),
			RunAsUser:                ptr.To[int64](runnerUID),
			AllowPrivilegeEscalation: ptr.To(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}
	}
	return c
}

func dindContainer(cfg *actionsv1alpha1.DinDConfig) corev1.Container {
	if cfg == nil {
		cfg = &actionsv1alpha1.DinDConfig{}
	}
	image := cfg.Image
	if image == "" {
		image = defaultDinDImage
	}
	// Starting the args with "dockerd" makes the image's entrypoint skip its
	// default hosts, which include an unauthenticated TCP listener on 2375.
	args := []string{
		"dockerd",
		"--host=unix://" + dindSocketDir + "/docker.sock",
		fmt.Sprintf("--group=%d", runnerUID),
	}
	if cfg.MTU != nil {
		args = append(args,
			fmt.Sprintf("--mtu=%d", *cfg.MTU),
			fmt.Sprintf("--default-network-opt=bridge=com.docker.network.driver.mtu=%d", *cfg.MTU),
		)
	}
	return corev1.Container{
		Name:          DinDContainerName,
		Image:         image,
		Args:          args,
		RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways),
		SecurityContext: &corev1.SecurityContext{
			Privileged: ptr.To(true),
		},
		StartupProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
				Command: []string{"test", "-S", dindSocketDir + "/docker.sock"},
			}},
			PeriodSeconds:    1,
			FailureThreshold: 60,
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: dindSocketVolume, MountPath: dindSocketDir},
			{Name: dindStorageVolume, MountPath: "/var/lib/docker"},
		},
		Resources: cfg.Resources,
	}
}

// runnerConfig is the forgejo-runner config file: the user's, if any.
// Connection settings come from flags, so the file must not hold any.
func runnerConfig(er *actionsv1alpha1.EphemeralRunner) string {
	if strings.TrimSpace(er.Spec.Config) == "" {
		return "log:\n  level: info\n"
	}
	return er.Spec.Config
}

func findRunnerContainer(cs []corev1.Container) *corev1.Container {
	for i := range cs {
		if cs[i].Name == RunnerContainerName {
			return &cs[i]
		}
	}
	return nil
}

// upsertContainer replaces the container named c.Name, or puts c first.
func upsertContainer(cs []corev1.Container, c corev1.Container) []corev1.Container {
	for i := range cs {
		if cs[i].Name == c.Name {
			cs[i] = c
			return cs
		}
	}
	return append([]corev1.Container{c}, cs...)
}
