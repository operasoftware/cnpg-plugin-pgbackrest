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
	"errors"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cnpg-i/pkg/metrics"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	extendedclient "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/instance/internal/client"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
	pgbackrestCommand "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/command"
)

var _ = Describe("recordBackupOutcome", func() {
	const stanza = "main"
	key := client.ObjectKey{Namespace: "default", Name: "archive"}
	readAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	oldest := readAt.Add(-72 * time.Hour)
	newest := readAt.Add(-time.Hour)

	var (
		archive      *pgbackrestv1.Archive
		base         client.WithWatch
		failStatus   bool
		statusWrites int
		svc          BackupServiceImplementation
	)

	fullCatalog := func() *catalog.Catalog {
		return &catalog.Catalog{
			Stanza: stanza,
			Repos:  []catalog.PgbackrestRepo{{Key: 1}},
			Backups: []catalog.PgbackrestBackup{
				{ID: "old", Time: catalog.PgbackrestBackupTime{Start: oldest.Add(-time.Minute).Unix(), Stop: oldest.Unix()}},
				{ID: "new", Time: catalog.PgbackrestBackupTime{Start: newest.Add(-time.Minute).Unix(), Stop: newest.Unix()}},
			},
		}
	}
	run := func() backupRun {
		return backupRun{
			target: newStatusTarget(archive, stanza), createStanza: true,
			metadata: map[string]string{"k": "v"},
		}
	}
	window := func(ctx context.Context) pgbackrestv1.RecoveryWindow {
		var got pgbackrestv1.Archive
		Expect(base.Get(ctx, key, &got)).To(Succeed())
		return got.Status.StanzaRecoveryWindow[stanza]
	}

	BeforeEach(func() {
		failStatus, statusWrites = false, 0
		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		archive = &pgbackrestv1.Archive{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, UID: "uid-1", Generation: 3},
			Spec:       pgbackrestv1.ArchiveSpec{Configuration: testConfiguration},
		}
		base = fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(archive).
			WithStatusSubresource(&pgbackrestv1.Archive{}).
			Build()
		writer := interceptor.NewClient(base, interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object,
				opts ...client.SubResourceUpdateOption,
			) error {
				statusWrites++
				if err := ctx.Err(); err != nil {
					return err
				}
				if failStatus {
					return errors.New("status update refused")
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		})
		// The fake client ignores contexts, a real one does not.
		reader := interceptor.NewClient(base, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object,
				opts ...client.GetOption,
			) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return c.Get(ctx, k, obj, opts...)
			},
		})
		svc = BackupServiceImplementation{Client: writer, APIReader: reader}
		Expect(base.Get(context.Background(), key, archive)).To(Succeed())
	})

	It("records the window computed from the full catalog after a successful backup", func(ctx SpecContext) {
		recordBackupOutcome(ctx, svc, run(), fullCatalog(), readAt, nil)

		got := window(ctx)
		Expect(got.FirstRecoverabilityPoint).ToNot(BeNil())
		Expect(got.FirstRecoverabilityPoint.Time).To(BeTemporally("==", oldest))
		Expect(got.LastSuccessfulBackupTime).ToNot(BeNil())
		Expect(got.LastSuccessfulBackupTime.Time).To(BeTemporally("==", newest))
		Expect(got.LastFullCatalogReadTime).ToNot(BeNil())
		Expect(got.LastFullCatalogReadTime.Time).To(BeTemporally("==", readAt))
		Expect(got.LastFailedBackupTime).To(BeNil())
	})

	It("does not return or panic when the status update fails", func(ctx SpecContext) {
		failStatus = true
		Expect(func() {
			recordBackupOutcome(ctx, svc, run(), fullCatalog(), readAt, nil)
			recordBackupOutcome(ctx, svc, run(), nil, readAt, errors.New("boom"))
		}).ToNot(Panic())
		Expect(statusWrites).To(BeNumerically(">=", 2))
		Expect(window(ctx)).To(Equal(pgbackrestv1.RecoveryWindow{}))
	})

	It("records the failed time and leaves the window alone after a failed backup", func(ctx SpecContext) {
		recordBackupOutcome(ctx, svc, run(), fullCatalog(), readAt, nil)
		before := window(ctx)

		recordBackupOutcome(ctx, svc, run(), nil, readAt.Add(time.Minute), errors.New("take failed"))

		got := window(ctx)
		Expect(got.LastFailedBackupTime).ToNot(BeNil())
		Expect(got.LastFailedBackupTime.Time).To(BeTemporally("~", time.Now(), time.Minute))
		got.LastFailedBackupTime = nil
		Expect(got).To(Equal(before))
	})

	It("records the outcome even when the RPC context is already cancelled", func() {
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		recordBackupOutcome(cancelled, svc, run(), nil, readAt, errors.New("take failed"))
		Expect(window(context.Background()).LastFailedBackupTime).ToNot(BeNil())

		recordBackupOutcome(cancelled, svc, run(), fullCatalog(), readAt, nil)
		Expect(window(context.Background()).LastFullCatalogReadTime).ToNot(BeNil())
	})

	It("serves what it recorded through the metrics of a caching client", func(ctx SpecContext) {
		typed := fullCatalog()
		typed.Backups[0].Type, typed.Backups[0].Database.RepoKey = "full", 1
		typed.Backups[1].Type, typed.Backups[1].Database.RepoKey = "incr", 1
		recordBackupOutcome(ctx, svc, run(), typed, readAt, nil)
		recordBackupOutcome(ctx, svc, run(), nil, time.Time{}, errors.New("take failed"))
		failedAt := window(ctx).LastFailedBackupTime
		Expect(failedAt).ToNot(BeNil())

		cluster := cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: "cluster-example"},
			Spec: cnpgv1.ClusterSpec{Plugins: []cnpgv1.PluginConfiguration{{
				Name:       metadata.PluginName,
				Parameters: map[string]string{"pgbackrestObjectName": key.Name, "stanza": stanza},
			}}},
		}
		clusterDefinition, err := json.Marshal(cluster)
		Expect(err).ToNot(HaveOccurred())
		metricsService := MetricsServiceImplementation{Client: extendedclient.NewExtendedClient(base)}

		result, err := metricsService.Collect(ctx, &metrics.CollectMetricsRequest{ClusterDefinition: clusterDefinition})

		Expect(err).ToNot(HaveOccurred())
		values := map[string]float64{}
		for _, metric := range result.Metrics {
			name := metric.FqName
			if len(metric.VariableLabels) > 0 {
				name += "{" + strings.Join(metric.VariableLabels, ",") + "}"
			}
			values[name] = metric.Value
		}
		Expect(values).To(Equal(map[string]float64{
			"cnpg_pgbackrest_first_recoverability_point":          float64(oldest.Unix()),
			"cnpg_pgbackrest_last_available_backup_timestamp":     float64(newest.Unix()),
			"cnpg_pgbackrest_last_failed_backup_timestamp":        float64(failedAt.Unix()),
			"cnpg_pgbackrest_last_full_catalog_read_timestamp":    float64(readAt.Unix()),
			"cnpg_pgbackrest_last_partial_catalog_read_timestamp": 0,
			"cnpg_pgbackrest_last_backup_timestamp{1,full}":       float64(oldest.Unix()),
			"cnpg_pgbackrest_last_backup_timestamp{1,diff}":       0,
			"cnpg_pgbackrest_last_backup_timestamp{1,incr}":       float64(newest.Unix()),
		}))
	})

	Describe("runBackup", func() {
		var (
			runner *fakeRunner
		)
		BeforeEach(func() {
			runner = &fakeRunner{
				single: &catalog.Catalog{Stanza: stanza, Backups: []catalog.PgbackrestBackup{
					{ID: "new", Time: catalog.PgbackrestBackupTime{Start: newest.Add(-time.Minute).Unix(), Stop: newest.Unix()}},
				}},
				full: fullCatalog(),
			}
		})

		It("records the failed time when the stanza cannot be created", func(ctx SpecContext) {
			runner.stanzaErr = errors.New("stanza failed")
			_, err := svc.runBackup(ctx, runner, run())
			Expect(err).To(MatchError("stanza failed"))
			Expect(runner.takes).To(BeZero())
			Expect(window(ctx).LastFailedBackupTime).ToNot(BeNil())
		})

		It("returns the take error and records the failed time without touching the window", func(ctx SpecContext) {
			runner.takeErr = errors.New("take failed")
			_, err := svc.runBackup(ctx, runner, run())
			Expect(err).To(MatchError("take failed"))
			got := window(ctx)
			Expect(got.LastFailedBackupTime).ToNot(BeNil())
			Expect(got.FirstRecoverabilityPoint).To(BeNil())
			Expect(got.LastFullCatalogReadTime).To(BeNil())
		})

		It("returns the catalog read error and records the failed time", func(ctx SpecContext) {
			runner.infoErr = errors.New("info failed")
			_, err := svc.runBackup(ctx, runner, run())
			Expect(err).To(MatchError("info failed"))
			Expect(window(ctx).LastFailedBackupTime).ToNot(BeNil())
		})

		It("computes the window from the full catalog and does not record a failure", func(ctx SpecContext) {
			result, err := svc.runBackup(ctx, runner, run())
			Expect(err).ToNot(HaveOccurred())
			Expect(result.BackupId).To(Equal("new"))
			Expect(result.Metadata).To(Equal(map[string]string{"k": "v"}))

			got := window(ctx)
			Expect(got.FirstRecoverabilityPoint).ToNot(BeNil())
			Expect(got.FirstRecoverabilityPoint.Time).To(BeTemporally("==", oldest))
			Expect(got.LastSuccessfulBackupTime).ToNot(BeNil())
			Expect(got.LastSuccessfulBackupTime.Time).To(BeTemporally("==", newest))
			Expect(got.LastFailedBackupTime).To(BeNil())
		})

		It("bounds every pgbackrest info call of the lookup on its own, not the lookup as a whole", func(ctx SpecContext) {
			_, err := svc.runBackup(ctx, runner, run())
			Expect(err).ToNot(HaveOccurred())
			Expect(runner.infoHasDeadline).To(BeFalse())
			Expect(runner.infoQueryTimeout).To(Equal(catalogReadTimeout))
		})

		It("fails without panicking when the single catalog has no backups", func(ctx SpecContext) {
			runner.single = &catalog.Catalog{Stanza: stanza}
			_, err := svc.runBackup(ctx, runner, run())
			Expect(err).To(HaveOccurred())
			Expect(window(ctx).LastFailedBackupTime).ToNot(BeNil())
		})

		It("still returns the result when the status update fails", func(ctx SpecContext) {
			failStatus = true
			result, err := svc.runBackup(ctx, runner, run())
			Expect(err).ToNot(HaveOccurred())
			Expect(result.BackupId).To(Equal("new"))
			Expect(statusWrites).To(BeNumerically(">=", 1))
		})
	})
})

type fakeRunner struct {
	single, full *catalog.Catalog
	stanzaErr    error
	takeErr      error
	infoErr      error
	takes        int

	infoHasDeadline  bool
	infoQueryTimeout time.Duration
}

func (f *fakeRunner) CreatePgbackrestStanza(context.Context, string, []string) error {
	return f.stanzaErr
}

func (f *fakeRunner) Take(context.Context, string, string, []string, string) error {
	f.takes++
	return f.takeErr
}

func (f *fakeRunner) GetExecutedBackupInfo(
	ctx context.Context, _ string, _ string, _ []string,
) (*catalog.Catalog, *catalog.Catalog, error) {
	_, f.infoHasDeadline = ctx.Deadline()
	f.infoQueryTimeout, _ = pgbackrestCommand.QueryTimeout(ctx)
	return f.single, f.full, f.infoErr
}
