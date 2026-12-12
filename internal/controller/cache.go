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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
)

// The shared actions/cache server of a RunnerScaleSet is forgejo-runner's own
// `cache-server`. Every runner still runs its cache proxy, which job containers
// talk to; the proxy signs each request with the repository it comes from,
// using the secret it shares with the server, and the server scopes entries by
// that repository. The secret never reaches job containers.
const (
	// LabelCacheServer marks the cache server pod of a scale set.
	LabelCacheServer = "actions.duchaine.dev/cache-server"

	// SpecHashAnnotation records the desired spec an object was last written
	// from, so unchanged objects aren't rewritten on every poll.
	SpecHashAnnotation = "actions.duchaine.dev/spec-hash"

	// Keys of the cache Secret: the shared secret, and the cache server's
	// config file, which reads the secret from a file instead of a flag.
	CacheSecretKey = "secret" // #nosec G101 -- a key name
	cacheConfigKey = "config.yaml"

	// SecretKeyCacheSecret is the shared cache secret in a runner's
	// credentials Secret.
	SecretKeyCacheSecret = "cache-secret" // #nosec G101 -- a key name

	cacheServerPort      = 4000
	cacheContainerName   = "cache-server"
	cacheDataVolume      = "cache"
	cacheDataDir         = "/cache"
	cacheSecretVolume    = "cache-secret"
	cacheSecretDir       = "/run/forgejo-cache" // #nosec G101 -- a mount path
	cacheTmpVolume       = "tmp"
	defaultCacheSize     = "10Gi"
	cacheSecretByteCount = 32
)

// errInvalidConfig marks a runner config the operator cannot work with.
// Retrying doesn't help, so the runner fails.
var errInvalidConfig = errors.New("invalid runner config")

// cacheName names every cache object of a scale set. Set names are at most
// 46 characters, so this stays a valid DNS label for the Service.
func cacheName(rss *actionsv1alpha1.RunnerScaleSet) string {
	return rss.Name + "-cache"
}

// runnerCacheRef is what the set's runners need to use its cache, or nil.
func runnerCacheRef(rss *actionsv1alpha1.RunnerScaleSet) *actionsv1alpha1.RunnerCacheRef {
	if rss.Spec.Cache == nil {
		return nil
	}
	return &actionsv1alpha1.RunnerCacheRef{
		URL:       fmt.Sprintf("http://%s.%s.svc:%d", cacheName(rss), rss.Namespace, cacheServerPort),
		SecretRef: actionsv1alpha1.SecretKeyRef{Name: cacheName(rss), Key: CacheSecretKey},
	}
}

func cacheSize(c *actionsv1alpha1.CacheConfig) resource.Quantity {
	if c.Size.IsZero() {
		return resource.MustParse(defaultCacheSize)
	}
	return c.Size
}

func newCacheSecret() (map[string][]byte, error) {
	b := make([]byte, cacheSecretByteCount)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return map[string][]byte{
		CacheSecretKey: []byte(hex.EncodeToString(b)),
		cacheConfigKey: []byte("cache:\n  secret_url: file:" + cacheSecretDir + "/" + CacheSecretKey + "\n"),
	}, nil
}

func cachePVC(rss *actionsv1alpha1.RunnerScaleSet) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: cacheMeta(rss),
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: rss.Spec.Cache.StorageClassName,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: cacheSize(rss.Spec.Cache)},
			},
		},
	}
}

func cacheDeployment(rss *actionsv1alpha1.RunnerScaleSet) *appsv1.Deployment {
	c := rss.Spec.Cache
	labels := map[string]string{LabelCacheServer: rss.Name}
	probe := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(cacheServerPort)},
		},
		PeriodSeconds: 10,
	}
	return &appsv1.Deployment{
		ObjectMeta: cacheMeta(rss),
		Spec: appsv1.DeploymentSpec{
			// One writer: the server keeps its index in an embedded database
			// on the volume.
			Replicas: ptr.To[int32](1),
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: ptr.To(false),
					NodeSelector:                 c.NodeSelector,
					Tolerations:                  c.Tolerations,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   ptr.To(true),
						RunAsUser:      ptr.To[int64](runnerUID),
						RunAsGroup:     ptr.To[int64](runnerUID),
						FSGroup:        ptr.To[int64](runnerUID),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:  cacheContainerName,
						Image: rss.Spec.RunnerImage,
						Command: []string{
							"forgejo-runner",
							"--config", cacheSecretDir + "/" + cacheConfigKey,
							"cache-server",
							"--dir", cacheDataDir,
							"--port", fmt.Sprint(cacheServerPort),
						},
						Env: []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}},
						Ports: []corev1.ContainerPort{{
							Name: "http", ContainerPort: cacheServerPort, Protocol: corev1.ProtocolTCP,
						}},
						ReadinessProbe: probe,
						LivenessProbe:  probe,
						Resources:      c.Resources,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptr.To(false),
							ReadOnlyRootFilesystem:   ptr.To(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: cacheDataVolume, MountPath: cacheDataDir},
							{Name: cacheSecretVolume, MountPath: cacheSecretDir, ReadOnly: true},
							{Name: cacheTmpVolume, MountPath: "/tmp"},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: cacheDataVolume, VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: cacheName(rss)},
						}},
						{Name: cacheSecretVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: cacheName(rss), DefaultMode: ptr.To[int32](0o440),
						}}},
						{Name: cacheTmpVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
					},
				},
			},
		},
	}
}

