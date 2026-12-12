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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ScopeKind is the level of Forgejo a RunnerScaleSet registers its runners at.
// +kubebuilder:validation:Enum=Instance;Organization;User;Repository
type ScopeKind string

const (
	// ScopeInstance registers runners for the whole instance (needs an admin token).
	ScopeInstance ScopeKind = "Instance"
	// ScopeOrganization registers runners for one organization.
	ScopeOrganization ScopeKind = "Organization"
	// ScopeUser registers runners for the user that owns the token.
	ScopeUser ScopeKind = "User"
	// ScopeRepository registers runners for one repository.
	ScopeRepository ScopeKind = "Repository"
)

// ForgejoScope says where runners are registered and which jobs they see.
// +kubebuilder:validation:XValidation:rule="self.kind != 'Organization' || (has(self.owner) && !has(self.repository))",message="Organization scope needs owner and no repository"
// +kubebuilder:validation:XValidation:rule="self.kind != 'Repository' || (has(self.owner) && has(self.repository))",message="Repository scope needs owner and repository"
// +kubebuilder:validation:XValidation:rule="!(self.kind == 'Instance' || self.kind == 'User') || (!has(self.owner) && !has(self.repository))",message="Instance and User scopes take no owner or repository"
type ForgejoScope struct {
	// Kind of scope.
	// +kubebuilder:default=Instance
	Kind ScopeKind `json:"kind"`

	// Owner is the organization (Organization scope) or the repository owner
	// (Repository scope).
	// +optional
	Owner string `json:"owner,omitempty"`

	// Repository name, for Repository scope.
	// +optional
	Repository string `json:"repository,omitempty"`
}

// ForgejoConfig is how the operator reaches Forgejo.
type ForgejoConfig struct {
	// URL of the Forgejo instance, e.g. https://code.example.com.
	// +kubebuilder:validation:Pattern=`^https?://`
	URL string `json:"url"`

	// Scope the runners are registered at.
	Scope ForgejoScope `json:"scope"`

	// TokenSecretRef names a Secret in the same namespace holding a Forgejo
	// access token, under the key "token" unless Key says otherwise. The token
	// must be allowed to manage runners at Scope.
	TokenSecretRef SecretKeyRef `json:"tokenSecretRef"`

	// CABundleRef optionally names a ConfigMap key with a PEM CA bundle, for
	// instances behind a private CA. It is used by the operator and mounted
	// into runner pods.
	// +optional
	CABundleRef *corev1.ConfigMapKeySelector `json:"caBundleRef,omitempty"`
}

// SecretKeyRef points at one key of a Secret in the same namespace.
type SecretKeyRef struct {
	// Name of the Secret.
	Name string `json:"name"`

	// Key in the Secret.
	// +kubebuilder:default=token
	// +optional
	Key string `json:"key,omitempty"`
}

// ContainerMode is how job steps run inside a runner pod.
// +kubebuilder:validation:Enum=DinD;Host
type ContainerMode string

const (
	// ContainerModeDinD adds a privileged docker:dind native sidecar; job
	// containers run in it. Works with every workflow, needs privileged pods.
	ContainerModeDinD ContainerMode = "DinD"
	// ContainerModeHost runs job steps directly in the runner container
	// (labels with the "host" scheme). No privileges; the runner image must
	// carry the tools the jobs need.
	ContainerModeHost ContainerMode = "Host"
)

// DinDConfig tunes the docker:dind sidecar.
type DinDConfig struct {
	// Image of the dind sidecar.
	// +kubebuilder:default="docker:29-dind"
	// +optional
	Image string `json:"image,omitempty"`

	// MTU for dockerd's bridges. Set it to the pod network's MTU when that is
	// lower than 1500 (VXLAN overlays usually are), or large downloads in job
	// containers stall.
	// +kubebuilder:validation:Minimum=576
	// +optional
	MTU *int32 `json:"mtu,omitempty"`

	// Resources of the dind sidecar.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
}

