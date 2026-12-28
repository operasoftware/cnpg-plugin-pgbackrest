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
	// The catalogMaintenanceIntervalSeconds defines how often the primary
	// reads the pgBackRest catalog to refresh the recovery window in the
	// status and to delete the Backup objects of the cluster that are not
	// in the catalog anymore. 0 disables only the deletion of Backup
	// objects; the recovery window keeps being refreshed.
	// +kubebuilder:default:=1800
	// +kubebuilder:validation:XValidation:rule="self == 0 || self >= 60",message="catalogMaintenanceIntervalSeconds must be 0 (no deletion of Backup objects) or at least 60"
	// +optional
	CatalogMaintenanceIntervalSeconds *int32 `json:"catalogMaintenanceIntervalSeconds,omitempty"`
}

// ArchiveSpec defines the desired state of Archive.
type ArchiveSpec struct {
	Configuration pgbackrestApi.PgbackrestConfiguration `json:"configuration"`

	// +optional
	InstanceSidecarConfiguration InstanceSidecarConfiguration `json:"instanceSidecarConfiguration,omitempty"`
}

// RepositoryBackups is the last successful backup of every type in one repository.
type RepositoryBackups struct {
	// The number of the repository in the pgBackRest configuration, starting at 1
	// +kubebuilder:validation:Minimum=1
	Repo int32 `json:"repo"`
	// The end time of the last successful full backup
	// +optional
	LastFullBackupTime *metav1.Time `json:"lastFullBackupTime,omitempty"`
	// The end time of the last successful differential backup
	// +optional
	LastDiffBackupTime *metav1.Time `json:"lastDiffBackupTime,omitempty"`
	// The end time of the last successful incremental backup
	// +optional
	LastIncrBackupTime *metav1.Time `json:"lastIncrBackupTime,omitempty"`
}

// RecoveryWindow describes what the pgBackRest catalog of a stanza holds.
type RecoveryWindow struct {
	// The oldest point in time the stanza can be recovered to
	// +optional
	FirstRecoverabilityPoint *metav1.Time `json:"firstRecoverabilityPoint,omitempty"`
	// The end time of the last successful backup
	// +optional
	LastSuccessfulBackupTime *metav1.Time `json:"lastSuccessfulBackupTime,omitempty"`
	// The time of the last failed backup request: set when a backup fails at any step after
	// the Archive was read (stanza creation, the backup itself, reading the result); never cleared
	// +optional
	LastFailedBackupTime *metav1.Time `json:"lastFailedBackupTime,omitempty"`
	// The last time every repository of the stanza was read completely
	// +optional
	LastFullCatalogReadTime *metav1.Time `json:"lastFullCatalogReadTime,omitempty"`
	// The last time only some repositories of the stanza could be read
	// +optional
	LastPartialCatalogReadTime *metav1.Time `json:"lastPartialCatalogReadTime,omitempty"`
	// The set of repositories the window was read from; a window of another set is not reported
	// +optional
	Repositories string `json:"repositories,omitempty"`
	// The last successful backup of every type in each repository that was read, by repository number
	// +optional
	// +listType=map
	// +listMapKey=repo
	RepositoryBackups []RepositoryBackups `json:"repositoryBackups,omitempty"`
}

// ArchiveStatus defines the observed state of Archive.
type ArchiveStatus struct {
	// The recovery window of every stanza, keyed by stanza name
	// +optional
	StanzaRecoveryWindow map[string]RecoveryWindow `json:"stanzaRecoveryWindow,omitempty"`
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
