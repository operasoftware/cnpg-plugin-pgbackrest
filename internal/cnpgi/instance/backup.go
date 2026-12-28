/*
Copyright The CloudNativePG Contributors
Copyright 2025, Opera Norway AS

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

package instance

import (
	"context"
	"fmt"
	"time"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cnpg-i-machinery/pkg/pluginhelper/decoder"
	"github.com/cloudnative-pg/cnpg-i/pkg/backup"
	"github.com/cloudnative-pg/machinery/pkg/fileutils"
	"github.com/cloudnative-pg/machinery/pkg/log"
	pgTime "github.com/cloudnative-pg/machinery/pkg/postgres/time"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/operator/config"
	pgbackrestBackup "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/backup"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
	pgbackrestCredentials "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/credentials"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/utils"
)

// BackupServiceImplementation is the implementation
// of the Backup CNPG capability
type BackupServiceImplementation struct {
	Client client.Client
	// APIReader reads the Archive uncached, so a retry after a conflict sees the current resourceVersion.
	APIReader    client.Reader
	InstanceName string
	PGDataPath   string
	backup.UnimplementedBackupServer
}

// GetCapabilities implements the BackupService interface
func (b BackupServiceImplementation) GetCapabilities(
	_ context.Context, _ *backup.BackupCapabilitiesRequest,
) (*backup.BackupCapabilitiesResult, error) {
	return &backup.BackupCapabilitiesResult{
		Capabilities: []*backup.BackupCapability{
			{
				Type: &backup.BackupCapability_Rpc{
					Rpc: &backup.BackupCapability_RPC{
						Type: backup.BackupCapability_RPC_TYPE_BACKUP,
					},
				},
			},
		},
	}, nil
}

// Backup implements the Backup interface
func (b BackupServiceImplementation) Backup(
	ctx context.Context,
	request *backup.BackupRequest,
) (*backup.BackupResult, error) {
	contextLogger := log.FromContext(ctx)

	contextLogger.Info("Starting backup")

	backupConfig, err := decoder.DecodeBackupLenient(request.BackupDefinition)
	if err != nil {
		contextLogger.Error(err, "while getting backup definition")
		return nil, err
	}

	configuration, err := config.NewFromClusterJSON(request.ClusterDefinition)
	if err != nil {
		return nil, err
	}

	archiveKey := configuration.GetArchiveObjectKey()
	var archive pgbackrestv1.Archive
	if err := b.Client.Get(ctx, archiveKey, &archive); err != nil {
		contextLogger.Error(err, "while getting archive", "key", archiveKey)
		return nil, err
	}

	run := backupRun{
		target: newStatusTarget(&archive, configuration.Stanza),
		// Unless the Archive disables it (createStanza=Disabled) the stanza is created here;
		// otherwise it is expected to be managed out of band.
		createStanza: archive.Spec.Configuration.ShouldCreateStanzaOnBackup(),
		metadata: newBackupResultMetadata(
			configuration.Cluster.UID, configuration.Stanza, &archive.Spec.Configuration).toMap(),
	}

	failed := func(err error) (*backup.BackupResult, error) {
		recordBackupOutcome(ctx, b, run, nil, time.Time{}, err)
		return nil, err
	}

	if err := fileutils.EnsureDirectoryExists(postgres.BackupTemporaryDirectory); err != nil {
		contextLogger.Error(err, "Cannot create backup temporary directory", "err", err)
		return failed(err)
	}

	backupCmd := pgbackrestBackup.NewBackupCommand(
		&archive.Spec.Configuration,
		backupConfig.Spec.PluginConfiguration,
		b.PGDataPath,
	)

	// We need to connect to PostgreSQL and to do that we need
	// PGHOST (and the like) to be available
	osEnvironment := utils.SanitizedEnviron()
	env, err := pgbackrestCredentials.EnvSetBackupCloudCredentials(
		ctx,
		b.Client,
		archive.Namespace,
		&archive.Spec.Configuration,
		osEnvironment)
	if err != nil {
		contextLogger.Error(err, "while setting backup cloud credentials")
		return failed(err)
	}
	run.env = env

	return b.runBackup(ctx, backupCmd, run)
}

// pgbackrestBackupRunner is what the Backup RPC needs from pgBackRest once the Archive has been read.
type pgbackrestBackupRunner interface {
	CreatePgbackrestStanza(ctx context.Context, stanza string, env []string) error
	Take(ctx context.Context, backupName string, stanza string, env []string, backupTemporaryDirectory string) error
	GetExecutedBackupInfo(
		ctx context.Context, backupName string, stanza string, env []string,
	) (single, full *catalog.Catalog, err error)
}

// backupRun describes one backup once the Archive has been read.
type backupRun struct {
	target       statusTarget
	createStanza bool
	env          []string
	metadata     map[string]string
}

// runBackup takes the backup and records its outcome in the Archive status.
func (b BackupServiceImplementation) runBackup(
	ctx context.Context,
	cmd pgbackrestBackupRunner,
	run backupRun,
) (result *backup.BackupResult, err error) {
	contextLogger := log.FromContext(ctx)

	defer func() {
		if err != nil {
			recordBackupOutcome(ctx, b, run, nil, time.Time{}, err)
		}
	}()

	stanza := run.target.stanza
	if run.createStanza {
		if err = cmd.CreatePgbackrestStanza(ctx, stanza, run.env); err != nil {
			contextLogger.Error(err, "while initializing pgbackrest stanza")
			return nil, err
		}
	}

	backupName := fmt.Sprintf("backup-%v", pgTime.ToCompactISO8601(time.Now()))

	if err = cmd.Take(ctx, backupName, stanza, run.env, postgres.BackupTemporaryDirectory); err != nil {
		contextLogger.Error(err, "while taking backup")
		return nil, err
	}

	readStartedAt := time.Now()
	executedBackupInfo, fullCatalog, err := cmd.GetExecutedBackupInfo(
		withCatalogReadTimeout(ctx), backupName, stanza, run.env)
	if err != nil {
		contextLogger.Error(err, "while getting executed backup info")
		return nil, err
	}
	if len(executedBackupInfo.Backups) == 0 {
		err = fmt.Errorf("backup %q is missing from the catalog after it was taken", backupName)
		contextLogger.Error(err, "while getting executed backup info")
		return nil, err
	}

	recordBackupOutcome(ctx, b, run, fullCatalog, readStartedAt, nil)

	contextLogger.Info("Backup completed", "backup", executedBackupInfo.Backups[0].ID)
	return &backup.BackupResult{
		BackupId:   executedBackupInfo.Backups[0].ID,
		BackupName: executedBackupInfo.Backups[0].Annotations[catalog.BackupNameAnnotation],
		StartedAt:  executedBackupInfo.Backups[0].Time.Start,
		StoppedAt:  executedBackupInfo.Backups[0].Time.Stop,
		BeginWal:   executedBackupInfo.Backups[0].WAL.Start,
		EndWal:     executedBackupInfo.Backups[0].WAL.Stop,
		BeginLsn:   executedBackupInfo.Backups[0].LSN.Start,
		EndLsn:     executedBackupInfo.Backups[0].LSN.Stop,
		InstanceId: b.InstanceName,
		Online:     true,
		Metadata:   run.metadata,
	}, nil
}

// recordBackupOutcome writes the result of a backup into the Archive status: the failed time when the
// backup failed, the recovery window of the full catalog otherwise. A failure to write is only logged,
// it must not turn a finished backup into a failed one.
func recordBackupOutcome(
	ctx context.Context,
	b BackupServiceImplementation,
	run backupRun,
	full *catalog.Catalog,
	readStartedAt time.Time,
	takeErr error,
) {
	contextLogger := log.FromContext(ctx)

	// The RPC context may already be cancelled, which is the very failure to record, and must not hold the RPC back.
	writeCtx, cancel := statusWriteContext(ctx)
	defer cancel()

	if takeErr != nil {
		if err := setLastFailedBackupTime(writeCtx, b.APIReader, b.Client, run.target, time.Now()); err != nil {
			contextLogger.Error(err, "while recording the failed backup time")
		}
		return
	}

	snap := newCatalogSnapshot(full, run.target.stanza, run.target.repositories, readStartedAt)
	update, err := updateRecoveryWindow(writeCtx, b.APIReader, b.Client, run.target, snap)
	if err != nil {
		contextLogger.Error(err, "while updating the recovery window")
		return
	}
	logWindowUpdate(ctx, run.target.stanza, update, full)
}
