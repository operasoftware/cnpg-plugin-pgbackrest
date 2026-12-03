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
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	cnpgutils "github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/machinery/pkg/log"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/operator/config"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
	pgbackrestCommand "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/command"
	pgbackrestCredentials "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/credentials"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/utils"
)

const (
	// defaultCatalogMaintenanceInterval mirrors the CRD default; it also paces the loop
	// while the deletion of Backup objects is disabled.
	defaultCatalogMaintenanceInterval = 30 * time.Minute

	// backupListPageSize keeps a maintenance cycle within the small memory
	// limit of the sidecar: a namespace can hold tens of thousands of Backups.
	backupListPageSize = 500

	// emptyWindowPollInterval paces the replicas while the recovery window of their stanza is
	// unread, and is the first step of the backoff of the primary.
	emptyWindowPollInterval = time.Minute

	// emptyWindowPollSpread keeps the pods of the fleet from polling in lockstep.
	emptyWindowPollSpread = 30 * time.Second

	// unreadBackoffCap bounds the backoff of a primary that cannot get the window read: a CRD
	// without the status field, a Role without archives/status or a missing stanza never let it.
	unreadBackoffCap = 15 * time.Minute

	// kubernetesReadTimeout bounds the Kubernetes reads of a cycle: the shared client holds its
	// cache lock across a read, and WAL archiving waits on the same lock.
	kubernetesReadTimeout = 30 * time.Second
)

// catalogUsable tells whether the catalog can decide that a backup absent from it is
// gone. Only a complete answer for the expected stanza can.
func catalogUsable(c *catalog.Catalog, stanza string, repositories int) error {
	if c.Stanza != stanza {
		return fmt.Errorf("the catalog describes the stanza %q instead of %q", c.Stanza, stanza)
	}
	if !c.DescribesRepositories(repositories) {
		return fmt.Errorf(
			"the catalog does not describe all %d configured repositories (stanza status %d %q; repositories: %s)",
			repositories, c.Status.Code, c.Status.Message, describeRepoStatuses(c))
	}
	return nil
}

// describeRepoStatuses renders the per-repository status codes as "key=code", so that
// the rejection names the repository that could not be read, not only that one could not.
func describeRepoStatuses(c *catalog.Catalog) string {
	statuses := make([]string, len(c.Repos))
	for idx := range c.Repos {
		statuses[idx] = fmt.Sprintf("%d=%d", c.Repos[idx].Key, c.Repos[idx].Status.Code)
	}
	return strings.Join(statuses, " ")
}

// deleteBackupsNotInCatalog deletes the completed Backup objects of the
// given cluster whose backup ID is not in the pgBackRest catalog anymore.
//
// The catalog is the source of truth: pgBackRest expires backups on its
// own after every backup, so a Backup object whose ID has disappeared
// from `pgbackrest info` points to data that no longer exists.
func deleteBackupsNotInCatalog(
	ctx context.Context,
	k8sClient client.Client,
	cluster *cnpgv1.Cluster,
	current backupResultMetadata,
	backupIDs []string,
	catalogReadAt time.Time,
) error {
	contextLogger := log.FromContext(ctx)
	contextLogger.Info("Checking the catalog to delete backups not present anymore")

	failed := 0
	keptElsewhere := 0
	continueToken := ""
	for {
		var backups cnpgv1.BackupList
		if err := k8sClient.List(ctx, &backups,
			client.InNamespace(cluster.GetNamespace()),
			// CloudNativePG labels every Backup it creates with its cluster; hand-written
			// Backups without the label are left alone rather than listed fleet-wide.
			client.MatchingLabels{cnpgutils.ClusterLabelName: cluster.GetName()},
			client.Limit(backupListPageSize),
			client.Continue(continueToken),
		); err != nil {
			return fmt.Errorf("while getting backups: %w", err)
		}

		for idx := range backups.Items {
			backup := &backups.Items[idx]
			if !concernsCluster(backup, cluster.GetName()) {
				continue
			}

			if !usesSameBackupLocation(&backup.Status, current) {
				keptElsewhere++
				continue
			}

			if slices.Contains(backupIDs, backup.Status.BackupID) {
				continue
			}

			// A backup that completed after the catalog was read cannot be in it yet.
			if backup.Status.StoppedAt != nil && backup.Status.StoppedAt.After(catalogReadAt) {
				continue
			}

			contextLogger.Info("Deleting backup not in the catalog",
				"backup", backup.Name, "backupID", backup.Status.BackupID)
			// The listed object may have been replaced by a same-named one for a live
			// backup; the precondition makes that a Conflict instead of a wrong delete.
			preconditions := client.Preconditions{UID: &backup.UID}
			err := k8sClient.Delete(ctx, backup, preconditions)
			switch {
			case err == nil, apierrors.IsNotFound(err):
			case apierrors.IsConflict(err):
				contextLogger.Warning("Not deleting a Backup replaced since it was listed",
					"backup", backup.Name, "backupID", backup.Status.BackupID, "uid", backup.UID)
			default:
				failed++
				contextLogger.Error(err, "Failed to delete backup not in the catalog",
					"backup", backup.Name, "backupID", backup.Status.BackupID)
			}
		}

		continueToken = backups.Continue
		if continueToken == "" {
			break
		}
	}

	if keptElsewhere > 0 {
		contextLogger.Info("Kept Backup objects recorded against another location or without location metadata",
			"count", keptElsewhere)
	}

	if failed > 0 {
		return fmt.Errorf("failed to delete %d Backup objects not in the catalog", failed)
	}

	return nil
}

