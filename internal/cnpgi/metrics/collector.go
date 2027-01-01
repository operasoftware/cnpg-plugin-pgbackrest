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
	"context"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	cnpgiMetrics "github.com/cloudnative-pg/cnpg-i/pkg/metrics"
	"github.com/cloudnative-pg/machinery/pkg/log"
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
	versionQueryTimeout = 5 * time.Second
	k8sSecretTimeout    = 10 * time.Second
)

// CatalogQueryFunc loads the pgBackRest catalog for a stanza.
type CatalogQueryFunc func(
	ctx context.Context,
	cfg *pgbackrestApi.PgbackrestConfiguration,
	stanza string,
	env []string,
) (*catalog.Catalog, error)

// VersionQueryFunc runs "pgbackrest version --output num" and returns the numeric version.
type VersionQueryFunc func(ctx context.Context) (float64, error)

type metricsTarget struct {
	namespace   string
	archiveName string
	stanza      string
}

// Collector manages cached pgBackRest metric snapshots and role/destination fencing for a single pod.
// Runnable is the single authoritative writer of generation, activeTarget, and current snapshots;
// Collect reads snapshots matched to the scraped target and sends non-blocking wake-up hints on
// observed role or destination transitions.
type Collector struct {
	client       client.Client
	instanceName string

	catalogQuery CatalogQueryFunc
	versionQuery VersionQueryFunc
	now          func() time.Time

	mu               sync.RWMutex
	generation       uint64
	activeTarget     metricsTarget
	current          *snapshot
	scrapeHintTarget metricsTarget
	cancelInFlight   context.CancelFunc

	cachedVersion   float64
	versionResolved bool
	versionWarned   bool

	triggerCh chan struct{}
}

// NewCollector creates a new Collector for the given pod instance.
func NewCollector(c client.Client, instanceName string) *Collector {
	return &Collector{
		client:       c,
		instanceName: instanceName,
		catalogQuery: pgbackrestCommand.GetBackupList,
		versionQuery: queryPgBackRestVersion,
		now:          time.Now,
		triggerCh:    make(chan struct{}, 1),
	}
}

// TriggerCh returns a channel signalled when Collect observes a primary promotion, demotion,
// or Archive/stanza destination change relative to the active Runnable state.
func (col *Collector) TriggerCh() <-chan struct{} {
	return col.triggerCh
}

// Deactivate clears the active target and cached snapshot, increments the fencing generation,
// and cancels any in-flight refresh so stale primary work cannot publish after demotion.
func (col *Collector) Deactivate() {
	col.mu.Lock()
	defer col.mu.Unlock()

	if col.cancelInFlight != nil {
		col.cancelInFlight()
		col.cancelInFlight = nil
	}
	if col.activeTarget != (metricsTarget{}) || col.current != nil {
		col.generation++
		col.activeTarget = metricsTarget{}
		col.current = nil
	}
}

// ActivateTarget ensures target is the active primary destination and returns its fencing generation.
// Switching destinations increments the generation and clears any previous destination's snapshot.
func (col *Collector) ActivateTarget(target metricsTarget) uint64 {
	col.mu.Lock()
	defer col.mu.Unlock()

	if col.activeTarget != target {
		if col.cancelInFlight != nil {
			col.cancelInFlight()
			col.cancelInFlight = nil
		}
		col.generation++
		col.activeTarget = target
		col.current = nil
	}
	return col.generation
}

// ClearSnapshot drops any cached metrics snapshot if gen still matches the current generation.
func (col *Collector) ClearSnapshot(gen uint64) {
	col.mu.Lock()
	defer col.mu.Unlock()

	if col.generation == gen {
		col.current = nil
	}
}

// Collect serves metrics from memory for CNPG-I Metrics.Collect requests.
// It never mutates authoritative Runnable generation state directly, preventing out-of-order
// cached Cluster payloads from clobbering live K8s state, while still hiding metrics immediately
// when the scraped Cluster indicates non-primary or a different Archive/stanza destination.
func (col *Collector) Collect(ctx context.Context, clusterDefinition []byte) ([]*cnpgiMetrics.CollectMetric, error) {
	configuration, err := config.NewFromClusterJSON(clusterDefinition)
	if err != nil {
		log.FromContext(ctx).WithName("pgbackrest-metrics").
			Error(err, "Failed to decode cluster definition in metrics Collect")
		return nil, nil
	}

	target, isPrimary := metricsTargetFromConfig(configuration, col.instanceName)
	if !isPrimary {
		col.mu.Lock()
		col.scrapeHintTarget = metricsTarget{}
		if col.activeTarget != (metricsTarget{}) {
			col.requestImmediateRefresh()
		}
		col.mu.Unlock()
		return nil, nil
	}

	col.mu.Lock()
	if col.scrapeHintTarget != target {
		col.scrapeHintTarget = target
		if col.activeTarget != target {
			col.requestImmediateRefresh()
		}
	}
	if col.activeTarget != target {
		col.mu.Unlock()
		return nil, nil
	}
	snap := col.current
	now := col.now()
	col.mu.Unlock()

	return snap.render(now), nil
}

func (col *Collector) requestImmediateRefresh() {
	select {
	case col.triggerCh <- struct{}{}:
	default:
	}
}

