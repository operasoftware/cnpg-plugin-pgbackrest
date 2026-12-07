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
	"strconv"
	"time"

	"github.com/cloudnative-pg/cnpg-i/pkg/metrics"
	"github.com/cloudnative-pg/machinery/pkg/log"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/operator/config"
)

const (
	firstRecoverabilityPointMetric        = "cnpg_pgbackrest_first_recoverability_point"
	lastAvailableBackupTimestampMetric    = "cnpg_pgbackrest_last_available_backup_timestamp"
	lastFailedBackupTimestampMetric       = "cnpg_pgbackrest_last_failed_backup_timestamp"
	lastFullCatalogReadTimestampMetric    = "cnpg_pgbackrest_last_full_catalog_read_timestamp"
	lastPartialCatalogReadTimestampMetric = "cnpg_pgbackrest_last_partial_catalog_read_timestamp"
	lastBackupTimestampMetric             = "cnpg_pgbackrest_last_backup_timestamp"
)

// metricsReadTimeout bounds the Archive read of a scrape: CloudNativePG calls Collect without a deadline.
// It is a variable so that tests can shorten it.
var metricsReadTimeout = 5 * time.Second

// MetricsServiceImplementation is the implementation of the Metrics Service
type MetricsServiceImplementation struct {
	metrics.UnimplementedMetricsServer
	// Must be a client with a cache: Collect runs on every scrape of every pod. It must not be the
	// client of WAL archiving, whose cache lock a hung read would hold.
	Client client.Client
}

// GetCapabilities implements the MetricsServer interface
func (m MetricsServiceImplementation) GetCapabilities(
	_ context.Context,
	_ *metrics.MetricsCapabilitiesRequest,
) (*metrics.MetricsCapabilitiesResult, error) {
	return &metrics.MetricsCapabilitiesResult{
		Capabilities: []*metrics.MetricsCapability{
			{
				Type: &metrics.MetricsCapability_Rpc{
					Rpc: &metrics.MetricsCapability_RPC{
						Type: metrics.MetricsCapability_RPC_TYPE_METRICS,
					},
				},
			},
		},
	}, nil
}

// Define implements the MetricsServer interface
func (m MetricsServiceImplementation) Define(
	_ context.Context,
	_ *metrics.DefineMetricsRequest,
) (*metrics.DefineMetricsResult, error) {
	gauge := func(name, help string, labels ...string) *metrics.Metric {
		return &metrics.Metric{
			FqName:         name,
			Help:           help,
			ValueType:      &metrics.MetricType{Type: metrics.MetricType_TYPE_GAUGE},
			VariableLabels: labels,
		}
	}

	return &metrics.DefineMetricsResult{
		Metrics: []*metrics.Metric{
			gauge(firstRecoverabilityPointMetric,
				"The first point of recoverability for pgBackRest as a unix timestamp"),
			gauge(lastAvailableBackupTimestampMetric,
				"The last available backup timestamp for pgBackRest as a unix timestamp"),
			gauge(lastFailedBackupTimestampMetric,
				"The last failed backup timestamp for pgBackRest as a unix timestamp"),
			gauge(lastFullCatalogReadTimestampMetric,
				"The last time the pgBackRest catalog was read in full from every repository, as a unix timestamp"),
			gauge(lastPartialCatalogReadTimestampMetric,
				"The last time the pgBackRest catalog was read while at least one repository could not be read, "+
					"as a unix timestamp"),
			gauge(lastBackupTimestampMetric,
				"The stop time of the last completed pgBackRest backup of the given type in the given repository, "+
					"as a unix timestamp",
				"repo", "type"),
		},
	}, nil
}

// Collect implements the MetricsServer interface. It serves the recovery window
// kept in the Archive status and never calls pgBackRest.
func (m MetricsServiceImplementation) Collect(
	ctx context.Context,
	request *metrics.CollectMetricsRequest,
) (*metrics.CollectMetricsResult, error) {
	contextLogger := log.FromContext(ctx)

	configuration, err := config.NewFromClusterJSON(request.ClusterDefinition)
	if err != nil {
		return nil, fmt.Errorf("while parsing cluster definition: %w", err)
	}

	if configuration.PgbackrestObjectName == "" {
		contextLogger.Debug("No pgbackrest archive configured, skipping metrics collection")
		return &metrics.CollectMetricsResult{}, nil
	}

	readCtx, cancel := context.WithTimeout(ctx, metricsReadTimeout)
	defer cancel()
	var archive pgbackrestv1.Archive
	if err := m.Client.Get(readCtx, configuration.GetArchiveObjectKey(), &archive); err != nil {
		return nil, fmt.Errorf("while getting archive object: %w", err)
	}

	// A window of other repositories says nothing about the configured ones; a failed backup still does.
	window := forRepositories(
		archive.Status.StanzaRecoveryWindow[configuration.Stanza],
		newRepositorySet(&archive.Spec.Configuration).key)

	collected := []*metrics.CollectMetric{
		{FqName: firstRecoverabilityPointMetric, Value: unixOrZero(window.FirstRecoverabilityPoint)},
		{FqName: lastAvailableBackupTimestampMetric, Value: unixOrZero(window.LastSuccessfulBackupTime)},
		{FqName: lastFailedBackupTimestampMetric, Value: unixOrZero(window.LastFailedBackupTime)},
		{FqName: lastFullCatalogReadTimestampMetric, Value: unixOrZero(window.LastFullCatalogReadTime)},
		{FqName: lastPartialCatalogReadTimestampMetric, Value: unixOrZero(window.LastPartialCatalogReadTime)},
	}

	byRepository := make(map[int]pgbackrestv1.RepositoryBackups, len(window.RepositoryBackups))
	for _, backups := range window.RepositoryBackups {
		byRepository[int(backups.Repo)] = backups
	}
	for repo := 1; repo <= len(archive.Spec.Configuration.Repositories); repo++ {
		// No entry means the repository was never read: a zero would look like "no backup" to the alerts.
		backups, read := byRepository[repo]
		if !read {
			continue
		}
		for _, series := range []struct {
			backupType string
			time       *metav1.Time
		}{
			{"full", backups.LastFullBackupTime},
			{"diff", backups.LastDiffBackupTime},
			{"incr", backups.LastIncrBackupTime},
		} {
			collected = append(collected, &metrics.CollectMetric{
				FqName:         lastBackupTimestampMetric,
				Value:          unixOrZero(series.time),
				VariableLabels: []string{strconv.Itoa(repo), series.backupType},
			})
		}
	}

	return &metrics.CollectMetricsResult{Metrics: collected}, nil
}

func unixOrZero(t *metav1.Time) float64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return float64(t.Unix())
}