func cacheService(rss *actionsv1alpha1.RunnerScaleSet) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: cacheMeta(rss),
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{LabelCacheServer: rss.Name},
			Ports: []corev1.ServicePort{{
				Name: "http", Port: cacheServerPort, TargetPort: intstr.FromString("http"),
				Protocol: corev1.ProtocolTCP,
			}},
		},
	}
}

// cacheNetworkPolicy lets only the set's runner pods reach its cache server.
// Requests are signed anyway; this keeps the rest of the cluster off it.
func cacheNetworkPolicy(rss *actionsv1alpha1.RunnerScaleSet) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: cacheMeta(rss),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{LabelCacheServer: rss.Name}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{LabelScaleSet: rss.Name},
					MatchExpressions: []metav1.LabelSelectorRequirement{{
						Key: LabelEphemeralRunner, Operator: metav1.LabelSelectorOpExists,
					}},
				}}},
				Ports: []networkingv1.NetworkPolicyPort{{
					Protocol: ptr.To(corev1.ProtocolTCP),
					Port:     ptr.To(intstr.FromInt32(cacheServerPort)),
				}},
			}},
		},
	}
}

func cacheMeta(rss *actionsv1alpha1.RunnerScaleSet) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:      cacheName(rss),
		Namespace: rss.Namespace,
		Labels:    map[string]string{LabelScaleSet: rss.Name},
	}
}