// Refresh executes a background collection for (gen, target) and publishes the resulting snapshot
// only if generation and target remain current when collection completes.
func (col *Collector) Refresh(
	ctx context.Context,
	gen uint64,
	target metricsTarget,
	archive *pgbackrestv1.Archive,
) {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest-metrics")

	refreshCtx, cancel := col.beginInFlight(ctx, gen, target)
	if refreshCtx == nil {
		return
	}
	defer col.endInFlight(gen, cancel)

	versionVal := col.resolveVersion(refreshCtx, contextLogger)

	credCtx, credCancel := context.WithTimeout(refreshCtx, k8sSecretTimeout)
	env, err := pgbackrestCredentials.EnvSetBackupCloudCredentials(
		credCtx,
		col.client,
		archive.Namespace,
		&archive.Spec.Configuration,
		utils.SanitizedEnviron(),
	)
	credCancel()
	if err != nil {
		contextLogger.Error(err, "Failed to fetch backup cloud credentials for metrics", "stanza", target.stanza)
		col.storeSnapshot(gen, target, buildSnapshot(versionVal, target.stanza, nil, false))
		return
	}

	stanzaCatalog, err := col.catalogQuery(refreshCtx, &archive.Spec.Configuration, target.stanza, env)
	if err != nil || stanzaCatalog == nil {
		// GetBackupList already logs command and JSON parsing failures at Error level.
		contextLogger.Debug("Failed to load pgBackRest catalog for metrics", "stanza", target.stanza, "error", err)
		col.storeSnapshot(gen, target, buildSnapshot(versionVal, target.stanza, nil, false))
		return
	}

	col.storeSnapshot(gen, target, buildSnapshot(versionVal, target.stanza, []catalog.Catalog{*stanzaCatalog}, true))
}

// StoreFailure records a failed collection snapshot (pgbackrest_exporter_status=0) fenced by (gen, target).
func (col *Collector) StoreFailure(ctx context.Context, gen uint64, target metricsTarget) {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest-metrics")
	versionVal := col.resolveVersion(ctx, contextLogger)
	col.storeSnapshot(gen, target, buildSnapshot(versionVal, target.stanza, nil, false))
}

// RecordActiveTargetFailure downgrades any active primary target to pgbackrest_exporter_status=0
// when prerequisite Kubernetes reads (such as Cluster GET) fail at a scheduled refresh boundary.
func (col *Collector) RecordActiveTargetFailure(ctx context.Context) {
	col.mu.RLock()
	gen := col.generation
	target := col.activeTarget
	col.mu.RUnlock()

	if target == (metricsTarget{}) {
		return
	}
	col.StoreFailure(ctx, gen, target)
}

func (col *Collector) beginInFlight(
	parent context.Context,
	gen uint64,
	target metricsTarget,
) (context.Context, context.CancelFunc) {
	col.mu.Lock()
	defer col.mu.Unlock()

	if col.generation != gen || col.activeTarget != target {
		return nil, nil
	}
	if col.cancelInFlight != nil {
		col.cancelInFlight()
	}
	ctx, cancel := context.WithCancel(parent)
	col.cancelInFlight = cancel
	return ctx, cancel
}

func (col *Collector) endInFlight(gen uint64, cancel context.CancelFunc) {
	cancel()
	col.mu.Lock()
	defer col.mu.Unlock()

	if col.generation == gen {
		col.cancelInFlight = nil
	}
}

func (col *Collector) storeSnapshot(gen uint64, target metricsTarget, snap *snapshot) {
	col.mu.Lock()
	defer col.mu.Unlock()

	if col.generation != gen || col.activeTarget != target {
		return
	}
	col.current = snap
}

func (col *Collector) resolveVersion(ctx context.Context, logger log.Logger) float64 {
	col.mu.RLock()
	if col.versionResolved {
		v := col.cachedVersion
		col.mu.RUnlock()
		return v
	}
	warned := col.versionWarned
	col.mu.RUnlock()

	verCtx, cancel := context.WithTimeout(ctx, versionQueryTimeout)
	defer cancel()

	version, err := col.versionQuery(verCtx)
	if err != nil {
		if !warned {
			logger.Error(err, "Failed to query pgBackRest version")
			col.mu.Lock()
			col.versionWarned = true
			col.mu.Unlock()
		} else {
			logger.Debug("Failed to query pgBackRest version", "error", err)
		}
		return 0
	}

	col.mu.Lock()
	col.cachedVersion = version
	col.versionResolved = true
	col.mu.Unlock()

	return version
}

func queryPgBackRestVersion(ctx context.Context) (float64, error) {
	cmd := exec.CommandContext(ctx, "pgbackrest", "version", "--output", "num")
	output, err := cmd.Output()
	if err != nil {
		return 0, err
	}

	return strconv.ParseFloat(strings.TrimSpace(string(output)), 64)
}

func metricsTargetFromConfig(configuration *config.PluginConfiguration, podName string) (metricsTarget, bool) {
	if configuration == nil || configuration.Cluster == nil || podName == "" {
		return metricsTarget{}, false
	}
	if len(configuration.PgbackrestObjectName) == 0 {
		return metricsTarget{}, false
	}
	enabledPlugins := cnpgv1.GetPluginConfigurationEnabledPluginNames(configuration.Cluster.Spec.Plugins)
	if !slices.Contains(enabledPlugins, metadata.PluginName) {
		return metricsTarget{}, false
	}
	if configuration.Cluster.Status.CurrentPrimary != podName {
		return metricsTarget{}, false
	}
	return metricsTarget{
		namespace:   configuration.Cluster.Namespace,
		archiveName: configuration.PgbackrestObjectName,
		stanza:      configuration.Stanza,
	}, true
}
