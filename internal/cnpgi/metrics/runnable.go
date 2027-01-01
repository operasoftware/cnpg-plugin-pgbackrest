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
	"math/rand/v2"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/machinery/pkg/log"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/operator/config"
)

const (
	// DefaultCollectionInterval mirrors the Archive CRD default for metrics.collectionInterval.
	DefaultCollectionInterval = 60 * time.Second

	// MinCollectionInterval mirrors the Archive CRD minimum for metrics.collectionInterval.
	MinCollectionInterval = 15 * time.Second

	// DefaultConfigRecheckInterval caps sleep duration between Kubernetes Cluster/Archive checks
	// so live interval reductions or disablement take effect promptly without extra object-store polls.
	DefaultConfigRecheckInterval = 30 * time.Second

	// DefaultK8sReadTimeout bounds Cluster and Archive API reads.
	DefaultK8sReadTimeout = 10 * time.Second

	// defaultMinCommandTimeout is the baseline timeout for a pgBackRest info invocation.
	defaultMinCommandTimeout = 60 * time.Second

	// defaultMaxCommandTimeout caps command timeout scaling when large collection intervals are configured.
	defaultMaxCommandTimeout = 5 * time.Minute

	// maxStartupJitter spreads initial metrics collection across newly started pods
	// while still populating metrics within a couple of seconds of startup.
	maxStartupJitter = 2 * time.Second
)

// Runnable periodically refreshes pgBackRest metrics on the cluster's current primary pod.
// It runs on every instance pod, short-circuiting on standbys and waking immediately when
// a standby is promoted to primary or when configuration changes are observed.
type Runnable struct {
	Client         client.Client
	ClusterKey     types.NamespacedName
	CurrentPodName string
	Collector      *Collector

	// CommandTimeout overrides automatic command timeout scaling when positive (used in tests).
	CommandTimeout time.Duration
	// K8sReadTimeout overrides DefaultK8sReadTimeout when positive (used in tests).
	K8sReadTimeout time.Duration
	// ConfigRecheckInterval overrides DefaultConfigRecheckInterval when positive (used in tests).
	ConfigRecheckInterval time.Duration
	// DisableJitter skips the startup jitter when true (used in tests).
	DisableJitter bool
	// Now overrides time.Now when non-nil (used in tests).
	Now func() time.Time

	lastRefreshAt     time.Time
	lastRefreshTarget metricsTarget
	lastInterval      time.Duration
}

// Start runs the background collection loop until ctx is cancelled.
func (r *Runnable) Start(ctx context.Context) error {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest-metrics")
	contextLogger.Info("Starting pgBackRest metrics collector runnable")

	if !r.DisableJitter {
		if !waitForTimerOrTrigger(ctx, rand.N(maxStartupJitter), r.Collector.TriggerCh()) { // #nosec G404 -- jitter only
			return nil
		}
	}

	for {
		sleepFor, err := r.cycle(ctx)
		if err != nil {
			contextLogger.Error(err, "Metrics collection cycle failed")
		}

		if !waitForTimerOrTrigger(ctx, sleepFor, r.Collector.TriggerCh()) {
			return nil
		}
	}
}

func waitForTimerOrTrigger(ctx context.Context, delay time.Duration, triggerCh <-chan struct{}) bool {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-triggerCh:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *Runnable) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runnable) k8sTimeout() time.Duration {
	if r.K8sReadTimeout > 0 {
		return r.K8sReadTimeout
	}
	return DefaultK8sReadTimeout
}

func (r *Runnable) recheckInterval() time.Duration {
	if r.ConfigRecheckInterval > 0 {
		return r.ConfigRecheckInterval
	}
	return DefaultConfigRecheckInterval
}

func (r *Runnable) commandTimeoutFor(interval time.Duration) time.Duration {
	if r.CommandTimeout > 0 {
		return r.CommandTimeout
	}
	scaled := max(defaultMinCommandTimeout, interval)
	return min(scaled, defaultMaxCommandTimeout)
}

func nextCollectionInterval(period time.Duration) time.Duration {
	if period <= 0 {
		return DefaultCollectionInterval
	}
	if period < MinCollectionInterval {
		return MinCollectionInterval
	}
	return period
}

func collectionInterval(archive *pgbackrestv1.Archive) (time.Duration, bool) {
	cfg := archive.Spec.Metrics
	if cfg == nil {
		return DefaultCollectionInterval, true
	}
	if cfg.Enabled != nil && !*cfg.Enabled {
		return DefaultCollectionInterval, false
	}
	if cfg.CollectionInterval == nil {
		return DefaultCollectionInterval, true
	}
	interval := time.Duration(*cfg.CollectionInterval) * time.Second
	if interval < MinCollectionInterval {
		interval = MinCollectionInterval
	}
	return interval, true
}

func (r *Runnable) cycle(ctx context.Context) (time.Duration, error) {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest-metrics")
	now := r.now()
	recheck := r.recheckInterval()

	refreshDueBeforeCheck := r.lastRefreshAt.IsZero() ||
		now.Sub(r.lastRefreshAt) >= nextCollectionInterval(r.lastInterval)

	var cluster cnpgv1.Cluster
	clusterCtx, cancelCluster := context.WithTimeout(ctx, r.k8sTimeout())
	err := r.Client.Get(clusterCtx, r.ClusterKey, &cluster)
	cancelCluster()
	if err != nil {
		if refreshDueBeforeCheck {
			r.Collector.RecordActiveTargetFailure(ctx)
		}
		return recheck, err
	}

	configuration := config.NewFromCluster(&cluster)
	target, isPrimary := metricsTargetFromConfig(configuration, r.CurrentPodName)
	if !isPrimary {
		r.Collector.Deactivate()
		r.lastRefreshAt = time.Time{}
		r.lastRefreshTarget = metricsTarget{}
		contextLogger.Debug("Skipping metrics collection on non-primary or unconfigured pod",
			"currentPrimary", cluster.Status.CurrentPrimary,
			"podName", r.CurrentPodName)
		return recheck, nil
	}

	gen := r.Collector.ActivateTarget(target)

	var archive pgbackrestv1.Archive
	archiveCtx, cancelArchive := context.WithTimeout(ctx, r.k8sTimeout())
	err = r.Client.Get(archiveCtx, configuration.GetArchiveObjectKey(), &archive)
	cancelArchive()
	if err != nil {
		r.Collector.StoreFailure(ctx, gen, target)
		r.lastRefreshAt = now
		r.lastRefreshTarget = target
		return recheck, err
	}

	interval, enabled := collectionInterval(&archive)
	r.lastInterval = interval
	if !enabled {
		r.Collector.ClearSnapshot(gen)
		r.lastRefreshAt = time.Time{}
		r.lastRefreshTarget = target
		contextLogger.Debug("Metrics collection is disabled for this Archive", "archive", archive.Name)
		return min(interval, recheck), nil
	}

	if !r.lastRefreshAt.IsZero() && r.lastRefreshTarget == target {
		elapsed := now.Sub(r.lastRefreshAt)
		if elapsed < interval {
			return min(interval-elapsed, recheck), nil
		}
	}

	cmdCtx, cancelCmd := context.WithTimeout(ctx, r.commandTimeoutFor(interval))
	defer cancelCmd()

	r.Collector.Refresh(cmdCtx, gen, target, &archive)
	r.lastRefreshAt = r.now()
	r.lastRefreshTarget = target
	return min(interval, recheck), nil
}
