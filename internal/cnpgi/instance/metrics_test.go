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
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cnpg-i/pkg/metrics"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
)

var _ = Describe("MetricsServiceImplementation", func() {
	const (
		namespace   = "default"
		clusterName = "cluster-example"
		archiveName = "archive-example"
	)

	var (
		firstPoint = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
		lastOK     = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
		lastFailed = time.Date(2026, 1, 3, 10, 0, 0, 0, time.UTC)
		lastFull   = time.Date(2026, 1, 4, 10, 0, 0, 0, time.UTC)
		lastPart   = time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	)

	mt := func(t time.Time) *metav1.Time {
		v := metav1.NewTime(t)
		return &v
	}

	clusterJSON := func(parameters map[string]string) []byte {
		cluster := cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
			Spec: cnpgv1.ClusterSpec{
				Plugins: []cnpgv1.PluginConfiguration{
					{Name: metadata.PluginName, Parameters: parameters},
				},
			},
		}
		raw, err := json.Marshal(cluster)
		Expect(err).ToNot(HaveOccurred())
		return raw
	}

	service := func(archive *pgbackrestv1.Archive) MetricsServiceImplementation {
		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		builder := fake.NewClientBuilder().WithScheme(scheme)
		if archive != nil {
			builder = builder.WithObjects(archive)
		}
		return MetricsServiceImplementation{Client: builder.Build()}
	}

	archiveWith := func(windows map[string]pgbackrestv1.RecoveryWindow) *pgbackrestv1.Archive {
		return &pgbackrestv1.Archive{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: archiveName},
			Spec:       pgbackrestv1.ArchiveSpec{Configuration: testConfiguration},
			Status:     pgbackrestv1.ArchiveStatus{StanzaRecoveryWindow: windows},
		}
	}

	collected := func(result *metrics.CollectMetricsResult) map[string]float64 {
		values := map[string]float64{}
		for _, metric := range result.Metrics {
			if metric.FqName == lastBackupTimestampMetric {
				continue
			}
			Expect(metric.VariableLabels).To(BeEmpty())
			values[metric.FqName] = metric.Value
		}
		return values
	}

	// perRepository maps "<repo>/<type>" to the value of the series of the per-repository metric.
	perRepository := func(result *metrics.CollectMetricsResult) map[string]float64 {
		values := map[string]float64{}
		for _, metric := range result.Metrics {
			if metric.FqName != lastBackupTimestampMetric {
				continue
			}
			Expect(metric.VariableLabels).To(HaveLen(2))
			values[metric.VariableLabels[0]+"/"+metric.VariableLabels[1]] = metric.Value
		}
		return values
	}

	twoRepositories := func() pgbackrestApi.PgbackrestConfiguration {
		return pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				testConfiguration.Repositories[0],
				{EndpointURL: "https://s3.example.com", Bucket: "bucket", DestinationPath: "/second"},
			},
		}
	}

	twoRepositoriesArchive := func(window pgbackrestv1.RecoveryWindow) *pgbackrestv1.Archive {
		configuration := twoRepositories()
		window.Repositories = newRepositorySet(&configuration).key
		archive := archiveWith(map[string]pgbackrestv1.RecoveryWindow{clusterName: window})
		archive.Spec.Configuration = configuration
		return archive
	}

	collect := func(ctx context.Context, archive *pgbackrestv1.Archive) *metrics.CollectMetricsResult {
		result, err := service(archive).Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
		})
		Expect(err).ToNot(HaveOccurred())
		return result
	}

	allZero := map[string]float64{
		"cnpg_pgbackrest_first_recoverability_point":          0,
		"cnpg_pgbackrest_last_available_backup_timestamp":     0,
		"cnpg_pgbackrest_last_failed_backup_timestamp":        0,
		"cnpg_pgbackrest_last_full_catalog_read_timestamp":    0,
		"cnpg_pgbackrest_last_partial_catalog_read_timestamp": 0,
	}

	It("defines exactly the six gauges", func(ctx SpecContext) {
		result, err := MetricsServiceImplementation{}.Define(ctx, &metrics.DefineMetricsRequest{})
		Expect(err).ToNot(HaveOccurred())

		names := make([]string, 0, len(result.Metrics))
		for _, metric := range result.Metrics {
			names = append(names, metric.FqName)
			Expect(metric.ValueType.Type).To(Equal(metrics.MetricType_TYPE_GAUGE))
			if metric.FqName == lastBackupTimestampMetric {
				Expect(metric.VariableLabels).To(Equal([]string{"repo", "type"}))
			} else {
				Expect(metric.VariableLabels).To(BeEmpty())
			}
		}
		Expect(names).To(ConsistOf(
			"cnpg_pgbackrest_first_recoverability_point",
			"cnpg_pgbackrest_last_available_backup_timestamp",
			"cnpg_pgbackrest_last_failed_backup_timestamp",
			"cnpg_pgbackrest_last_full_catalog_read_timestamp",
			"cnpg_pgbackrest_last_partial_catalog_read_timestamp",
			"cnpg_pgbackrest_last_backup_timestamp",
		))
	})

	It("reports zeros when the stanza has no entry", func(ctx SpecContext) {
		svc := service(archiveWith(map[string]pgbackrestv1.RecoveryWindow{"other": {}}))

		result, err := svc.Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result.Metrics).To(HaveLen(5))
		Expect(collected(result)).To(Equal(allZero))
	})

	It("reports the unix time of every field of the stanza entry", func(ctx SpecContext) {
		svc := service(archiveWith(map[string]pgbackrestv1.RecoveryWindow{
			clusterName: {
				FirstRecoverabilityPoint:   mt(firstPoint),
				LastSuccessfulBackupTime:   mt(lastOK),
				LastFailedBackupTime:       mt(lastFailed),
				LastFullCatalogReadTime:    mt(lastFull),
				LastPartialCatalogReadTime: mt(lastPart),
				Repositories:               testRepositoriesKey,
			},
		}))

		result, err := svc.Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(collected(result)).To(Equal(map[string]float64{
			"cnpg_pgbackrest_first_recoverability_point":          float64(firstPoint.Unix()),
			"cnpg_pgbackrest_last_available_backup_timestamp":     float64(lastOK.Unix()),
			"cnpg_pgbackrest_last_failed_backup_timestamp":        float64(lastFailed.Unix()),
			"cnpg_pgbackrest_last_full_catalog_read_timestamp":    float64(lastFull.Unix()),
			"cnpg_pgbackrest_last_partial_catalog_read_timestamp": float64(lastPart.Unix()),
		}))
	})

	It("reports only the last failed backup for a window read from another repository set", func(ctx SpecContext) {
		svc := service(archiveWith(map[string]pgbackrestv1.RecoveryWindow{
			clusterName: {
				FirstRecoverabilityPoint:   mt(firstPoint),
				LastSuccessfulBackupTime:   mt(lastOK),
				LastFailedBackupTime:       mt(lastFailed),
				LastFullCatalogReadTime:    mt(lastFull),
				LastPartialCatalogReadTime: mt(lastPart),
				Repositories:               `[["https://elsewhere","bucket","/path"]]`,
			},
		}))

		result, err := svc.Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
		})

		Expect(err).ToNot(HaveOccurred())
		expected := map[string]float64{}
		for name, value := range allZero {
			expected[name] = value
		}
		expected["cnpg_pgbackrest_last_failed_backup_timestamp"] = float64(lastFailed.Unix())
		Expect(collected(result)).To(Equal(expected))
	})

	It("returns an error when the Archive does not exist", func(ctx SpecContext) {
		_, err := service(nil).Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
		})

		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("gives up on an Archive read that hangs", func(ctx SpecContext) {
		original := metricsReadTimeout
		metricsReadTimeout = 100 * time.Millisecond
		DeferCleanup(func() { metricsReadTimeout = original })
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })

		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		hanging := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object,
				_ ...client.GetOption,
			) error {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
					return context.Canceled
				}
			},
		}).Build()
		svc := MetricsServiceImplementation{Client: hanging}

		done := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			_, err := svc.Collect(context.Background(), &metrics.CollectMetricsRequest{
				ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
			})
			done <- err
		}()

		Eventually(done, "2s").Should(Receive(MatchError(context.DeadlineExceeded)))
	})

	It("reads the entry of the configured stanza", func(ctx SpecContext) {
		svc := service(archiveWith(map[string]pgbackrestv1.RecoveryWindow{
			clusterName: {LastSuccessfulBackupTime: mt(lastOK), Repositories: testRepositoriesKey},
			"custom":    {LastSuccessfulBackupTime: mt(lastFull), Repositories: testRepositoriesKey},
		}))

		result, err := svc.Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{
				"pgbackrestObjectName": archiveName, "stanza": "custom",
			}),
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(collected(result)["cnpg_pgbackrest_last_available_backup_timestamp"]).
			To(Equal(float64(lastFull.Unix())))
	})

	It("reports zero for the empty fields of an entry", func(ctx SpecContext) {
		svc := service(archiveWith(map[string]pgbackrestv1.RecoveryWindow{
			clusterName: {LastSuccessfulBackupTime: mt(lastOK), Repositories: testRepositoriesKey},
		}))

		result, err := svc.Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{"pgbackrestObjectName": archiveName}),
		})

		Expect(err).ToNot(HaveOccurred())
		expected := map[string]float64{}
		for name, value := range allZero {
			expected[name] = value
		}
		expected["cnpg_pgbackrest_last_available_backup_timestamp"] = float64(lastOK.Unix())
		Expect(collected(result)).To(Equal(expected))
	})

	It("returns an empty result when the cluster has no pgbackrestObjectName", func(ctx SpecContext) {
		result, err := service(nil).Collect(ctx, &metrics.CollectMetricsRequest{
			ClusterDefinition: clusterJSON(map[string]string{}),
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(result.Metrics).To(BeEmpty())
	})

	Describe("per-repository last backup", func() {
		var (
			full1 = time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
			diff1 = time.Date(2026, 2, 2, 10, 0, 0, 0, time.UTC)
			incr1 = time.Date(2026, 2, 3, 10, 0, 0, 0, time.UTC)
			full2 = time.Date(2026, 2, 4, 10, 0, 0, 0, time.UTC)
		)

		It("reports every type of every repository, zero for a missing backup", func(ctx SpecContext) {
			result := collect(ctx, twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				LastSuccessfulBackupTime: mt(lastOK),
				RepositoryBackups: []pgbackrestv1.RepositoryBackups{
					{Repo: 1, LastFullBackupTime: mt(full1), LastDiffBackupTime: mt(diff1), LastIncrBackupTime: mt(incr1)},
					{Repo: 2, LastFullBackupTime: mt(full2)},
				},
			}))

			Expect(result.Metrics).To(HaveLen(5 + 6))
			Expect(collected(result)["cnpg_pgbackrest_last_available_backup_timestamp"]).
				To(Equal(float64(lastOK.Unix())))
			Expect(perRepository(result)).To(Equal(map[string]float64{
				"1/full": float64(full1.Unix()), "1/diff": float64(diff1.Unix()), "1/incr": float64(incr1.Unix()),
				"2/full": float64(full2.Unix()), "2/diff": 0, "2/incr": 0,
			}))
		})

		It("emits the types of a repository in the order full, diff, incr", func(ctx SpecContext) {
			result := collect(ctx, twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				RepositoryBackups: []pgbackrestv1.RepositoryBackups{{Repo: 1}, {Repo: 2}},
			}))

			var order []string
			for _, metric := range result.Metrics {
				if metric.FqName == lastBackupTimestampMetric {
					order = append(order, metric.VariableLabels[0]+"/"+metric.VariableLabels[1])
				}
			}
			Expect(order).To(Equal([]string{"1/full", "1/diff", "1/incr", "2/full", "2/diff", "2/incr"}))
		})

		It("reports no series for a status written without repositoryBackups", func(ctx SpecContext) {
			result := collect(ctx, twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				LastSuccessfulBackupTime: mt(lastOK),
			}))

			Expect(result.Metrics).To(HaveLen(5))
			Expect(perRepository(result)).To(BeEmpty())
		})

		It("reports no series for a window read from another repository set", func(ctx SpecContext) {
			archive := twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				RepositoryBackups: []pgbackrestv1.RepositoryBackups{{Repo: 1, LastFullBackupTime: mt(full1)}},
			})
			window := archive.Status.StanzaRecoveryWindow[clusterName]
			window.Repositories = `[["https://elsewhere","bucket","/path"]]`
			archive.Status.StanzaRecoveryWindow[clusterName] = window

			result := collect(ctx, archive)

			Expect(result.Metrics).To(HaveLen(5))
			Expect(perRepository(result)).To(BeEmpty())
		})

		It("reports only the repositories that have an entry", func(ctx SpecContext) {
			result := collect(ctx, twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				RepositoryBackups: []pgbackrestv1.RepositoryBackups{{Repo: 1, LastFullBackupTime: mt(full1)}},
			}))

			Expect(result.Metrics).To(HaveLen(5 + 3))
			Expect(perRepository(result)).To(Equal(map[string]float64{
				"1/full": float64(full1.Unix()), "1/diff": 0, "1/incr": 0,
			}))
		})

		It("ignores an entry of a repository that is not configured", func(ctx SpecContext) {
			result := collect(ctx, twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				RepositoryBackups: []pgbackrestv1.RepositoryBackups{{Repo: 3, LastFullBackupTime: mt(full2)}},
			}))

			Expect(result.Metrics).To(HaveLen(5))
			Expect(perRepository(result)).To(BeEmpty())
		})

		It("reports zero for the types an entry has no backup of", func(ctx SpecContext) {
			result := collect(ctx, twoRepositoriesArchive(pgbackrestv1.RecoveryWindow{
				RepositoryBackups: []pgbackrestv1.RepositoryBackups{{Repo: 2, LastFullBackupTime: mt(full2)}},
			}))

			Expect(perRepository(result)).To(Equal(map[string]float64{
				"2/full": float64(full2.Unix()), "2/diff": 0, "2/incr": 0,
			}))
		})

		It("reports no per-repository series for an Archive without repositories", func(ctx SpecContext) {
			archive := archiveWith(nil)
			archive.Spec.Configuration = pgbackrestApi.PgbackrestConfiguration{}

			result := collect(ctx, archive)

			Expect(result.Metrics).To(HaveLen(5))
			Expect(perRepository(result)).To(BeEmpty())
		})
	})
})
