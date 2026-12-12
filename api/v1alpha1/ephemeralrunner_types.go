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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EphemeralRunnerPhase is where an EphemeralRunner is in its one-job life.
// +kubebuilder:validation:Enum=Pending;Registered;Running;Succeeded;Failed
type EphemeralRunnerPhase string

const (
	// EphemeralRunnerPending: not yet registered in Forgejo.
	EphemeralRunnerPending EphemeralRunnerPhase = "Pending"
	// EphemeralRunnerRegistered: registered, pod started, no job yet.
	EphemeralRunnerRegistered EphemeralRunnerPhase = "Registered"
	// EphemeralRunnerRunning: Forgejo assigned it a job.
	EphemeralRunnerRunning EphemeralRunnerPhase = "Running"
	// EphemeralRunnerSucceeded: the runner exited 0 after its job.
	EphemeralRunnerSucceeded EphemeralRunnerPhase = "Succeeded"
	// EphemeralRunnerFailed: the runner could not start or exited non-zero.
	EphemeralRunnerFailed EphemeralRunnerPhase = "Failed"
)

// EphemeralRunnerSpec defines the desired state of EphemeralRunner. It is
// written by the RunnerScaleSet controller and not meant to be edited.
type EphemeralRunnerSpec struct {
	RunnerTemplate `json:",inline"`

	// ScaleSetName is the RunnerScaleSet that owns this runner.
	ScaleSetName string `json:"scaleSetName"`

	// JobHandle pins the runner to one attempt of one job (one-job --handle):
	// Forgejo hands it that job or nothing. Empty for idle (minRunners)
	// runners, which take any job matching their labels.
	// +optional
	JobHandle string `json:"jobHandle,omitempty"`

	// JobID is the Forgejo job the handle belongs to, for display.
	// +optional
	JobID int64 `json:"jobId,omitempty"`

	// TemplateHash is the hash of the scale set's runner settings this
	// runner was built from. Idle runners with a stale hash get replaced.
	TemplateHash string `json:"templateHash"`

	// Cache points the runner at a shared actions/cache server. The scale
	// set fills it in when its cache is on. Without it, each runner has its
	// own cache, which goes away with the pod.
	// +optional
	Cache *RunnerCacheRef `json:"cache,omitempty"`
}

// RunnerCacheRef is a cache server a runner uses.
type RunnerCacheRef struct {
	// URL of the cache server, such as http://ci-cache.ci.svc:4000.
	// +kubebuilder:validation:Pattern=`^https?://`
	URL string `json:"url"`

	// SecretRef is the Secret key holding the secret shared with the
	// cache server, which the runner signs its requests with.
	SecretRef SecretKeyRef `json:"secretRef"`
}

// EphemeralRunnerStatus defines the observed state of EphemeralRunner.
type EphemeralRunnerStatus struct {
	// Phase of the runner.
	// +optional
	Phase EphemeralRunnerPhase `json:"phase,omitempty"`

	// Reason is a CamelCase word for the last phase change.
	// +optional
	Reason string `json:"reason,omitempty"`

	// Message is a human-readable detail for the last phase change.
	// +optional
	Message string `json:"message,omitempty"`

	// RunnerID is the runner's id in Forgejo, used to delete it.
	// +optional
	RunnerID int64 `json:"runnerId,omitempty"`

	// RunnerUUID is the runner's uuid in Forgejo. Its token lives in a Secret
	// named after the EphemeralRunner.
	// +optional
	RunnerUUID string `json:"runnerUuid,omitempty"`

	// RunnerName is the runner's name in Forgejo.
	// +optional
	RunnerName string `json:"runnerName,omitempty"`

	// PodName is the runner pod.
	// +optional
	PodName string `json:"podName,omitempty"`

	// Failures records pod start failures, to back off and give up.
	// +optional
	Failures int32 `json:"failures,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=er
// +kubebuilder:printcolumn:name="Scale set",type=string,JSONPath=`.spec.scaleSetName`
// +kubebuilder:printcolumn:name="Job",type=integer,JSONPath=`.spec.jobId`
// +kubebuilder:printcolumn:name="Runner",type=string,JSONPath=`.status.runnerName`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// EphemeralRunner is one Forgejo runner registration and the pod that runs
// at most one job with it.
type EphemeralRunner struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of EphemeralRunner
	// +required
	Spec EphemeralRunnerSpec `json:"spec"`

	// status defines the observed state of EphemeralRunner
	// +optional
	Status EphemeralRunnerStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// EphemeralRunnerList contains a list of EphemeralRunner
type EphemeralRunnerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []EphemeralRunner `json:"items"`
}
