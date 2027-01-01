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
	"slices"
	"strconv"
	"strings"
	"time"

	cnpgiMetrics "github.com/cloudnative-pg/cnpg-i/pkg/metrics"

	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
)

const (
	backupTypeFull = "full"
	backupTypeDiff = "diff"
	backupTypeIncr = "incr"

	backupTimeLayout = "2006-01-02 15:04:05"
)

type completionAgeSample struct {
	descriptor metricDescriptor
	stopTime   time.Time
	labels     []string
}

type snapshot struct {
	staticMetrics []*cnpgiMetrics.CollectMetric
	ageSamples    []completionAgeSample
}

func (s *snapshot) render(now time.Time) []*cnpgiMetrics.CollectMetric {
	if s == nil {
		return nil
	}

	currentTime := time.Unix(now.Unix(), 0)
	out := make([]*cnpgiMetrics.CollectMetric, 0, len(s.staticMetrics)+len(s.ageSamples))
	out = append(out, s.staticMetrics...)
	for _, sample := range s.ageSamples {
		elapsed := max(0.0, currentTime.Sub(sample.stopTime).Seconds())
		out = append(out, sample.descriptor.collect(elapsed, sample.labels...))
	}

	return out
}

func seriesKey(fqName string, labels []string) string {
	return fqName + "\x00" + strings.Join(labels, "\x00")
}