// concernsCluster tells whether the catalog can say anything about the object at all:
// only a completed backup of this cluster carries an ID to look up in it.
func concernsCluster(backup *cnpgv1.Backup, clusterName string) bool {
	return backup.Spec.Cluster.Name == clusterName &&
		backup.Status.Phase == cnpgv1.BackupPhaseCompleted &&
		backup.Status.BackupID != ""
}

// usesSameBackupLocation tells whether the backup was taken by this plugin for this
// cluster incarnation and stanza, into repositories that are all still configured.
// Any entry missing from the recorded metadata (older plugin versions) means
// "unknown location" and keeps the object.
func usesSameBackupLocation(backup *cnpgv1.BackupStatus, current backupResultMetadata) bool {
	if backup.Method != cnpgv1.BackupMethodPlugin {
		return false
	}

	recorded := newBackupResultMetadataFromMap(backup.PluginMetadata)
	return recorded.pluginName != "" && recorded.pluginName == current.pluginName &&
		recorded.clusterUID != "" && recorded.clusterUID == current.clusterUID &&
		recorded.stanza != "" && recorded.stanza == current.stanza &&
		repositoriesStillConfigured(recorded.repositories, current.repositories)
}

// repositoriesStillConfigured tells whether every recorded repository is still configured.
// The catalog lists the backups of all of them, so added or reordered repositories are safe.
func repositoriesStillConfigured(recorded, current string) bool {
	if recorded == "" {
		return false
	}

	configured := splitRepositories(current)
	for _, location := range splitRepositories(recorded) {
		if !slices.Contains(configured, location) {
			return false
		}
	}
	return true
}

// CatalogMaintenanceRunnable periodically reads the pgBackRest catalog on the primary,
// records the recovery window in the Archive status and reconciles the Backup objects
// of the cluster with it. pgBackRest expires backups on its own after every backup;
// this runnable removes the Kubernetes objects left behind.
type CatalogMaintenanceRunnable struct {
	Client client.Client
	// APIReader reads the Archive uncached for the status writes.
	APIReader      client.Reader
	ClusterKey     types.NamespacedName
	CurrentPodName string

	// readCatalog, after and now are replaced in tests; nil means pgbackrest, time.After and time.Now.
	readCatalog catalogReader
	after       func(time.Duration) <-chan time.Time
	now         func() time.Time

	// The state of the loop, used by Start only.
	wasPrimary   bool
	unreadCycles int
	// lastDeletion is per process: after a switchover the new primary may delete earlier than one period.
	lastDeletion time.Time
}

type catalogReader func(
	ctx context.Context,
	configuration *pgbackrestApi.PgbackrestConfiguration,
	stanza string,
	env []string,
) (*catalog.Catalog, error)

