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
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
	pgbackrestCommand "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/command"
)

// catalogReadTimeout bounds every single `pgbackrest info` call: a hung repository must not hold
// a backup back. A lookup that runs several calls gets the budget for each of them.
const catalogReadTimeout = 5 * time.Minute

func withCatalogReadTimeout(ctx context.Context) context.Context {
	return pgbackrestCommand.WithQueryTimeout(ctx, catalogReadTimeout)
}

// statusWriteTimeout bounds the Archive status writes made outside a request that has its own deadline.
const statusWriteTimeout = 30 * time.Second

// statusWriteContext detaches a status write from the cancellation of ctx but keeps it bounded.
func statusWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), statusWriteTimeout)
}

// catalogSnapshot is what one read of the backup catalog says about the recovery window.
type catalogSnapshot struct {
	ReadStartedAt time.Time
	Completeness  catalog.Completeness
	First         *time.Time
	Last          *time.Time
	// Repositories is the key of the repository set the catalog was read from.
	Repositories string
	// RepositoryBackups holds whole seconds, ordered by Repo.
	RepositoryBackups []pgbackrestv1.RepositoryBackups
}

func newCatalogSnapshot(
	c *catalog.Catalog,
	stanza string,
	repositories repositorySet,
	readStartedAt time.Time,
) catalogSnapshot {
	snap := catalogSnapshot{
		ReadStartedAt: wholeSeconds(readStartedAt),
		Completeness:  catalog.CatalogUnusable,
		Repositories:  repositories.key,
	}
	if c == nil {
		return snap
	}

	snap.Completeness = c.Completeness(stanza, repositories.count)
	snap.First = c.GetFirstRecoverabilityPoint()
	snap.Last = c.GetLastSuccessfulBackupTime()
	for _, last := range c.LastBackupsByRepository() {
		snap.RepositoryBackups = append(snap.RepositoryBackups, pgbackrestv1.RepositoryBackups{
			Repo:               int32(last.Repo), //nolint:gosec // a repository number is small
			LastFullBackupTime: newMetaTime(last.Full),
			LastDiffBackupTime: newMetaTime(last.Diff),
			LastIncrBackupTime: newMetaTime(last.Incr),
		})
	}
	return snap
}

// mergeRepositoryBackups puts the entries of read over the stored ones, repository by repository.
func mergeRepositoryBackups(stored, read []pgbackrestv1.RepositoryBackups) []pgbackrestv1.RepositoryBackups {
	var merged []pgbackrestv1.RepositoryBackups
	for idx := range stored {
		repo := stored[idx].Repo
		if !slices.ContainsFunc(read, func(r pgbackrestv1.RepositoryBackups) bool { return r.Repo == repo }) {
			merged = append(merged, *stored[idx].DeepCopy())
		}
	}
	for idx := range read {
		merged = append(merged, *read[idx].DeepCopy())
	}
	slices.SortFunc(merged, func(a, b pgbackrestv1.RepositoryBackups) int { return int(a.Repo) - int(b.Repo) })
	return merged
}

// repositorySet describes the repositories of an Archive the catalog is read from.
type repositorySet struct {
	count int
	// key identifies the set regardless of the order of the repositories: reordering them keeps the window,
	// but its repositoryBackups describe the old repository numbers until the next catalog read.
	key string
}

func newRepositorySet(configuration *pgbackrestApi.PgbackrestConfiguration) repositorySet {
	locations := make([][]string, len(configuration.Repositories))
	for idx := range configuration.Repositories {
		repository := &configuration.Repositories[idx]
		locations[idx] = []string{repository.EndpointURL, repository.Bucket, repository.DestinationPath}
	}
	slices.SortFunc(locations, slices.Compare)

	// Marshalling a list of strings cannot fail.
	key, _ := json.Marshal(locations)
	return repositorySet{count: len(locations), key: string(key)}
}

// windowBelongsTo tells whether the stored window was read from the repository set with the given key.
func windowBelongsTo(window pgbackrestv1.RecoveryWindow, repositoriesKey string) bool {
	return window.Repositories == repositoriesKey
}

// forRepositories returns the window to merge into for the given repository set: the stored one, or
// an empty one keeping only the last failed backup time when it was read from another set.
func forRepositories(window pgbackrestv1.RecoveryWindow, repositoriesKey string) pgbackrestv1.RecoveryWindow {
	if windowBelongsTo(window, repositoriesKey) {
		return copyRecoveryWindow(window)
	}
	return pgbackrestv1.RecoveryWindow{
		LastFailedBackupTime: window.DeepCopy().LastFailedBackupTime,
		Repositories:         repositoriesKey,
	}
}

// maxClockSkew is how far a stored read time may be ahead of a new snapshot and still be trusted.
const maxClockSkew = 5 * time.Minute