func gaugeBool(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

func gaugeOptBool(v *bool) float64 {
	if v == nil || !*v {
		return 0
	}
	return 1
}

func gaugeOptInt64(v *int64) float64 {
	if v == nil {
		return 0
	}
	return float64(*v)
}

func lsnLabelOrDash(lsn string) string {
	if lsn == "" {
		return "-"
	}
	return lsn
}

func blockIncrFlag(b catalog.PgbackrestBackup) string {
	if b.UsesBlockIncremental() {
		return "y"
	}
	return "n"
}

type lastBackupSummary struct {
	backupType      string
	stopTime        time.Time
	durationSeconds float64
	deltaBytes      int64
	sizeBytes       int64
	repoDeltaBytes  int64
	repoDeltaMap    *int64
	repoSizeBytes   *int64
	repoSizeMap     *int64
	hasError        *bool
	annotationCount int
	blockIncr       string
	references      []string
}

type lastBackupsByType struct {
	full lastBackupSummary
	diff lastBackupSummary
	incr lastBackupSummary
}

func newLastBackupsByType() lastBackupsByType {
	return lastBackupsByType{
		full: lastBackupSummary{backupType: backupTypeFull},
		diff: lastBackupSummary{backupType: backupTypeDiff},
		incr: lastBackupSummary{backupType: backupTypeIncr},
	}
}

func (l *lastBackupsByType) observe(b catalog.PgbackrestBackup, blockIncr string) {
	if !b.IsDone() {
		return
	}

	stopTime := time.Unix(b.Time.Stop, 0)
	duration := stopTime.Sub(time.Unix(b.Time.Start, 0)).Seconds()

	apply := func(target *lastBackupSummary) {
		if !stopTime.After(target.stopTime) {
			return
		}
		target.stopTime = stopTime
		target.durationSeconds = duration
		target.deltaBytes = b.Sizes.Delta
		target.sizeBytes = b.Sizes.Size
		target.repoDeltaBytes = b.Sizes.Repository.Delta
		target.repoDeltaMap = b.Sizes.Repository.DeltaMap
		target.repoSizeBytes = b.Sizes.Repository.Size
		target.repoSizeMap = b.Sizes.Repository.SizeMap
		target.hasError = b.HasError
		target.annotationCount = len(b.Annotations)
		target.blockIncr = blockIncr
		target.references = b.References
	}

	switch b.Type {
	case backupTypeFull:
		apply(&l.full)
		apply(&l.diff)
		apply(&l.incr)
	case backupTypeDiff:
		apply(&l.diff)
		apply(&l.incr)
	case backupTypeIncr:
		apply(&l.incr)
	}
}

type snapshotBuilder struct {
	staticMetrics []*cnpgiMetrics.CollectMetric
	ageSamples    []completionAgeSample
	seen          map[string]struct{}
}

func (b *snapshotBuilder) claimSeries(fqName string, labels []string) bool {
	if b.seen == nil {
		b.seen = make(map[string]struct{}, 64)
	}
	key := seriesKey(fqName, labels)
	if _, exists := b.seen[key]; exists {
		return false
	}
	b.seen[key] = struct{}{}
	return true
}

func (b *snapshotBuilder) emit(desc metricDescriptor, value float64, labels ...string) {
	if !b.claimSeries(desc.definition.FqName, labels) {
		return
	}
	b.staticMetrics = append(b.staticMetrics, desc.collect(value, labels...))
}

func (b *snapshotBuilder) emitAge(desc metricDescriptor, stopTime time.Time, labels ...string) {
	if !b.claimSeries(desc.definition.FqName, labels) {
		return
	}
	b.ageSamples = append(b.ageSamples, completionAgeSample{
		descriptor: desc,
		stopTime:   stopTime,
		labels:     labels,
	})
}

func buildSnapshot(version float64, targetStanza string, catalogs []catalog.Catalog, fetchOK bool) *snapshot {
	var b snapshotBuilder

	b.emit(descVersionInfo, version)
	b.emit(descExporterStatus, gaugeBool(fetchOK), targetStanza)

	if fetchOK {
		for i := range catalogs {
			c := &catalogs[i]
			b.addStanzaMetrics(c)
			b.addRepoMetrics(c)
			b.addWALMetrics(c)
			b.addBackupMetrics(c)
		}
	}

	return &snapshot{
		staticMetrics: b.staticMetrics,
		ageSamples:    b.ageSamples,
	}
}

func (b *snapshotBuilder) addStanzaMetrics(c *catalog.Catalog) {
	backupLock := c.Status.Lock.Backup
	restoreLock := c.Status.Lock.Restore

	b.emit(descStanzaStatus, float64(c.Status.Code), c.Stanza)
	b.emit(descStanzaBackupLockStatus, gaugeBool(backupLock.Held), c.Stanza)
	b.emit(descStanzaBackupTotalBytes, gaugeOptInt64(backupLock.TotalBytes), c.Stanza)
	b.emit(descStanzaBackupCompleteBytes, gaugeOptInt64(backupLock.CompletedBytes), c.Stanza)
	b.emit(descStanzaRestoreLockStatus, gaugeBool(restoreLock.Held), c.Stanza)
	b.emit(descStanzaRestoreTotalBytes, gaugeOptInt64(restoreLock.TotalBytes), c.Stanza)
	b.emit(descStanzaRestoreCompleteBytes, gaugeOptInt64(restoreLock.CompletedBytes), c.Stanza)

	if c.Repos == nil {
		b.emit(descStanzaBackupRepoTotalBytes, 0, "0", c.Stanza)
		b.emit(descStanzaBackupRepoCompleteBytes, 0, "0", c.Stanza)
		return
	}

	activeByRepoKey := make(map[int]catalog.PgbackrestRepoLock, len(backupLock.Repos))
	for _, lock := range backupLock.Repos {
		activeByRepoKey[lock.Key] = lock
	}

	for _, r := range c.Repos {
		repoKey := strconv.Itoa(r.Key)
		progress := activeByRepoKey[r.Key]
		b.emit(descStanzaBackupRepoTotalBytes, float64(progress.TotalBytes), repoKey, c.Stanza)
		b.emit(descStanzaBackupRepoCompleteBytes, float64(progress.CompletedBytes), repoKey, c.Stanza)
	}
}

func (b *snapshotBuilder) addRepoMetrics(c *catalog.Catalog) {
	if c.Repos == nil {
		b.emit(descRepoStatus, 0, "none", "0", c.Stanza)
		return
	}

	for _, r := range c.Repos {
		b.emit(descRepoStatus, float64(r.Status.Code), r.Cipher, strconv.Itoa(r.Key), c.Stanza)
	}
}

func (b *snapshotBuilder) addWALMetrics(c *catalog.Catalog) {
	// Leave wal_max and wal_min empty (matching pgbackrest_exporter's non-verbose default)
	// so archiving WAL segments does not churn Prometheus series cardinality.
	for _, arch := range c.Archive {
		hasRange := arch.Min != "" && arch.Max != ""
		b.emit(
			descWALArchiveStatus,
			gaugeBool(hasRange),
			strconv.Itoa(arch.Database.ID),
			c.DatabaseVersion(arch.Database.ID, arch.Database.RepoKey),
			strconv.Itoa(arch.Database.RepoKey),
			c.Stanza,
			"",
			"",
		)
	}
}

func (b *snapshotBuilder) addBackupMetrics(c *catalog.Catalog) {
	lastGlobal := newLastBackupsByType()
	lastByRepo := make(map[string]lastBackupsByType)

	for _, bkp := range c.Backups {
		if !bkp.IsDone() {
			continue
		}

		blockIncr := blockIncrFlag(bkp)
		dbID := strconv.Itoa(bkp.Database.ID)
		repoKey := strconv.Itoa(bkp.Database.RepoKey)

		b.emit(
			descBackupInfo,
			1,
			bkp.Backrest.Version,
			bkp.ID,
			bkp.Type,
			blockIncr,
			dbID,
			lsnLabelOrDash(bkp.LSN.Start),
			lsnLabelOrDash(bkp.LSN.Stop),
			c.DatabaseVersion(bkp.Database.ID, bkp.Database.RepoKey),
			bkp.Prior,
			repoKey,
			c.Stanza,
			bkp.WAL.Start,
			bkp.WAL.Stop,
		)

		startTime := time.Unix(bkp.Time.Start, 0).UTC()
		stopTime := time.Unix(bkp.Time.Stop, 0).UTC()
		b.emit(
			descBackupDurationSeconds,
			stopTime.Sub(startTime).Seconds(),
			bkp.ID,
			bkp.Type,
			blockIncr,
			dbID,
			repoKey,
			c.Stanza,
			startTime.Format(backupTimeLayout),
			stopTime.Format(backupTimeLayout),
		)

		base := []string{bkp.ID, bkp.Type, blockIncr, dbID, repoKey, c.Stanza}
		b.emit(descBackupSizeBytes, float64(bkp.Sizes.Size), base...)
		b.emit(descBackupDeltaBytes, float64(bkp.Sizes.Delta), base...)
		b.emit(descBackupRepoSizeBytes, gaugeOptInt64(bkp.Sizes.Repository.Size), base...)
		b.emit(descBackupRepoDeltaBytes, float64(bkp.Sizes.Repository.Delta), base...)
		b.emit(descBackupRepoSizeMapBytes, gaugeOptInt64(bkp.Sizes.Repository.SizeMap), base...)
		b.emit(descBackupRepoDeltaMapBytes, gaugeOptInt64(bkp.Sizes.Repository.DeltaMap), base...)
		b.emit(descBackupErrorStatus, gaugeOptBool(bkp.HasError), base...)
		b.emit(descBackupAnnotations, float64(len(bkp.Annotations)), base...)

		lastGlobal.observe(bkp, blockIncr)

		repoLast, exists := lastByRepo[repoKey]
		if !exists {
			repoLast = newLastBackupsByType()
		}
		repoLast.observe(bkp, blockIncr)
		lastByRepo[repoKey] = repoLast
	}

	if !lastGlobal.full.stopTime.IsZero() {
		b.addLastBackupMetrics(c.Stanza, lastGlobal)
	}
	b.addRepoLastBackupMetrics(c.Stanza, lastByRepo)
}

func (b *snapshotBuilder) addLastBackupMetrics(stanzaName string, last lastBackupsByType) {
	for _, summary := range []lastBackupSummary{last.full, last.diff, last.incr} {
		labels := []string{summary.backupType, summary.blockIncr, stanzaName}

		b.emitAge(descBackupSinceLastCompletionSeconds, summary.stopTime, labels...)
		b.emit(descBackupLastDurationSeconds, summary.durationSeconds, labels...)
		b.emit(descBackupLastSizeBytes, float64(summary.sizeBytes), labels...)
		b.emit(descBackupLastDeltaBytes, float64(summary.deltaBytes), labels...)
		b.emit(descBackupLastRepoSizeBytes, gaugeOptInt64(summary.repoSizeBytes), labels...)
		b.emit(descBackupLastRepoDeltaBytes, float64(summary.repoDeltaBytes), labels...)
		b.emit(descBackupLastRepoSizeMapBytes, gaugeOptInt64(summary.repoSizeMap), labels...)
		b.emit(descBackupLastRepoDeltaMapBytes, gaugeOptInt64(summary.repoDeltaMap), labels...)
		b.emit(descBackupLastErrorStatus, gaugeOptBool(summary.hasError), labels...)
		b.emit(descBackupLastAnnotations, float64(summary.annotationCount), labels...)

		var fullRefs, diffRefs, incrRefs float64
		for _, ref := range summary.references {
			switch {
			case strings.HasSuffix(ref, "F"):
				fullRefs++
			case strings.HasSuffix(ref, "D"):
				diffRefs++
			case strings.HasSuffix(ref, "I"):
				incrRefs++
			}
		}
		b.emit(descBackupLastReferences, fullRefs, backupTypeFull, summary.backupType, summary.blockIncr, stanzaName)
		b.emit(descBackupLastReferences, diffRefs, backupTypeDiff, summary.backupType, summary.blockIncr, stanzaName)
		b.emit(descBackupLastReferences, incrRefs, backupTypeIncr, summary.backupType, summary.blockIncr, stanzaName)
	}
}

func (b *snapshotBuilder) addRepoLastBackupMetrics(stanzaName string, lastByRepo map[string]lastBackupsByType) {
	repoKeys := make([]string, 0, len(lastByRepo))
	for repoKey := range lastByRepo {
		repoKeys = append(repoKeys, repoKey)
	}
	slices.SortFunc(repoKeys, compareNumericRepoKeys)

	for _, repoKey := range repoKeys {
		last := lastByRepo[repoKey]
		if last.full.stopTime.IsZero() {
			continue
		}
		for _, summary := range []lastBackupSummary{last.full, last.diff, last.incr} {
			labels := []string{summary.backupType, summary.blockIncr, repoKey, stanzaName}
			b.emitAge(descBackupRepoSinceLastCompletionSeconds, summary.stopTime, labels...)
			b.emit(descBackupRepoLastDurationSeconds, summary.durationSeconds, labels...)
		}
	}
}

func compareNumericRepoKeys(a, b string) int {
	ai, aErr := strconv.Atoi(a)
	bi, bErr := strconv.Atoi(b)
	if aErr == nil && bErr == nil {
		switch {
		case ai < bi:
			return -1
		case ai > bi:
			return 1
		default:
			return 0
		}
	}
	return strings.Compare(a, b)
}