// Start runs the maintenance loop until the context is cancelled.
func (c *CatalogMaintenanceRunnable) Start(ctx context.Context) error {
	contextLogger := log.FromContext(ctx)
	contextLogger.Info("Starting catalog maintenance runnable")

	// Spread the fleet over the interval: without this, a rollout would fire
	// the first Backup list of every primary at the very same second. An unread
	// window is filled as soon as possible instead.
	first := initialDelay()
	if c.windowUnread(ctx) {
		first = rand.N(emptyWindowPollSpread) // #nosec G404 -- spreading load, not a secret
	}
	if !c.wait(ctx, first) {
		return nil
	}

	for {
		period, err := c.cycle(ctx)
		if err != nil {
			contextLogger.Error(err, "Catalog maintenance failed")
		}

		if !c.wait(ctx, nextInterval(period)) {
			return nil
		}
	}
}

func (c *CatalogMaintenanceRunnable) clock() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

func (c *CatalogMaintenanceRunnable) wait(ctx context.Context, d time.Duration) bool {
	after := c.after
	if after == nil {
		after = time.After
	}
	select {
	case <-after(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// windowUnread tells whether the recovery window of the stanza is unread. Anything
// that cannot be looked up counts as unread, so that the loop retries soon.
func (c *CatalogMaintenanceRunnable) windowUnread(ctx context.Context) bool {
	readCtx, cancel := context.WithTimeout(ctx, kubernetesReadTimeout)
	defer cancel()

	var cluster cnpgv1.Cluster
	if err := c.Client.Get(readCtx, c.ClusterKey, &cluster); err != nil {
		return true
	}
	if !pluginEnabled(&cluster) {
		return false
	}
	configuration := config.NewFromCluster(&cluster)
	if configuration == nil || len(configuration.PgbackrestObjectName) == 0 {
		return false
	}
	var archive pgbackrestv1.Archive
	if err := c.Client.Get(readCtx, configuration.GetArchiveObjectKey(), &archive); err != nil {
		return true
	}
	return !windowRead(&archive, configuration.Stanza, c.clock())
}

func pluginEnabled(cluster *cnpgv1.Cluster) bool {
	return slices.Contains(cnpgv1.GetPluginConfigurationEnabledPluginNames(cluster.Spec.Plugins), metadata.PluginName)
}

// windowRead tells whether the stanza's window holds a recent catalog read of the configured
// repositories. An entry created by a failed backup alone, read from other repositories, or
// not refreshed for twice the maintenance interval (a rollback, writers down) counts as unread.
func windowRead(archive *pgbackrestv1.Archive, stanza string, now time.Time) bool {
	window := archive.Status.StanzaRecoveryWindow[stanza]
	repositories := newRepositorySet(&archive.Spec.Configuration)
	if !windowBelongsTo(window, repositories.key) {
		return false
	}
	// A usable read of a well-formed catalog records at least one repository: an empty list was
	// written by an older sidecar or pruned by an older CRD.
	if repositories.count > 0 && len(window.RepositoryBackups) == 0 {
		return false
	}
	latest := latestCatalogRead(window)
	if latest.IsZero() {
		return false
	}
	interval, _ := maintenanceInterval(archive)
	return now.Sub(latest) <= 2*interval
}

func emptyWindowPollDelay() time.Duration {
	return emptyWindowPollInterval + rand.N(emptyWindowPollSpread) // #nosec G404 -- spreading load, not a secret
}

// unreadBackoff is the pause of the primary after the given number of consecutive cycles that
// left the window unread. It never exceeds the interval: an unread window must not be polled
// less often than a read one.
func unreadBackoff(cycles int, interval time.Duration) time.Duration {
	limit := min(unreadBackoffCap, interval)
	backoff := limit
	if cycles <= 5 {
		backoff = min(emptyWindowPollInterval<<max(cycles-1, 0), limit)
	}
	return min(backoff+rand.N(emptyWindowPollSpread), interval) // #nosec G404 -- spreading load, not a secret
}

// initialDelay is how long the runnable waits before its first cycle, spreading
// the fleet uniformly over one full default interval.
func initialDelay() time.Duration {
	return rand.N(defaultCatalogMaintenanceInterval) // #nosec G404 -- spreading load, not a secret
}

// nextInterval guards against a zero or negative period, which would
// otherwise spin `pgbackrest info` against the object store in a tight loop.
func nextInterval(period time.Duration) time.Duration {
	if period <= 0 {
		return defaultCatalogMaintenanceInterval
	}
	return period
}

// cycle runs one maintenance pass and returns the interval to wait before the next
// one. A zero interval means "use the default". Every pod only looks at the Archive,
// the current primary also reads the catalog. While the window is unread the replicas
// poll shortly, also when the Cluster or the Archive cannot be read, and the primary backs off.
func (c *CatalogMaintenanceRunnable) cycle(ctx context.Context) (time.Duration, error) {
	contextLogger := log.FromContext(ctx)

	readCtx, cancel := context.WithTimeout(ctx, kubernetesReadTimeout)
	defer cancel()

	var cluster cnpgv1.Cluster
	if err := c.Client.Get(readCtx, c.ClusterKey, &cluster); err != nil {
		// The state of the window is unknown, so it counts as unread.
		return emptyWindowPollDelay(), err
	}

	if !pluginEnabled(&cluster) {
		contextLogger.Debug("Skipping catalog maintenance: plugin is not enabled for backups")
		return 0, nil
	}

	isPrimary := cluster.Status.CurrentPrimary == c.CurrentPodName
	if isPrimary && !c.wasPrimary {
		c.unreadCycles = 0
	}
	c.wasPrimary = isPrimary

	configuration := config.NewFromCluster(&cluster)
	if configuration == nil || len(configuration.PgbackrestObjectName) == 0 {
		if !isPrimary {
			// Not the primary of a cluster without an Archive of its own (a replica cluster): no window to read.
			return 0, nil
		}
		return 0, fmt.Errorf("invalid configuration, missing pgbackrestObjectName parameter")
	}

	var archive pgbackrestv1.Archive
	if err := c.Client.Get(readCtx, configuration.GetArchiveObjectKey(), &archive); err != nil {
		return emptyWindowPollDelay(), err
	}

	interval, deletionEnabled := maintenanceInterval(&archive)

	if !isPrimary {
		contextLogger.Debug("Skipping catalog maintenance, not the current primary",
			"currentPrimary", cluster.Status.CurrentPrimary, "podName", c.CurrentPodName)
		if !windowRead(&archive, configuration.Stanza, c.clock()) {
			return emptyWindowPollDelay(), nil
		}
		return interval, nil
	}

	if !deletionEnabled {
		contextLogger.Debug("Deleting the Backup objects is disabled for this Archive", "archive", archive.Name)
	}
	read, err := c.maintenance(ctx, &cluster, &archive, configuration, deletionEnabled, interval)
	return c.primaryWait(read, deletionEnabled, interval), err
}

// primaryWait is the pause of the primary after a cycle: the interval once the window is read, a
// growing backoff while it is not; never past the moment the next deletion pass is due.
func (c *CatalogMaintenanceRunnable) primaryWait(read, deletionEnabled bool, interval time.Duration) time.Duration {
	wait := interval
	if read {
		c.unreadCycles = 0
	} else {
		c.unreadCycles++
		wait = unreadBackoff(c.unreadCycles, interval)
	}

	if deletionEnabled && !c.lastDeletion.IsZero() {
		if untilDeletion := c.lastDeletion.Add(interval).Sub(c.clock()); untilDeletion > 0 && untilDeletion < wait {
			wait = untilDeletion
		}
	}
	return wait
}

// maintenanceInterval returns the configured interval and whether deleting the stale
// Backup objects is enabled (0 disables it; nil means the CRD default). The window is
// refreshed either way.
func maintenanceInterval(archive *pgbackrestv1.Archive) (time.Duration, bool) {
	seconds := archive.Spec.InstanceSidecarConfiguration.CatalogMaintenanceIntervalSeconds
	if seconds == nil {
		return defaultCatalogMaintenanceInterval, true
	}
	if *seconds == 0 {
		return defaultCatalogMaintenanceInterval, false
	}
	return time.Duration(*seconds) * time.Second, true
}

// maintenance reads the catalog once, refreshes the recovery window from it and, when the
// deletion is enabled and due and the catalog is complete, deletes the stale Backup objects.
// It reports whether the window is read afterwards. cycle runs it on the current primary only.
func (c *CatalogMaintenanceRunnable) maintenance(
	ctx context.Context,
	cluster *cnpgv1.Cluster,
	archive *pgbackrestv1.Archive,
	configuration *config.PluginConfiguration,
	deletionEnabled bool,
	interval time.Duration,
) (bool, error) {
	contextLogger := log.FromContext(ctx)
	// What the cycle knew before the refresh, used when the refresh does not happen.
	readBefore := windowRead(archive, configuration.Stanza, c.clock())

	secretCtx, cancel := context.WithTimeout(ctx, kubernetesReadTimeout)
	env, err := pgbackrestCredentials.EnvSetBackupCloudCredentials(
		secretCtx,
		c.Client,
		archive.Namespace,
		&archive.Spec.Configuration,
		utils.SanitizedEnviron(),
	)
	cancel()
	if err != nil {
		return readBefore, fmt.Errorf("while setting backup cloud credentials: %w", err)
	}

	read := c.readCatalog
	if read == nil {
		read = pgbackrestCommand.GetBackupList
	}
	catalogReadAt := c.clock()
	backupList, err := read(withCatalogReadTimeout(ctx), &archive.Spec.Configuration, configuration.Stanza, env)
	if err != nil {
		return readBefore, fmt.Errorf("while reading the backup list: %w", err)
	}

	target := newStatusTarget(archive, configuration.Stanza)
	windowIsRead := c.refreshRecoveryWindow(ctx, target,
		newCatalogSnapshot(backupList, configuration.Stanza, target.repositories, catalogReadAt), backupList, readBefore).read

	if !deletionEnabled || !c.deletionDue(interval) {
		return windowIsRead, nil
	}

	if err := catalogUsable(backupList, configuration.Stanza, target.repositories.count); err != nil {
		contextLogger.Warning("Skipping catalog maintenance", "reason", err.Error(), "stanza", configuration.Stanza)
		return windowIsRead, nil
	}

	c.lastDeletion = c.clock()
	current := newBackupResultMetadata(cluster.UID, configuration.Stanza, &archive.Spec.Configuration)
	return windowIsRead, deleteBackupsNotInCatalog(
		ctx, c.Client, cluster, current, backupList.GetBackupIDs(), catalogReadAt)
}

func (c *CatalogMaintenanceRunnable) deletionDue(interval time.Duration) bool {
	return c.lastDeletion.IsZero() || c.clock().Sub(c.lastDeletion) >= interval
}

// windowRefresh is the state of the window after refreshRecoveryWindow.
type windowRefresh struct {
	read bool
	// notPersisted tells that the status update was accepted but the window is not in the Archive.
	notPersisted bool
}

// refreshRecoveryWindow records the snapshot in the Archive status and reports whether the
// window is read in the API server afterwards; readBefore when that is unknown. A failure is
// logged only: it must not hold back the deletion of the stale Backup objects.
func (c *CatalogMaintenanceRunnable) refreshRecoveryWindow(
	ctx context.Context,
	target statusTarget,
	snap catalogSnapshot,
	backupList *catalog.Catalog,
	readBefore bool,
) windowRefresh {
	writeCtx, cancel := statusWriteContext(ctx)
	defer cancel()

	update, err := updateRecoveryWindow(writeCtx, c.APIReader, c.Client, target, snap)
	if err != nil {
		log.FromContext(ctx).Error(err, "while updating the recovery window", "stanza", target.stanza)
		return windowRefresh{read: readBefore}
	}
	logWindowUpdate(ctx, target.stanza, update, backupList)
	if readBefore || update.outcome != windowWritten {
		return windowRefresh{read: windowRead(update.archive, target.stanza, c.clock())}
	}

	// What the client leaves in the updated object differs between clients; an Archive CRD older than
	// the plugin accepts the update and drops the window, which only a fresh read shows.
	var stored pgbackrestv1.Archive
	if err := c.APIReader.Get(writeCtx, target.archiveKey, &stored); err != nil {
		log.FromContext(ctx).Error(err, "while checking that the recovery window was persisted", "stanza", target.stanza)
		return windowRefresh{}
	}
	if windowRead(&stored, target.stanza, c.clock()) {
		return windowRefresh{read: true}
	}
	log.FromContext(ctx).Warning(
		"The status update was accepted but the recovery window was not persisted: "+
			"the Archive CRD is probably older than the plugin",
		"archive", target.archiveKey.String(), "stanza", target.stanza)
	return windowRefresh{notPersisted: true}
}