// mergeRecoveryWindow folds a snapshot into the stored window. Anything but windowWritten
// means there is nothing to write to the status. futureReadIgnored tells that a stored read
// time too far ahead of the snapshot was not allowed to make it stale.
func mergeRecoveryWindow(
	current pgbackrestv1.RecoveryWindow,
	snap catalogSnapshot,
) (merged pgbackrestv1.RecoveryWindow, outcome windowOutcome, futureReadIgnored bool) {
	if snap.Completeness == catalog.CatalogUnusable {
		return copyRecoveryWindow(current), windowCatalogUnusable, false
	}

	// Before the staleness check: the read times of another repository set say nothing about this one.
	merged = forRepositories(current, snap.Repositories)

	// The API server keeps whole seconds only, so compare at that precision.
	readAt := wholeSeconds(snap.ReadStartedAt)
	// A writer with a wrong clock must not freeze the window until real time catches up.
	latestTrusted, futureReadIgnored := latestTrustedCatalogRead(merged, readAt.Add(maxClockSkew))
	if !readAt.After(latestTrusted) {
		return copyRecoveryWindow(current), windowStaleSnapshot, false
	}

	switch snap.Completeness {
	case catalog.CatalogFull:
		merged.FirstRecoverabilityPoint = newMetaTime(snap.First)
		merged.LastSuccessfulBackupTime = newMetaTime(snap.Last)
		merged.LastFullCatalogReadTime = newMetaTime(&readAt)
		merged.RepositoryBackups = mergeRepositoryBackups(nil, snap.RepositoryBackups)
	case catalog.CatalogPartial:
		if merged.FirstRecoverabilityPoint == nil {
			merged.FirstRecoverabilityPoint = newMetaTime(snap.First)
		}
		if snap.Last != nil {
			last := wholeSeconds(*snap.Last)
			if merged.LastSuccessfulBackupTime == nil || last.After(merged.LastSuccessfulBackupTime.Time) {
				merged.LastSuccessfulBackupTime = newMetaTime(&last)
			}
		}
		merged.RepositoryBackups = mergeRepositoryBackups(merged.RepositoryBackups, snap.RepositoryBackups)
		merged.LastPartialCatalogReadTime = newMetaTime(&readAt)
	default:
		return copyRecoveryWindow(current), windowCatalogUnusable, false
	}

	return merged, windowWritten, futureReadIgnored
}

// latestTrustedCatalogRead returns the latest stored read time not after trustedUntil, and whether a
// later one was left out.
func latestTrustedCatalogRead(
	w pgbackrestv1.RecoveryWindow,
	trustedUntil time.Time,
) (latest time.Time, untrustedFound bool) {
	for _, t := range []*metav1.Time{w.LastFullCatalogReadTime, w.LastPartialCatalogReadTime} {
		if t == nil {
			continue
		}
		readAt := wholeSeconds(t.Time)
		switch {
		case readAt.After(trustedUntil):
			untrustedFound = true
		case readAt.After(latest):
			latest = readAt
		}
	}
	return latest, untrustedFound
}

func latestCatalogRead(w pgbackrestv1.RecoveryWindow) time.Time {
	var latest time.Time
	for _, t := range []*metav1.Time{w.LastFullCatalogReadTime, w.LastPartialCatalogReadTime} {
		if t != nil && wholeSeconds(t.Time).After(latest) {
			latest = wholeSeconds(t.Time)
		}
	}
	return latest
}

func copyRecoveryWindow(w pgbackrestv1.RecoveryWindow) pgbackrestv1.RecoveryWindow {
	return *w.DeepCopy()
}

func wholeSeconds(t time.Time) time.Time {
	return t.UTC().Truncate(time.Second)
}

func newMetaTime(t *time.Time) *metav1.Time {
	if t == nil {
		return nil
	}
	v := metav1.NewTime(wholeSeconds(*t))
	return &v
}

// archiveIdentity is the UID and generation of the Archive whose configuration was used to read the catalog.
type archiveIdentity struct {
	UID        types.UID
	Generation int64
}

func (id archiveIdentity) matches(archive *pgbackrestv1.Archive) bool {
	return archive.UID == id.UID && archive.Generation == id.Generation
}

// statusTarget is the stanza entry of the Archive status that a catalog read or a backup is recorded in.
type statusTarget struct {
	archiveKey   client.ObjectKey
	expect       archiveIdentity
	stanza       string
	repositories repositorySet
}

func newStatusTarget(archive *pgbackrestv1.Archive, stanza string) statusTarget {
	return statusTarget{
		archiveKey:   client.ObjectKeyFromObject(archive),
		expect:       archiveIdentity{UID: archive.UID, Generation: archive.Generation},
		stanza:       stanza,
		repositories: newRepositorySet(&archive.Spec.Configuration),
	}
}

// windowOutcome tells what updateRecoveryWindow did with a snapshot.
type windowOutcome int

const (
	// The zero value is no outcome: an update that failed reports none.
	windowWritten windowOutcome = iota + 1
	windowStaleSnapshot
	windowArchiveChanged
	windowCatalogUnusable
)