// specHash hashes v, a desired object, for SpecHashAnnotation.
func specHash(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// runnerConfigWithCache returns the runner config with its cache section
// pointed at the shared server. The rest of the user's config is kept, but
// the operator owns external_server and the secret.
func runnerConfigWithCache(config string, ref *actionsv1alpha1.RunnerCacheRef) (string, error) {
	cfg := map[string]any{}
	if strings.TrimSpace(config) != "" {
		if err := yaml.Unmarshal([]byte(config), &cfg); err != nil {
			return "", fmt.Errorf("%w: %v", errInvalidConfig, err)
		}
		if cfg == nil {
			cfg = map[string]any{}
		}
	}
	cache, _ := cfg["cache"].(map[string]any)
	if cache == nil {
		cache = map[string]any{}
	}
	cache["enabled"] = true
	cache["external_server"] = ref.URL
	delete(cache, "secret")
	cache["secret_url"] = "file:" + credentialsPath + "/" + SecretKeyCacheSecret
	cfg["cache"] = cache
	if _, ok := cfg["log"]; !ok {
		cfg["log"] = map[string]any{"level": "info"}
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ConditionCacheReady is True when the scale set's cache server is available.
// It is only present while the cache is on.
const ConditionCacheReady = "CacheReady"

// reconcileCache makes the cache objects match rss.Spec.Cache and returns
// the CacheReady condition, or nil when the cache is off.
func (r *RunnerScaleSetReconciler) reconcileCache(
	ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet,
) (*metav1.Condition, error) {
	if rss.Spec.Cache == nil {
		// Only clean up a cache this set had: looking up the objects of every
		// set would watch those kinds cluster-wide for nothing.
		if meta.FindStatusCondition(rss.Status.Conditions, ConditionCacheReady) == nil {
			return nil, nil
		}
		return nil, r.deleteCache(ctx, rss)
	}

	if err := r.ensureCacheSecret(ctx, rss); err != nil {
		return nil, fmt.Errorf("cache Secret: %w", err)
	}
	if err := r.ensureCachePVC(ctx, rss); err != nil {
		return nil, fmt.Errorf("cache PersistentVolumeClaim: %w", err)
	}
	dep, err := ensureOwned(ctx, r.Client, r.Scheme, rss, cacheDeployment(rss),
		func(live, desired *appsv1.Deployment) { live.Spec = desired.Spec })
	if err != nil {
		return nil, fmt.Errorf("cache Deployment: %w", err)
	}
	if _, err := ensureOwned(ctx, r.Client, r.Scheme, rss, cacheService(rss),
		func(live, desired *corev1.Service) {
			// Not the whole spec: the cluster IP is allocated and immutable.
			live.Spec.Selector = desired.Spec.Selector
			live.Spec.Ports = desired.Spec.Ports
		}); err != nil {
		return nil, fmt.Errorf("cache Service: %w", err)
	}
	if _, err := ensureOwned(ctx, r.Client, r.Scheme, rss, cacheNetworkPolicy(rss),
		func(live, desired *networkingv1.NetworkPolicy) { live.Spec = desired.Spec }); err != nil {
		return nil, fmt.Errorf("cache NetworkPolicy: %w", err)
	}

	cond := &metav1.Condition{
		Type: ConditionCacheReady, Status: metav1.ConditionFalse, Reason: "Starting",
		Message:            "waiting for the cache server to become available",
		ObservedGeneration: rss.Generation,
	}
	if dep.Status.AvailableReplicas > 0 {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "Available", "the cache server is available"
	}
	return cond, nil
}

// ensureCacheSecret creates the shared secret once. It is never rotated:
// that would only invalidate the signatures of runners already running.
func (r *RunnerScaleSetReconciler) ensureCacheSecret(ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet) error {
	var secret corev1.Secret
	err := r.Get(ctx, types.NamespacedName{Namespace: rss.Namespace, Name: cacheName(rss)}, &secret)
	switch {
	case apierrors.IsNotFound(err):
		data, gerr := newCacheSecret()
		if gerr != nil {
			return gerr
		}
		secret = corev1.Secret{ObjectMeta: cacheMeta(rss), Type: corev1.SecretTypeOpaque, Data: data}
		if err := controllerutil.SetControllerReference(rss, &secret, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, &secret)
	case err != nil:
		return err
	case !metav1.IsControlledBy(&secret, rss):
		return fmt.Errorf("cache Secret %s exists and does not belong to this scale set", secret.Name)
	case len(secret.Data[CacheSecretKey]) == 0 || len(secret.Data[cacheConfigKey]) == 0:
		data, gerr := newCacheSecret()
		if gerr != nil {
			return gerr
		}
		secret.Data = data
		return r.Update(ctx, &secret)
	}
	return nil
}

// ensureCachePVC creates the cache volume, and grows it when size grows (if
// the storage class allows expansion). It is never shrunk.
func (r *RunnerScaleSetReconciler) ensureCachePVC(ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet) error {
	desired := cachePVC(rss)
	var pvc corev1.PersistentVolumeClaim
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), &pvc)
	switch {
	case apierrors.IsNotFound(err):
		if err := controllerutil.SetControllerReference(rss, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	case err != nil:
		return err
	case !metav1.IsControlledBy(&pvc, rss):
		return fmt.Errorf("cache volume claim %s exists and does not belong to this scale set", pvc.Name)
	}
	want := cacheSize(rss.Spec.Cache)
	if have := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; want.Cmp(have) > 0 {
		pvc.Spec.Resources.Requests[corev1.ResourceStorage] = want
		if err := r.Update(ctx, &pvc); err != nil {
			// Not fatal: the cache keeps working at its current size.
			logf.FromContext(ctx).Info("could not grow the cache volume", "cause", err.Error())
		}
	}
	return nil
}

// deleteCache removes the cache objects of a scale set whose cache was
// turned off. The cached entries go with the volume.
func (r *RunnerScaleSetReconciler) deleteCache(ctx context.Context, rss *actionsv1alpha1.RunnerScaleSet) error {
	key := types.NamespacedName{Namespace: rss.Namespace, Name: cacheName(rss)}
	for _, obj := range []client.Object{
		&networkingv1.NetworkPolicy{}, &corev1.Service{}, &appsv1.Deployment{},
		&corev1.PersistentVolumeClaim{}, &corev1.Secret{},
	} {
		err := r.Get(ctx, key, obj)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !metav1.IsControlledBy(obj, rss) {
			continue
		}
		if err := r.Delete(ctx, obj); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}

// ensureOwned creates desired, owned by owner, or updates the live object
// with update when desired changed since it was last written.
func ensureOwned[T client.Object](
	ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, desired T,
	update func(live, desired T),
) (T, error) {
	hash := specHash(desired)
	desired.SetAnnotations(map[string]string{SpecHashAnnotation: hash})
	if err := controllerutil.SetControllerReference(owner, desired, scheme); err != nil {
		return desired, err
	}
	live, ok := desired.DeepCopyObject().(T)
	if !ok {
		return desired, fmt.Errorf("unexpected type %T", desired)
	}
	err := c.Get(ctx, client.ObjectKeyFromObject(desired), live)
	switch {
	case apierrors.IsNotFound(err):
		return desired, c.Create(ctx, desired)
	case err != nil:
		return live, err
	case !metav1.IsControlledBy(live, owner):
		return live, fmt.Errorf("%s exists and does not belong to this scale set", desired.GetName())
	case live.GetAnnotations()[SpecHashAnnotation] == hash:
		return live, nil
	}
	update(live, desired)
	annotations := live.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[SpecHashAnnotation] = hash
	live.SetAnnotations(annotations)
	labels := live.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	for k, v := range desired.GetLabels() {
		labels[k] = v
	}
	live.SetLabels(labels)
	return live, c.Update(ctx, live)
}
