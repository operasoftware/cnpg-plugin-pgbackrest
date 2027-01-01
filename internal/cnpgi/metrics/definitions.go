/*
Copyright 2026, Opera Norway AS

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

package metrics

import (
	"github.com/cloudnative-pg/cnpg-i/pkg/metrics"
)

type metricDescriptor struct {
	definition *metrics.Metric
}

func newGaugeDescriptor(fqName, help string, variableLabels ...string) metricDescriptor {
	return metricDescriptor{
		definition: &metrics.Metric{
			FqName:         fqName,
			Help:           help,
			VariableLabels: variableLabels,
			ValueType: &metrics.MetricType{
				Type: metrics.MetricType_TYPE_GAUGE,
			},
		},
	}
}

func (d metricDescriptor) collect(value float64, labels ...string) *metrics.CollectMetric {
	return &metrics.CollectMetric{
		FqName:         d.definition.FqName,
		Value:          value,
		VariableLabels: labels,
	}
}

const (
	labelStanza     = "stanza"
	labelRepoKey    = "repo_key"
	labelBackupName = "backup_name"
	labelBackupType = "backup_type"
	labelBlockIncr  = "block_incr"
	labelDatabaseID = "database_id"
	labelPGVersion  = "pg_version"
)

var (
	// Stanza metrics.
	descStanzaStatus = newGaugeDescriptor(
		"pgbackrest_stanza_status",
		"Current stanza status.",
		labelStanza,
	)
	descStanzaBackupLockStatus = newGaugeDescriptor(
		"pgbackrest_stanza_backup_lock_status",
		"Current stanza backup lock status.",
		labelStanza,
	)
	descStanzaBackupCompleteBytes = newGaugeDescriptor(
		"pgbackrest_stanza_backup_complete_bytes",
		"Completed size for backup in progress.",
		labelStanza,
	)
	descStanzaBackupTotalBytes = newGaugeDescriptor(
		"pgbackrest_stanza_backup_total_bytes",
		"Total size for backup in progress.",
		labelStanza,
	)
	descStanzaBackupRepoCompleteBytes = newGaugeDescriptor(
		"pgbackrest_stanza_backup_repo_complete_bytes",
		"Completed size for backup in progress per repository.",
		labelRepoKey, labelStanza,
	)
	descStanzaBackupRepoTotalBytes = newGaugeDescriptor(
		"pgbackrest_stanza_backup_repo_total_bytes",
		"Total size for backup in progress per repository.",
		labelRepoKey, labelStanza,
	)
	descStanzaRestoreLockStatus = newGaugeDescriptor(
		"pgbackrest_stanza_restore_lock_status",
		"Current stanza restore lock status.",
		labelStanza,
	)
	descStanzaRestoreCompleteBytes = newGaugeDescriptor(
		"pgbackrest_stanza_restore_complete_bytes",
		"Completed size for restore in progress.",
		labelStanza,
	)
	descStanzaRestoreTotalBytes = newGaugeDescriptor(
		"pgbackrest_stanza_restore_total_bytes",
		"Total size for restore in progress.",
		labelStanza,
	)

	// Repository metrics.
	descRepoStatus = newGaugeDescriptor(
		"pgbackrest_repo_status",
		"Current repository status.",
		"cipher", labelRepoKey, labelStanza,
	)

	// Backup metrics.
	backupBaseLabels = []string{
		labelBackupName, labelBackupType, labelBlockIncr, labelDatabaseID, labelRepoKey, labelStanza,
	}
	descBackupInfo = newGaugeDescriptor(
		"pgbackrest_backup_info",
		"Backup info.",
		"backrest_ver", labelBackupName, labelBackupType, labelBlockIncr, labelDatabaseID,
		"lsn_start", "lsn_stop", labelPGVersion, "prior", labelRepoKey, labelStanza,
		"wal_start", "wal_stop",
	)
	descBackupDurationSeconds = newGaugeDescriptor(
		"pgbackrest_backup_duration_seconds",
		"Backup duration.",
		labelBackupName, labelBackupType, labelBlockIncr, labelDatabaseID, labelRepoKey,
		labelStanza, "start_time", "stop_time",
	)
	descBackupSizeBytes = newGaugeDescriptor(
		"pgbackrest_backup_size_bytes",
		"Full uncompressed size of the database.",
		backupBaseLabels...,
	)
	descBackupDeltaBytes = newGaugeDescriptor(
		"pgbackrest_backup_delta_bytes",
		"Amount of data in the database to actually backup.",
		backupBaseLabels...,
	)
	descBackupRepoSizeBytes = newGaugeDescriptor(
		"pgbackrest_backup_repo_size_bytes",
		"Full compressed files size to restore the database from backup.",
		backupBaseLabels...,
	)
	descBackupRepoDeltaBytes = newGaugeDescriptor(
		"pgbackrest_backup_repo_delta_bytes",
		"Compressed files size in backup.",
		backupBaseLabels...,
	)
	descBackupRepoSizeMapBytes = newGaugeDescriptor(
		"pgbackrest_backup_repo_size_map_bytes",
		"Size of block incremental map.",
		backupBaseLabels...,
	)
	descBackupRepoDeltaMapBytes = newGaugeDescriptor(
		"pgbackrest_backup_repo_delta_map_bytes",
		"Size of block incremental delta map.",
		backupBaseLabels...,
	)
	descBackupErrorStatus = newGaugeDescriptor(
		"pgbackrest_backup_error_status",
		"Backup error status.",
		backupBaseLabels...,
	)
	descBackupAnnotations = newGaugeDescriptor(
		"pgbackrest_backup_annotations",
		"Number of annotations in backup.",
		backupBaseLabels...,
	)

	// Last backup metrics (stanza-wide).
	lastBackupLabels = []string{labelBackupType, labelBlockIncr, labelStanza}

	descBackupSinceLastCompletionSeconds = newGaugeDescriptor(
		"pgbackrest_backup_since_last_completion_seconds",
		"Seconds since the last completed full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastDurationSeconds = newGaugeDescriptor(
		"pgbackrest_backup_last_duration_seconds",
		"Backup duration for the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastSizeBytes = newGaugeDescriptor(
		"pgbackrest_backup_last_size_bytes",
		"Full uncompressed size of the database in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastDeltaBytes = newGaugeDescriptor(
		"pgbackrest_backup_last_delta_bytes",
		"Amount of data in the database to actually backup in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastRepoSizeBytes = newGaugeDescriptor(
		"pgbackrest_backup_last_repo_size_bytes",
		"Full compressed files size to restore the database from the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastRepoDeltaBytes = newGaugeDescriptor(
		"pgbackrest_backup_last_repo_delta_bytes",
		"Compressed files size in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastRepoSizeMapBytes = newGaugeDescriptor(
		"pgbackrest_backup_last_repo_size_map_bytes",
		"Size of block incremental map in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastRepoDeltaMapBytes = newGaugeDescriptor(
		"pgbackrest_backup_last_repo_delta_map_bytes",
		"Size of block incremental delta map in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastErrorStatus = newGaugeDescriptor(
		"pgbackrest_backup_last_error_status",
		"Error status in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastAnnotations = newGaugeDescriptor(
		"pgbackrest_backup_last_annotations",
		"Number of annotations in the last full, differential or incremental backup.",
		lastBackupLabels...,
	)
	descBackupLastReferences = newGaugeDescriptor(
		"pgbackrest_backup_last_references",
		"Number of references to other backups (backup reference list) in the last full, "+
			"differential or incremental backup.",
		"ref_backup", labelBackupType, labelBlockIncr, labelStanza,
	)

	// Last backup metrics (per repository).
	repoLastBackupLabels = []string{labelBackupType, labelBlockIncr, labelRepoKey, labelStanza}

	descBackupRepoSinceLastCompletionSeconds = newGaugeDescriptor(
		"pgbackrest_backup_repo_since_last_completion_seconds",
		"Seconds since the last completed full, differential or incremental backup in repository.",
		repoLastBackupLabels...,
	)
	descBackupRepoLastDurationSeconds = newGaugeDescriptor(
		"pgbackrest_backup_repo_last_duration_seconds",
		"Backup duration for the last full, differential or incremental backup in repository.",
		repoLastBackupLabels...,
	)

	// WAL, version, and exporter status metrics.
	descWALArchiveStatus = newGaugeDescriptor(
		"pgbackrest_wal_archive_status",
		"Current WAL archive status.",
		labelDatabaseID, labelPGVersion, labelRepoKey, labelStanza, "wal_max", "wal_min",
	)
	descVersionInfo = newGaugeDescriptor(
		"pgbackrest_version_info",
		"Information about pgBackRest version.",
	)
	descExporterStatus = newGaugeDescriptor(
		"pgbackrest_exporter_status",
		"pgBackRest exporter get data status.",
		labelStanza,
	)

	allDescriptors = []metricDescriptor{
		descStanzaStatus,
		descStanzaBackupLockStatus,
		descStanzaBackupCompleteBytes,
		descStanzaBackupTotalBytes,
		descStanzaBackupRepoCompleteBytes,
		descStanzaBackupRepoTotalBytes,
		descStanzaRestoreLockStatus,
		descStanzaRestoreCompleteBytes,
		descStanzaRestoreTotalBytes,
		descRepoStatus,
		descBackupInfo,
		descBackupDurationSeconds,
		descBackupSizeBytes,
		descBackupDeltaBytes,
		descBackupRepoSizeBytes,
		descBackupRepoDeltaBytes,
		descBackupRepoSizeMapBytes,
		descBackupRepoDeltaMapBytes,
		descBackupErrorStatus,
		descBackupAnnotations,
		descBackupSinceLastCompletionSeconds,
		descBackupLastDurationSeconds,
		descBackupLastSizeBytes,
		descBackupLastDeltaBytes,
		descBackupLastRepoSizeBytes,
		descBackupLastRepoDeltaBytes,
		descBackupLastRepoSizeMapBytes,
		descBackupLastRepoDeltaMapBytes,
		descBackupLastErrorStatus,
		descBackupLastAnnotations,
		descBackupLastReferences,
		descBackupRepoSinceLastCompletionSeconds,
		descBackupRepoLastDurationSeconds,
		descWALArchiveStatus,
		descVersionInfo,
		descExporterStatus,
	}
)

// metricDefinitions returns the static metric definitions matching pgbackrest_exporter v0.25.0.
func metricDefinitions() []*metrics.Metric {
	defs := make([]*metrics.Metric, len(allDescriptors))
	for i, d := range allDescriptors {
		defs[i] = d.definition
	}
	return defs
}