func (o windowOutcome) String() string {
	switch o {
	case windowWritten:
		return "written"
	case windowStaleSnapshot:
		return "stale snapshot"
	case windowArchiveChanged:
		return "archive identity changed"
	case windowCatalogUnusable:
		return "catalog unusable"
	default:
		return fmt.Sprintf("windowOutcome(%d)", int(o))
	}
}

// windowUpdate is the result of updateRecoveryWindow.
type windowUpdate struct {
	outcome windowOutcome
	// archive is the Archive as the API server holds it after the attempt: the object returned
	// by the status update when it wrote, the fresh read otherwise.
	archive *pgbackrestv1.Archive
	// window is the stanza's entry of archive.
	window pgbackrestv1.RecoveryWindow
	// futureReadIgnored tells that a stored read time from the future was not trusted.
	futureReadIgnored bool
}

// updateRecoveryWindow writes the snapshot into the stanza's entry of the Archive status. The Archive is
// read through reader on every attempt: a cached read would return the same stale resourceVersion after a conflict.
func updateRecoveryWindow(
	ctx context.Context,
	reader client.Reader,
	writer client.Client,
	target statusTarget,
	snap catalogSnapshot,
) (windowUpdate, error) {
	var update windowUpdate
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var archive pgbackrestv1.Archive
		if err := reader.Get(ctx, target.archiveKey, &archive); err != nil {
			return err
		}
		update = windowUpdate{
			archive: &archive,
			window:  copyRecoveryWindow(archive.Status.StanzaRecoveryWindow[target.stanza]),
		}

		// The Archive was recreated or its repositories changed while the catalog was being read.
		if !target.expect.matches(&archive) {
			update.outcome = windowArchiveChanged
			return nil
		}

		merged, outcome, futureReadIgnored := mergeRecoveryWindow(update.window, snap)
		update.outcome, update.futureReadIgnored = outcome, futureReadIgnored
		if outcome != windowWritten {
			return nil
		}

		if err := writeStanzaWindow(ctx, writer, &archive, target.stanza, merged); err != nil {
			return err
		}
		update.window = copyRecoveryWindow(archive.Status.StanzaRecoveryWindow[target.stanza])
		return nil
	})
	return update, err
}

// setLastFailedBackupTime records a failed backup time, never moving the stored value backwards. A window
// of another repository set is dropped and the entry stays unread for the current set.
func setLastFailedBackupTime(
	ctx context.Context,
	reader client.Reader,
	writer client.Client,
	target statusTarget,
	failedAt time.Time,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var archive pgbackrestv1.Archive
		if err := reader.Get(ctx, target.archiveKey, &archive); err != nil {
			return err
		}

		// The failure belongs to a backup of the Archive as it was when the backup started.
		if !target.expect.matches(&archive) {
			return nil
		}

		stored := archive.Status.StanzaRecoveryWindow[target.stanza]
		window := forRepositories(stored, target.repositories.key)
		failed := wholeSeconds(failedAt)
		newer := window.LastFailedBackupTime == nil || failed.After(wholeSeconds(window.LastFailedBackupTime.Time))
		if !newer && windowBelongsTo(stored, target.repositories.key) {
			return nil
		}
		if newer {
			window.LastFailedBackupTime = newMetaTime(&failed)
		}

		return writeStanzaWindow(ctx, writer, &archive, target.stanza, window)
	})
}

// logWindowUpdate leaves a trace of every snapshot that was not written: on a fleet, a window that
// stops moving has nothing else to be diagnosed by.
func logWindowUpdate(ctx context.Context, stanza string, update windowUpdate, c *catalog.Catalog) {
	contextLogger := log.FromContext(ctx).WithValues("stanza", stanza, "outcome", update.outcome.String())

	if update.futureReadIgnored {
		contextLogger.Info("Ignoring a stored catalog read time from the future: the clock of its writer is probably wrong",
			"maxClockSkew", maxClockSkew.String())
	}

	switch update.outcome {
	case windowCatalogUnusable:
		var details []any
		if c != nil {
			details = append(details,
				"catalogStanza", c.Stanza,
				"stanzaStatus", c.Status.Code,
				"repositoryStatuses", describeRepoStatuses(c))
		}
		contextLogger.Warning("Not recording the recovery window: the catalog cannot be used", details...)
	case windowArchiveChanged:
		contextLogger.Info("Not recording the recovery window: the Archive changed while the catalog was read")
	case windowStaleSnapshot:
		contextLogger.Info("Not recording the recovery window: a newer catalog read is already recorded")
	case windowWritten:
	}
}

func writeStanzaWindow(
	ctx context.Context,
	writer client.Client,
	archive *pgbackrestv1.Archive,
	stanza string,
	window pgbackrestv1.RecoveryWindow,
) error {
	if archive.Status.StanzaRecoveryWindow == nil {
		archive.Status.StanzaRecoveryWindow = make(map[string]pgbackrestv1.RecoveryWindow)
	}
	archive.Status.StanzaRecoveryWindow[stanza] = window

	return writer.Status().Update(ctx, archive)
}
