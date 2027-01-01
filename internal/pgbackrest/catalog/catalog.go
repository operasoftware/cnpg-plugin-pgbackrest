/*
Copyright The CloudNativePG Contributors
Copyright 2025, Opera Norway AS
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

// Package catalog is the implementation of a backup catalog
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/types"
)

const (
	// LatestTimelineID is used to mark the "latest" timeline option
	LatestTimelineID = -1
	// BackupNameAnnotation is used to add CNPG backup name to the pgBackRest backup's
	// metadata as an annotation. This makes it possible to trace specific backup to
	// a Backup resource.
	BackupNameAnnotation = "cnpg-backup-name"
)

// ParseCatalogsFromPgbackrestInfo parses the JSON array emitted by "pgbackrest info --output=json"
// into one Catalog per stanza.
func ParseCatalogsFromPgbackrestInfo(rawJSON string) ([]Catalog, error) {
	var result []Catalog
	if err := json.Unmarshal([]byte(rawJSON), &result); err != nil {
		return nil, err
	}
	return result, nil
}

// NewCatalogFromPgbackrestInfo parses the output of pgbackrest info expecting a single stanza.
func NewCatalogFromPgbackrestInfo(rawJSON string) (*Catalog, error) {
	result, err := ParseCatalogsFromPgbackrestInfo(rawJSON)
	if err != nil {
		return nil, err
	}
	if len(result) != 1 {
		return nil, fmt.Errorf("expected one catalog, got %d", len(result))
	}
	return &result[0], nil
}

// LatestBackupInfo gets the information about the latest successful backup
func (catalog *Catalog) LatestBackupInfo() *PgbackrestBackup {
	if len(catalog.Backups) == 0 {
		return nil
	}

	// Skip errored backups and return the latest valid one
	for i := len(catalog.Backups) - 1; i >= 0; i-- {
		if catalog.Backups[i].isBackupDone() {
			return &catalog.Backups[i]
		}
	}

	return nil
}

// GetLastSuccessfulBackupTime gets the end time of the last successful backup or nil if no backup was successful
func (catalog *Catalog) GetLastSuccessfulBackupTime() *time.Time {
	var lastSuccessfulBackup *time.Time
	if lastSuccessfulBackupInfo := catalog.LatestBackupInfo(); lastSuccessfulBackupInfo != nil {
		stop := time.Unix(lastSuccessfulBackupInfo.Time.Stop, 0)
		return &stop
	}
	return lastSuccessfulBackup
}

// GetBackupIDs returns the list of backup IDs in the catalog
func (catalog *Catalog) GetBackupIDs() []string {
	backupIDs := make([]string, len(catalog.Backups))
	for idx, pgbackrestBackup := range catalog.Backups {
		backupIDs[idx] = pgbackrestBackup.ID
	}
	return backupIDs
}

// FirstRecoverabilityPoint gets the start time of the first backup in
// the catalog
func (catalog *Catalog) FirstRecoverabilityPoint() *time.Time {
	if len(catalog.Backups) == 0 {
		return nil
	}

	// Skip errored backups and return the first valid one
	for _, pgbackrestBackup := range catalog.Backups {
		if !pgbackrestBackup.isBackupDone() {
			continue
		}
		stop := time.Unix(pgbackrestBackup.Time.Stop, 0)
		return &stop
	}

	return nil
}

// GetFirstRecoverabilityPoint see FirstRecoverabilityPoint. This is needed to adhere to the common backup interface.
func (catalog *Catalog) GetFirstRecoverabilityPoint() *time.Time {
	return catalog.FirstRecoverabilityPoint()
}

// GetBackupMethod returns the backup method
func (catalog Catalog) GetBackupMethod() string {
	return "pgbackrest"
}

type recoveryTargetAdapter interface {
	GetBackupID() string
	GetTargetTime() string
	GetTargetLSN() string
	GetTargetTLI() string
}

// FindBackupInfo finds the backup info that should be used to file
// a PITR request via target parameters specified within `RecoveryTarget`
func (catalog *Catalog) FindBackupInfo(
	recoveryTarget recoveryTargetAdapter,
) (*PgbackrestBackup, error) {
	// TODO: Right now specific backup is used but there is no support for full PITR.
	// Maybe just let pgbackrest handle things? That would require taking restore type
	// and target values.

	// Check that BackupID is not empty. In such case, always use the
	// backup ID provided by the user.
	if recoveryTarget.GetBackupID() != "" {
		return catalog.findBackupFromID(recoveryTarget.GetBackupID())
	}

	// The user has not specified any backup ID. As a result we need
	// to automatically detect the backup from which to start the
	// recovery process.

	// Set the timeline
	// if target timeline is not an integer, it will be ignored actually despite
	// officially only "latest" being a valid string value. This matches the barman
	// plugin behavior.
	targetTimeline, err := strconv.ParseInt(recoveryTarget.GetTargetTLI(), 10, 64)
	if err != nil {
		targetTimeline = -1
	}

	// The first step is to check any time based research
	if t := recoveryTarget.GetTargetTime(); t != "" {
		return catalog.findClosestBackupFromTargetTime(t, targetTimeline)
	}

	// The second step is to check any LSN based research
	if t := recoveryTarget.GetTargetLSN(); t != "" {
		return catalog.findClosestBackupFromTargetLSN(t, targetTimeline)
	}

	// The fallback is to use the latest available backup in chronological order
	return catalog.findLatestBackupFromTimeline(targetTimeline), nil
}

func (catalog *Catalog) findClosestBackupFromTargetLSN(
	targetLSNString string,
	targetTimeline int64,
) (*PgbackrestBackup, error) {
	targetLSN := types.LSN(targetLSNString)
	if _, err := targetLSN.Parse(); err != nil {
		return nil, fmt.Errorf("while parsing recovery target targetLSN: %s", err.Error())
	}
	for i := len(catalog.Backups) - 1; i >= 0; i-- {
		pgbackrestBackup := catalog.Backups[i]
		startTimeline, err := pgbackrestBackup.startTimeline()
		if err != nil {
			continue
		}
		if !pgbackrestBackup.isBackupDone() {
			continue
		}
		if (startTimeline <= targetTimeline || targetTimeline == LatestTimelineID) &&
			types.LSN(pgbackrestBackup.LSN.Stop).Less(targetLSN) {
			return &catalog.Backups[i], nil
		}
	}
	return nil, nil
}

func (catalog *Catalog) findClosestBackupFromTargetTime(
	targetTimeString string,
	targetTimeline int64,
) (*PgbackrestBackup, error) {
	var startTimeline int64
	targetTime, err := types.ParseTargetTime(nil, targetTimeString)
	if err != nil {
		return nil, fmt.Errorf("while parsing recovery target targetTime: %s", err.Error())
	}
	for i := len(catalog.Backups) - 1; i >= 0; i-- {
		pgbackrestBackup := catalog.Backups[i]
		startTimeline, err = pgbackrestBackup.startTimeline()
		if err != nil {
			continue
		}
		if !pgbackrestBackup.isBackupDone() {
			continue
		}
		// Backups are iterated from newest to oldest, so the first backup that spans
		// the timeline is the latest one unless it has finished after the specified
		// restore time.
		if (startTimeline <= targetTimeline ||
			targetTimeline == LatestTimelineID) &&
			!time.Unix(pgbackrestBackup.Time.Stop, 0).After(targetTime) {
			return &catalog.Backups[i], nil
		}
	}
	return nil, nil
}

func (catalog *Catalog) findLatestBackupFromTimeline(targetTimeline int64) *PgbackrestBackup {
	var err error
	var startTimeline int64
	for i := len(catalog.Backups) - 1; i >= 0; i-- {
		pgbackrestBackup := catalog.Backups[i]
		startTimeline, err = pgbackrestBackup.startTimeline()
		if err != nil {
			continue
		}
		if !pgbackrestBackup.isBackupDone() {
			continue
		}
		// Backups are iterated from newest to oldest, so the first backup that spans
		// the timeline is the latest one.
		if startTimeline <= targetTimeline || targetTimeline == LatestTimelineID {
			return &catalog.Backups[i]
		}
	}

	return nil
}

func (catalog *Catalog) findBackupFromID(backupID string) (*PgbackrestBackup, error) {
	if backupID == "" {
		return nil, fmt.Errorf("no backupID provided")
	}
	for _, pgbackrestBackup := range catalog.Backups {
		if !pgbackrestBackup.isBackupDone() {
			continue
		}
		if pgbackrestBackup.ID == backupID {
			return &pgbackrestBackup, nil
		}
	}
	return nil, fmt.Errorf("no backup found with ID %s", backupID)
}

// FindBackupFromAnnotatedName returns the latest completed backup with the custom CNPG
// annotation set to the provided name, or nil if no matching completed backup exists.
func (catalog *Catalog) FindBackupFromAnnotatedName(
	ctx context.Context,
	backupName string,
) *PgbackrestBackup {
	if backupName == "" {
		return nil
	}

	// This function is usually called to retrieve the latest backup so it's more efficient
	// to iterate from the end.
	for i := len(catalog.Backups) - 1; i >= 0; i-- {
		pgbackrestBackup := catalog.Backups[i]
		if pgbackrestBackup.Annotations[BackupNameAnnotation] != backupName {
			continue
		}
		if !pgbackrestBackup.isBackupDone() {
			log.FromContext(ctx).Warning(
				"Found matching backup that is not completed yet",
				"name", backupName,
				"backupID", pgbackrestBackup.ID,
				"stanza", catalog.Stanza,
				"startTime", pgbackrestBackup.Time.Start,
				"stopTime", pgbackrestBackup.Time.Stop,
			)
			continue
		}
		return &catalog.Backups[i]
	}
	return nil
}

// PgbackrestBackupLSN represents an LSN range the backup contains
type PgbackrestBackupLSN struct {
	// The LSN where the backup started
	Start string `json:"start"`
	// The LSN where the backup ended
	Stop string `json:"stop"`
}

// PgbackrestBackupDatabase contains identifying metadata of the database in the stanza
type PgbackrestBackupDatabase struct {
	ID       int    `json:"id"`
	RepoKey  int    `json:"repo-key"`
	SystemID int64  `json:"system-id,omitempty"`
	Version  string `json:"version,omitempty"`
}

// PgbackrestWALArchive represents a pgBackRest WAL archive for a specific database
type PgbackrestWALArchive struct {
	ID string `json:"id"`
	// First WAL in the archive
	Min string `json:"min"`
	// Last WAL in the archive
	Max      string                   `json:"max"`
	Database PgbackrestBackupDatabase `json:"database"`
}

// PgbackrestBackupWALArchive represents a WAL archive range the backup contains
type PgbackrestBackupWALArchive struct {
	// The WAL where the backup started
	Start string `json:"start"`
	// The WAL where the backup ended
	Stop string `json:"stop"`
}

// PgbackrestBackupTime represents a time span of the creation of a single backup
type PgbackrestBackupTime struct {
	// The moment where the backup started
	Start int64 `json:"start"`

	// The moment where the backup ended
	Stop int64 `json:"stop"`
}

// PgbackrestToolInfo describes the pgBackRest version and repository format that created a backup.
type PgbackrestToolInfo struct {
	Format  int    `json:"format"`
	Version string `json:"version"`
}

// PgbackrestRepositorySizes contains compressed repository byte counters for a backup.
type PgbackrestRepositorySizes struct {
	Delta    int64  `json:"delta"`
	DeltaMap *int64 `json:"delta-map,omitempty"`
	Size     *int64 `json:"size,omitempty"`
	SizeMap  *int64 `json:"size-map,omitempty"`
}

// PgbackrestBackupSizes contains uncompressed database and repository byte counters for a backup.
type PgbackrestBackupSizes struct {
	Delta      int64                     `json:"delta"`
	Size       int64                     `json:"size"`
	Repository PgbackrestRepositorySizes `json:"repository"`
}

// PgbackrestBackup represent a backup as created by pgbackrest
type PgbackrestBackup struct {
	Annotations map[string]string `json:"annotation,omitempty"`

	Time     PgbackrestBackupTime       `json:"timestamp"`
	WAL      PgbackrestBackupWALArchive `json:"archive"`
	LSN      PgbackrestBackupLSN        `json:"lsn"`
	Database PgbackrestBackupDatabase   `json:"database"`
	Backrest PgbackrestToolInfo         `json:"backrest"`
	Sizes    PgbackrestBackupSizes      `json:"info"`
	HasError *bool                      `json:"error,omitempty"`

	// The ID of the backup - reusing pgbackrest's label
	ID string `json:"label"`
	// The ID of the previous backup for incremental and differential backups
	Prior string `json:"prior,omitempty"`
	// Other backups referenced by this backup
	References []string `json:"reference,omitempty"`

	// Backup type
	Type string `json:"type"`
}

// Catalog represents a catalog of archive and backup storages of a specific stanza
type Catalog struct {
	Archive    []PgbackrestWALArchive     `json:"archive"`
	Backups    []PgbackrestBackup         `json:"backup"`
	Stanza     string                     `json:"name"`
	Databases  []PgbackrestBackupDatabase `json:"db"`
	Encryption string                     `json:"cipher"`
	Status     PgbackrestStanzaStatus     `json:"status"`
	Repos      []PgbackrestRepo           `json:"repo"`
}

// PgbackrestOperationLock describes lock state and byte progress for an active stanza operation.
type PgbackrestOperationLock struct {
	Held           bool   `json:"held"`
	TotalBytes     *int64 `json:"size,omitempty"`
	CompletedBytes *int64 `json:"size-cplt,omitempty"`
}

// PgbackrestRepoLock describes per-repository byte progress for an active backup.
type PgbackrestRepoLock struct {
	Key            int   `json:"key"`
	TotalBytes     int64 `json:"size"`
	CompletedBytes int64 `json:"size-cplt"`
}

// PgbackrestBackupLock describes stanza backup lock state and per-repository byte progress.
type PgbackrestBackupLock struct {
	PgbackrestOperationLock
	Repos []PgbackrestRepoLock `json:"repo,omitempty"`
}

// PgbackrestStanzaLocks groups active backup and restore lock states reported for a stanza.
type PgbackrestStanzaLocks struct {
	Backup  PgbackrestBackupLock    `json:"backup"`
	Restore PgbackrestOperationLock `json:"restore"`
}

const (
	// StanzaStatusCodeOk means everything that was asked about could be read and is consistent.
	StanzaStatusCodeOk = 0
	// StanzaStatusCodeMissing means the stanza has not been created in the repository yet
	// (its archive.info is absent); WAL archiving cannot succeed until stanza-create runs.
	StanzaStatusCodeMissing = 1
	// StanzaStatusCodeNoBackup means the repository could be read in full and holds no backup yet.
	StanzaStatusCodeNoBackup = 2
	// StanzaStatusCodeMixed means the repositories of the stanza do not all report the same
	// status. With one repository holding backups and another still empty this is the
	// expected answer, so it says nothing about any repository having failed.
	StanzaStatusCodeMixed = 4
)

// PgbackrestStanzaStatus is the "status" object that "pgbackrest info" reports for a
// stanza.
type PgbackrestStanzaStatus struct {
	Code    int                   `json:"code"`
	Message string                `json:"message"`
	Lock    PgbackrestStanzaLocks `json:"lock,omitempty"`
}

// StanzaMissing reports whether "pgbackrest info" says the stanza has not been created
// in the repository yet, i.e. WAL archiving cannot work until stanza-create is run.
func (catalog *Catalog) StanzaMissing() bool {
	return catalog.Status.Code == StanzaStatusCodeMissing
}

// DatabaseVersion returns the PostgreSQL version string recorded for (dbID, repoKey),
// or an empty string if no matching entry exists.
func (catalog *Catalog) DatabaseVersion(dbID, repoKey int) string {
	for _, db := range catalog.Databases {
		if db.ID == dbID && db.RepoKey == repoKey {
			return db.Version
		}
	}
	return ""
}

// PgbackrestRepo is one of the repositories of a stanza, as "pgbackrest info" reports it.
type PgbackrestRepo struct {
	// The one-based index of the repository in the pgbackrest configuration
	Key    int    `json:"key"`
	Cipher string `json:"cipher,omitempty"`
	// "pgbackrest info" does not fail when one repository cannot be read: it reports the
	// failure here and still returns what the other repositories hold.
	Status PgbackrestStanzaStatus `json:"status"`
}

// DescribesRepositories reports whether the catalog is a complete and consistent
// description of the given number of repositories — what a caller needs before
// concluding that a backup absent from it does not exist anymore.
func (catalog *Catalog) DescribesRepositories(repositories int) bool {
	// pgBackRest writes a backup to a single repository, so a stanza spanning several
	// reports "mixed" as a matter of course; what the repositories themselves report decides.
	if catalog.Status.Code != StanzaStatusCodeMixed && !describesContent(catalog.Status.Code) {
		return false
	}

	if len(catalog.Repos) != repositories {
		return false
	}

	for _, repo := range catalog.Repos {
		if !describesContent(repo.Status.Code) {
			return false
		}
	}

	return true
}

// DescribeStatus returns a human-readable summary of the stanza and repository statuses
// reported by "pgbackrest info".
func (catalog *Catalog) DescribeStatus() string {
	status := fmt.Sprintf("stanza status %d (%q)", catalog.Status.Code, catalog.Status.Message)
	if len(catalog.Repos) == 0 {
		return status
	}

	repos := make([]string, 0, len(catalog.Repos))
	for _, repo := range catalog.Repos {
		repos = append(repos, fmt.Sprintf("repo%d=%d (%q)", repo.Key, repo.Status.Code, repo.Status.Message))
	}
	return fmt.Sprintf("%s; repositories: %s", status, strings.Join(repos, ", "))
}

// describesContent tells whether a status code belongs to a repository whose content
// could be read in full; an empty repository has been read as completely as a used one.
func describesContent(statusCode int) bool {
	return statusCode == StanzaStatusCodeOk || statusCode == StanzaStatusCodeNoBackup
}

// IsDone reports whether the backup has valid positive start and stop timestamps.
func (b *PgbackrestBackup) IsDone() bool {
	return b.Time.Start > 0 && b.Time.Stop > 0
}

// UsesBlockIncremental reports whether the backup recorded block-incremental map sizes.
func (b *PgbackrestBackup) UsesBlockIncremental() bool {
	return b.Sizes.Repository.SizeMap != nil && b.Sizes.Repository.DeltaMap != nil
}

func (b *PgbackrestBackup) isBackupDone() bool {
	return b.IsDone()
}

func (b *PgbackrestBackup) startTimeline() (int64, error) {
	return strconv.ParseInt(b.WAL.Start[:8], 16, 0)
}

func (b *PgbackrestBackup) stopTimeline() (int64, error) { // nolint: unused
	// TODO: Is this method needed?
	return strconv.ParseInt(b.WAL.Stop[:8], 16, 0)
}
