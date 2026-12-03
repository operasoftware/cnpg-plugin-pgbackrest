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
	"path"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/spf13/viper"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	extendedclient "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/instance/internal/client"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(pgbackrestv1.AddToScheme(scheme))
	utilruntime.Must(cnpgv1.AddToScheme(scheme))
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
}

// Start starts the sidecar informers and CNPG-i server
func Start(ctx context.Context) error {
	setupLog := log.FromContext(ctx)
	setupLog.Info("Starting pgbackrest instance plugin")
	podName := viper.GetString("pod-name")
	clusterName := viper.GetString("cluster-name")
	namespace := viper.GetString("namespace")

	controllerOptions := ctrl.Options{
		Scheme: scheme,
		Client: client.Options{
			Cache: &client.CacheOptions{
				// Backups are listed namespace-wide by the catalog maintenance;
				// an informer would keep every Backup of the namespace in memory.
				DisableFor: []client.Object{
					&corev1.Secret{},
					&pgbackrestv1.Archive{},
					&cnpgv1.Cluster{},
					&cnpgv1.Backup{},
				},
			},
		},
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), controllerOptions)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		return err
	}

	customCacheClient, metricsClient := newSidecarClients(mgr.GetClient())

	if err := mgr.Add(&CNPGI{
		Client:        customCacheClient,
		MetricsClient: metricsClient,
		APIReader:     mgr.GetAPIReader(),
		InstanceName:  podName,
		// TODO: improve
		PGDataPath:     viper.GetString("pgdata"),
		PGWALPath:      path.Join(viper.GetString("pgdata"), "pg_wal"),
		SpoolDirectory: viper.GetString("spool-directory"),
		PluginPath:     viper.GetString("plugin-path"),
	}); err != nil {
		setupLog.Error(err, "unable to create CNPGI runnable")
		return err
	}

	if err := mgr.Add(&CatalogMaintenanceRunnable{
		Client:    customCacheClient,
		APIReader: mgr.GetAPIReader(),
		ClusterKey: types.NamespacedName{
			Namespace: namespace,
			Name:      clusterName,
		},
		CurrentPodName: podName,
	}); err != nil {
		setupLog.Error(err, "unable to create catalog maintenance runnable")
		return err
	}

	if err := mgr.Start(ctx); err != nil {
		return err
	}

	return nil
}

// newSidecarClients returns the caching client shared by WAL archiving, backups and the catalog
// maintenance, and a separate one for the metrics: the caching client holds its lock across the
// network read, so a scrape stuck on the API server must not hold the lock of WAL archiving.
func newSidecarClients(base client.Client) (shared, metrics client.Client) {
	return extendedclient.NewExtendedClient(base), extendedclient.NewExtendedClient(base)
}
