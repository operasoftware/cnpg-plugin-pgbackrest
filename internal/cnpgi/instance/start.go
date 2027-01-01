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

package instance

import (
	"context"

	"github.com/cloudnative-pg/cnpg-i-machinery/pkg/pluginhelper/http"
	"github.com/cloudnative-pg/cnpg-i/pkg/backup"
	cnpgiMetrics "github.com/cloudnative-pg/cnpg-i/pkg/metrics"
	restorejob "github.com/cloudnative-pg/cnpg-i/pkg/restore/job"
	"github.com/cloudnative-pg/cnpg-i/pkg/wal"
	"google.golang.org/grpc"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/common"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metrics"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/restore"
)

// CNPGI is the implementation of the PostgreSQL sidecar
type CNPGI struct {
	Client           client.Client
	MetricsCollector *metrics.Collector
	PGDataPath       string
	PGWALPath        string
	SpoolDirectory   string
	// mutually exclusive with serverAddress
	PluginPath   string
	InstanceName string
}

// Start starts the GRPC service
func (c *CNPGI) Start(ctx context.Context) error {
	collector := c.MetricsCollector
	if collector == nil {
		collector = metrics.NewCollector(c.Client, c.InstanceName)
	}

	enrich := func(server *grpc.Server) error {
		wal.RegisterWALServer(server, common.WALServiceImplementation{
			InstanceName:     c.InstanceName,
			Client:           c.Client,
			SpoolDirectory:   c.SpoolDirectory,
			PGDataPath:       c.PGDataPath,
			PGWALPath:        c.PGWALPath,
			DestinationCheck: &common.DestinationCheck{},
		})
		backup.RegisterBackupServer(server, BackupServiceImplementation{
			Client:       c.Client,
			InstanceName: c.InstanceName,
			PGDataPath:   c.PGDataPath,
		})
		// CNPG 1.31+ bootstraps new instances inside the instance pod (cloudnative-pg#11319),
		// so the Restore RPC reaches this sidecar instead of the full-recovery Job one.
		restorejob.RegisterRestoreJobHooksServer(server, &restore.JobHookImpl{
			Client:               c.Client,
			SpoolDirectory:       c.SpoolDirectory,
			PgDataPath:           c.PGDataPath,
			PgWalFolderToSymlink: common.PgWalVolumePgWalPath,
		})
		cnpgiMetrics.RegisterMetricsServer(server, metrics.NewServiceImplementation(collector))
		common.AddHealthCheck(server)
		return nil
	}

	srv := http.Server{
		IdentityImpl: IdentityImplementation{
			Client: c.Client,
		},
		Enrichers:  []http.ServerEnricher{enrich},
		PluginPath: c.PluginPath,
	}

	return srv.Start(ctx)
}