// RunnerTemplate is everything needed to register a runner and build its
// pod. A RunnerScaleSet copies it into each EphemeralRunner, so a runner can
// still clean up after its scale set is gone.
type RunnerTemplate struct {
	// Forgejo connection and registration scope.
	Forgejo ForgejoConfig `json:"forgejo"`

	// Labels the runners advertise, in forgejo-runner form
	// ("name:docker://image" or "name:host"). A waiting job is served by this
	// set only if every label in its runs-on is one of these names.
	// +kubebuilder:validation:MinItems=1
	Labels []string `json:"labels"`

	// RunnerImage is the forgejo-runner image (>= 12.8, for one-job).
	// +kubebuilder:default="code.forgejo.org/forgejo/runner:13.3.0"
	// +optional
	RunnerImage string `json:"runnerImage,omitempty"`

	// ContainerMode picks how job steps execute.
	// +kubebuilder:default=DinD
	// +optional
	ContainerMode ContainerMode `json:"containerMode,omitempty"`

	// DinD tunes the dind sidecar (DinD mode only).
	// +optional
	DinD *DinDConfig `json:"dind,omitempty"`

	// Config is a forgejo-runner config file (the runner, container and
	// cache sections; see `forgejo-runner generate-config`). The connection
	// to Forgejo is set by the operator and must not be in it.
	// +optional
	Config string `json:"config,omitempty"`

	// Template is merged into every runner pod. A container named "runner"
	// in it is merged with the one the operator builds, so its resources,
	// env and volume mounts apply to the runner itself.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +optional
	Template corev1.PodTemplateSpec `json:"template,omitempty"`
}

// RunnerScaleSetSpec defines the desired state of RunnerScaleSet.
type RunnerScaleSetSpec struct {
	RunnerTemplate `json:",inline"`

	// MinRunners is how many idle runners to keep waiting for work.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=0
	// +optional
	MinRunners int32 `json:"minRunners,omitempty"`

	// MaxRunners caps the runners (idle and busy) this set runs at once.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=10
	// +optional
	MaxRunners int32 `json:"maxRunners,omitempty"`

	// PollInterval is how often Forgejo is asked for waiting jobs.
	// +kubebuilder:default="10s"
	// +optional
	PollInterval metav1.Duration `json:"pollInterval,omitempty"`

	// Cache runs a cache server for actions/cache, shared by the set's
	// runners and kept across jobs. Set it (even to {}) to turn it on.
	// +optional
	Cache *CacheConfig `json:"cache,omitempty"`
}

// CacheConfig is the shared actions/cache server of a RunnerScaleSet. It is
// forgejo-runner's own cache server: entries are scoped per repository, and
// runs from pull requests cannot overwrite their base branch's entries.
type CacheConfig struct {
	// Size of the cache volume. The server removes entries by age only
	// (unused for 7 days, or created 30 days ago): when the volume is full,
	// saving to the cache fails (a warning in the job) until entries expire.
	// +kubebuilder:default="10Gi"
	// +optional
	Size resource.Quantity `json:"size,omitempty"`

	// StorageClassName of the cache volume. Empty uses the cluster default.
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`

	// Resources of the cache server container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// NodeSelector of the cache server pod.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations of the cache server pod.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`
}

// RunnerScaleSetStatus defines the observed state of RunnerScaleSet.
type RunnerScaleSetStatus struct {
	// WaitingJobs is how many waiting jobs this set can serve, as of the last poll.
	// +optional
	WaitingJobs int32 `json:"waitingJobs"`

	// CurrentRunners counts the set's EphemeralRunners.
	// +optional
	CurrentRunners int32 `json:"currentRunners"`

	// IdleRunners counts runners started but not yet given a job.
	// +optional
	IdleRunners int32 `json:"idleRunners"`

	// RunningRunners counts runners executing a job.
	// +optional
	RunningRunners int32 `json:"runningRunners"`

	// LastPollTime is when Forgejo was last asked for waiting jobs.
	// +optional
	LastPollTime *metav1.Time `json:"lastPollTime,omitempty"`

	// ObservedGeneration is the generation the status reflects.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Ready (Forgejo reachable and the token works) and Degraded.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=rss
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 46",message="name must be at most 46 characters: runner names add a suffix and must fit in a 63-character label value"
// +kubebuilder:printcolumn:name="Min",type=integer,JSONPath=`.spec.minRunners`
// +kubebuilder:printcolumn:name="Max",type=integer,JSONPath=`.spec.maxRunners`
// +kubebuilder:printcolumn:name="Waiting",type=integer,JSONPath=`.status.waitingJobs`
// +kubebuilder:printcolumn:name="Runners",type=integer,JSONPath=`.status.currentRunners`
// +kubebuilder:printcolumn:name="Running",type=integer,JSONPath=`.status.runningRunners`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// RunnerScaleSet keeps a pool of ephemeral Forgejo runners sized to the
// waiting jobs that match its labels.
type RunnerScaleSet struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of RunnerScaleSet
	// +required
	Spec RunnerScaleSetSpec `json:"spec"`

	// status defines the observed state of RunnerScaleSet
	// +optional
	Status RunnerScaleSetStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// RunnerScaleSetList contains a list of RunnerScaleSet
type RunnerScaleSetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []RunnerScaleSet `json:"items"`
}
