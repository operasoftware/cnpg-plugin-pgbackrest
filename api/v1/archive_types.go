/*
Copyright 2024.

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

package v1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
)

// InstanceSidecarConfiguration defines the configuration for the sidecar that runs in the instance pods.
type InstanceSidecarConfiguration struct {
	// The environment to be explicitly passed to the sidecar
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
	// TODO: Add resources for the restore job sidecar
	// Resources allocated for the sidecar
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
	// SecurityContext for the sidecar container
	// +optional
	SecurityContext *corev1.SecurityContext `json:"securityContext,omitempty"`
	// The catalogMaintenanceIntervalSeconds defines how often
	// the Backup objects of the cluster are compared with the
	// pgBackRest catalog and deleted if not present in the
	// catalog anymore. 0 disables the maintenance.
	// +kubebuilder:default:=1800
	// +kubebuilder:validation:XValidation:rule="self == 0 || self >= 60",message="catalogMaintenanceIntervalSeconds must be 0 (disabled) or at least 60"
	// +optional
	CatalogMaintenanceIntervalSeconds *int32 `json:"catalogMaintenanceIntervalSeconds,omitempty"`
}

// MetricsConfiguration defines the built-in Prometheus metrics settings for an Archive.
type MetricsConfiguration struct {
	// Enabled controls whether built-in pgBackRest metrics are collected and exposed.
	// +kubebuilder:default:=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// CollectionInterval defines how often, in seconds, pgBackRest metrics
	// are collected in the background.
	// +kubebuilder:default:=60
	// +kubebuilder:validation:Minimum=15
	// +optional
	CollectionInterval *int32 `json:"collectionInterval,omitempty"`
}

// ArchiveSpec defines the desired state of Archive.
type ArchiveSpec struct {
	Configuration pgbackrestApi.PgbackrestConfiguration `json:"configuration"`

	// +optional
	InstanceSidecarConfiguration InstanceSidecarConfiguration `json:"instanceSidecarConfiguration,omitempty"`

	// Metrics configures built-in Prometheus metrics collection for this Archive.
	// When omitted, metrics collection is enabled with a 60-second interval.
	// +optional
	Metrics *MetricsConfiguration `json:"metrics,omitempty"`
}

// ArchiveStatus defines the observed state of Archive.
type ArchiveStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +genclient
// +kubebuilder:storageversion

// Archive is the Schema for the archives API.
type Archive struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec ArchiveSpec `json:"spec"`
	// +optional
	Status ArchiveStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ArchiveList contains a list of PgbackrestConfig.
type ArchiveList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Archive `json:"items"`
}
