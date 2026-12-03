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
	"errors"
	"reflect"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	cnpgutils "github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	machineryapi "github.com/cloudnative-pg/machinery/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
	pgbackrestCommand "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/command"
)

const (
	testNamespace  = "default"
	testClusterUID = types.UID("cluster-uid-1")
	testStanza     = "cluster-example"
)

var (
	testConfiguration = pgbackrestApi.PgbackrestConfiguration{
		Repositories: []pgbackrestApi.PgbackrestRepository{
			{EndpointURL: "https://s3.example.com", Bucket: "bucket", DestinationPath: "/cluster-example"},
		},
	}
	testLocation        = newBackupResultMetadata(testClusterUID, testStanza, &testConfiguration)
	testRepositoriesKey = newRepositorySet(&testConfiguration).key
	// testRepositoryBackups is the per-repository list of a window read from testConfiguration.
	testRepositoryBackups = []pgbackrestv1.RepositoryBackups{{Repo: 1}}
)

func newTestCluster() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNamespace,
			Name:      "cluster-example",
			UID:       testClusterUID,
		},
	}
}

// newTestBackup builds a completed plugin backup of the given cluster with
// this plugin's metadata. Tests override single fields to build the
// negative cases. The cluster label mirrors what CloudNativePG sets on
// every Backup it creates.
func newTestBackup(name, clusterName, backupID string) *cnpgv1.Backup {
	return &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNamespace,
			Name:      name,
			Labels:    map[string]string{cnpgutils.ClusterLabelName: clusterName},
		},
		Spec: cnpgv1.BackupSpec{
			Cluster: cnpgv1.LocalObjectReference{Name: clusterName},
		},
		Status: cnpgv1.BackupStatus{
			Phase:          cnpgv1.BackupPhaseCompleted,
			Method:         cnpgv1.BackupMethodPlugin,
			BackupID:       backupID,
			PluginMetadata: testLocation.toMap(),
		},
	}
}

func remainingBackupNames(ctx context.Context, cli client.Client) []string {
	var list cnpgv1.BackupList
	ExpectWithOffset(1, cli.List(ctx, &list, client.InNamespace(testNamespace))).To(Succeed())
	names := make([]string, 0, len(list.Items))
	for _, b := range list.Items {
		names = append(names, b.Name)
	}
	return names
}

var _ = Describe("catalogUsable", func() {
	usable := func() *catalog.Catalog {
		return &catalog.Catalog{
			Stanza:  testStanza,
			Status:  catalog.PgbackrestStanzaStatus{Code: catalog.StanzaStatusCodeOk},
			Repos:   []catalog.PgbackrestRepo{{Key: 1, Status: catalog.PgbackrestStanzaStatus{Code: catalog.StanzaStatusCodeOk}}},
			Backups: []catalog.PgbackrestBackup{{ID: "20250101-000000F"}},
		}
	}

	It("accepts a complete catalog of the expected stanza", func() {
		Expect(catalogUsable(usable(), testStanza, 1)).To(Succeed())
	})

	It("rejects a catalog of another stanza", func() {
		Expect(catalogUsable(usable(), "other-stanza", 1)).To(MatchError(ContainSubstring("stanza")))
	})

	It("rejects a catalog that does not describe every configured repository", func() {
		c := usable()
		c.Repos = append(c.Repos, catalog.PgbackrestRepo{Key: 2, Status: catalog.PgbackrestStanzaStatus{Code: 99}})
		c.Status.Code = catalog.StanzaStatusCodeMixed
		Expect(catalogUsable(c, testStanza, 2)).To(MatchError(ContainSubstring("repositor")))
	})

	It("reports the status of every repository when the catalog is incomplete", func() {
		c := usable()
		c.Repos = append(c.Repos, catalog.PgbackrestRepo{Key: 2, Status: catalog.PgbackrestStanzaStatus{Code: 99}})
		c.Status.Code = catalog.StanzaStatusCodeMixed
		Expect(catalogUsable(c, testStanza, 2)).To(MatchError(ContainSubstring("1=0 2=99")))
	})

	It("rejects a catalog whose stanza has not been created yet", func() {
		c := usable()
		c.Status.Code = catalog.StanzaStatusCodeMissing
		c.Repos[0].Status.Code = catalog.StanzaStatusCodeMissing
		c.Backups = nil
		Expect(catalogUsable(c, testStanza, 1)).To(MatchError(ContainSubstring("repositor")))
	})

	It("accepts a catalog whose repositories hold no backup", func() {
		c := usable()
		c.Backups = nil
		c.Status.Code = catalog.StanzaStatusCodeNoBackup
		c.Repos[0].Status.Code = catalog.StanzaStatusCodeNoBackup
		Expect(catalogUsable(c, testStanza, 1)).To(Succeed())
	})
})

var _ = Describe("usesSameBackupLocation", func() {
	cluster := newTestCluster()
	secondRepository := pgbackrestApi.PgbackrestRepository{
		EndpointURL: "https://s3.example.com", Bucket: "bucket-2", DestinationPath: "/cluster-example",
	}
	locationWith := func(repositories ...pgbackrestApi.PgbackrestRepository) backupResultMetadata {
		configuration := pgbackrestApi.PgbackrestConfiguration{Repositories: repositories}
		return newBackupResultMetadata(testClusterUID, testStanza, &configuration)
	}

	It("accepts a plugin backup of this cluster taken by this plugin", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeTrue())
	})

	It("accepts a backup taken before a repository was added", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		current := locationWith(testConfiguration.Repositories[0], secondRepository)
		Expect(usesSameBackupLocation(&status, current)).To(BeTrue())
	})

	It("accepts a backup taken before the repositories were reordered", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata = locationWith(testConfiguration.Repositories[0], secondRepository).toMap()
		current := locationWith(secondRepository, testConfiguration.Repositories[0])
		Expect(usesSameBackupLocation(&status, current)).To(BeTrue())
	})

	It("rejects a backup taken before one of its repositories was removed", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata = locationWith(testConfiguration.Repositories[0], secondRepository).toMap()
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects non-plugin backup methods", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.Method = cnpgv1.BackupMethodBarmanObjectStore
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects a different cluster UID", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata = newBackupResultMetadata(types.UID("other-uid"), testStanza, &testConfiguration).toMap()
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects a different plugin", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata["pluginName"] = "barman-cloud.cloudnative-pg.io"
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects backups without plugin metadata", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata = nil
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects backups from older plugin versions without clusterUID", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata = map[string]string{
			"version":     "0.5.2",
			"name":        metadata.Data.Name,
			"displayName": metadata.Data.DisplayName,
		}
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects a backup taken against another stanza", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata = newBackupResultMetadata(testClusterUID, "another-stanza", &testConfiguration).toMap()
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects backups from older plugin versions without stanza", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		delete(status.PluginMetadata, "stanza")
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects a backup written to other repositories", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		status.PluginMetadata["repositories"] = "https://other/bucket/cluster-example"
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})

	It("rejects backups from older plugin versions without repositories", func() {
		status := newTestBackup("b", cluster.Name, "id").Status
		delete(status.PluginMetadata, "repositories")
		Expect(usesSameBackupLocation(&status, testLocation)).To(BeFalse())
	})
})

var _ = Describe("deleteBackupsNotInCatalog", func() {
	var cluster *cnpgv1.Cluster

	BeforeEach(func() {
		cluster = newTestCluster()
	})

	It("deletes completed backups whose ID is not in the catalog and keeps the others", func(ctx SpecContext) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			newTestBackup("in-catalog", cluster.Name, "20250101-000000F"),
			newTestBackup("stale", cluster.Name, "20240101-000000F"),
		).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, []string{"20250101-000000F"}, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("in-catalog"))
	})

	It("keeps backups of other clusters", func(ctx SpecContext) {
		// Labelled for our cluster (so it is listed) but spec'd for another one, to
		// exercise the Spec.Cluster.Name guard rather than the label filter.
		other := newTestBackup("other", cluster.Name, "stale-id")
		other.Spec.Cluster.Name = "another-cluster"
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(other).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("other"))
	})

	It("keeps backups that are not completed", func(ctx SpecContext) {
		failed := newTestBackup("failed", cluster.Name, "")
		failed.Status.Phase = cnpgv1.BackupPhaseFailed
		started := newTestBackup("started", cluster.Name, "")
		started.Status.Phase = cnpgv1.BackupPhaseStarted
		pending := newTestBackup("pending", cluster.Name, "")
		pending.Status.Phase = cnpgv1.BackupPhasePending
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(failed, started, pending).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("failed", "started", "pending"))
	})

	It("keeps backups with a different clusterUID", func(ctx SpecContext) {
		recreated := newTestBackup("old-incarnation", cluster.Name, "stale-id")
		recreated.Status.PluginMetadata = newBackupResultMetadata(types.UID("previous-uid"), testStanza, &testConfiguration).toMap()
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(recreated).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("old-incarnation"))
	})

	It("keeps a backup that completed after the catalog was read", func(ctx SpecContext) {
		catalogReadAt := time.Now()
		fresh := newTestBackup("fresh", cluster.Name, "fresh-id")
		fresh.Status.StoppedAt = &metav1.Time{Time: catalogReadAt.Add(time.Minute)}
		older := newTestBackup("older", cluster.Name, "older-id")
		older.Status.StoppedAt = &metav1.Time{Time: catalogReadAt.Add(-time.Minute)}
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fresh, older).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, catalogReadAt)).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("fresh"))
	})

	It("keeps backups taken against another stanza", func(ctx SpecContext) {
		moved := newTestBackup("other-stanza", cluster.Name, "stale-id")
		moved.Status.PluginMetadata = newBackupResultMetadata(testClusterUID, "another-stanza", &testConfiguration).toMap()
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(moved).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("other-stanza"))
	})

	It("keeps backups written to other repositories", func(ctx SpecContext) {
		moved := newTestBackup("other-repositories", cluster.Name, "stale-id")
		otherConfiguration := pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{EndpointURL: "https://other", Bucket: "bucket", DestinationPath: "/cluster-example"},
			},
		}
		moved.Status.PluginMetadata = newBackupResultMetadata(testClusterUID, testStanza, &otherConfiguration).toMap()
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(moved).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("other-repositories"))
	})

	It("keeps backups without plugin metadata", func(ctx SpecContext) {
		legacy := newTestBackup("legacy", cluster.Name, "stale-id")
		legacy.Status.PluginMetadata = nil
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(legacy).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("legacy"))
	})

	It("keeps every backup whose recorded location does not match the current one", func(ctx SpecContext) {
		// The two shapes the cycle reports together: a backup written elsewhere and
		// one from a plugin version that recorded no location at all.
		moved := newTestBackup("other-repositories", cluster.Name, "stale-1")
		otherConfiguration := pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{EndpointURL: "https://other", Bucket: "bucket", DestinationPath: "/cluster-example"},
			},
		}
		moved.Status.PluginMetadata = newBackupResultMetadata(testClusterUID, testStanza, &otherConfiguration).toMap()
		legacy := newTestBackup("legacy", cluster.Name, "stale-2")
		legacy.Status.PluginMetadata = nil
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(moved, legacy).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("other-repositories", "legacy"))
	})

	It("keeps backups taken with another method", func(ctx SpecContext) {
		barman := newTestBackup("barman", cluster.Name, "stale-id")
		barman.Status.Method = cnpgv1.BackupMethodBarmanObjectStore
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(barman).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("barman"))
	})

	It("ignores NotFound on delete", func(ctx SpecContext) {
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(newTestBackup("stale", cluster.Name, "stale-id")).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.DeleteOption) error {
					return apierrors.NewNotFound(
						schema.GroupResource{Group: "postgresql.cnpg.io", Resource: "backups"}, obj.GetName())
				},
			}).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
	})

	It("ignores Conflict on delete", func(ctx SpecContext) {
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(newTestBackup("recreated", cluster.Name, "stale-id")).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.DeleteOption) error {
					return apierrors.NewConflict(
						schema.GroupResource{Group: "postgresql.cnpg.io", Resource: "backups"}, obj.GetName(),
						errors.New("the UID in the precondition does not match"))
				},
			}).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
	})

	It("deletes with the UID of the listed object as a precondition", func(ctx SpecContext) {
		var seen *types.UID
		stale := newTestBackup("stale", cluster.Name, "stale-id")
		stale.UID = types.UID("uid-stale")
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(stale).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					options := &client.DeleteOptions{}
					options.ApplyOptions(opts)
					if options.Preconditions != nil {
						seen = options.Preconditions.UID
					}
					return c.Delete(ctx, obj, opts...)
				},
			}).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(seen).NotTo(BeNil())
		Expect(*seen).NotTo(BeEmpty())
	})

	It("keeps completed backups that carry no backup ID", func(ctx SpecContext) {
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(newTestBackup("no-id", cluster.Name, "")).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("no-id"))
	})

	It("keeps deleting after a failure and returns the number of failures", func(ctx SpecContext) {
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(
				newTestBackup("fails", cluster.Name, "stale-1"),
				newTestBackup("succeeds", cluster.Name, "stale-2"),
			).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					if obj.GetName() == "fails" {
						return errors.New("boom")
					}
					return c.Delete(ctx, obj, opts...)
				},
			}).Build()

		err := deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())

		Expect(err).To(MatchError(ContainSubstring("failed to delete 1 Backup")))
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("fails"))
	})

	It("lists only the Backups labelled with the cluster name", func(ctx SpecContext) {
		var selector string
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					options := &client.ListOptions{}
					options.ApplyOptions(opts)
					if options.LabelSelector != nil {
						selector = options.LabelSelector.String()
					}
					return c.List(ctx, list, opts...)
				},
			}).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(selector).To(Equal("cnpg.io/cluster=cluster-example"))
	})

	It("walks every page of the list", func(ctx SpecContext) {
		// The fake client does not paginate; emulate two pages with the interceptor.
		calls := 0
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(newTestBackup("stale-1", cluster.Name, "s1"), newTestBackup("stale-2", cluster.Name, "s2")).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					calls++
					if err := c.List(ctx, list, opts...); err != nil {
						return err
					}
					backups := list.(*cnpgv1.BackupList)
					if calls == 1 {
						// First page: one object and a token. The second call returns whatever
						// is still there (the first object is gone by then) and no token.
						backups.Items = backups.Items[:1]
						backups.Continue = "page-2"
					} else {
						backups.Continue = ""
					}
					return nil
				},
			}).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(calls).To(Equal(2))
		Expect(remainingBackupNames(ctx, cli)).To(BeEmpty())
	})

	It("returns an error when the continue token expired, keeping what the pass deleted", func(ctx SpecContext) {
		cli := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(newTestBackup("stale-1", cluster.Name, "s1"), newTestBackup("stale-2", cluster.Name, "s2")).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					options := &client.ListOptions{}
					options.ApplyOptions(opts)
					if options.Continue == "expired" {
						return apierrors.NewResourceExpired("the continue token has expired")
					}
					if err := c.List(ctx, list, opts...); err != nil {
						return err
					}
					if options.Limit > 0 {
						backups := list.(*cnpgv1.BackupList)
						backups.Items = backups.Items[:1]
						backups.Continue = "expired"
					}
					return nil
				},
			}).Build()

		err := deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())

		Expect(apierrors.IsResourceExpired(err)).To(BeTrue())
		Expect(remainingBackupNames(ctx, cli)).To(HaveLen(1))
	})

	It("keeps backups without the cluster label", func(ctx SpecContext) {
		unlabelled := newTestBackup("stale-unlabelled", cluster.Name, "stale-id")
		unlabelled.Labels = nil
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(unlabelled).Build()

		Expect(deleteBackupsNotInCatalog(ctx, cli, cluster, testLocation, nil, time.Now())).To(Succeed())
		Expect(remainingBackupNames(ctx, cli)).To(ConsistOf("stale-unlabelled"))
	})
})

func newTestArchive(intervalSeconds *int32) *pgbackrestv1.Archive {
	return &pgbackrestv1.Archive{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNamespace,
			Name:      "archive",
		},
		Spec: pgbackrestv1.ArchiveSpec{
			Configuration: testConfiguration,
			InstanceSidecarConfiguration: pgbackrestv1.InstanceSidecarConfiguration{
				CatalogMaintenanceIntervalSeconds: intervalSeconds,
			},
		},
	}
}

// newTestClusterWithPlugin enables this plugin on the cluster and points it
// at the given archive. primary is Status.CurrentPrimary.
func newTestClusterWithPlugin(archiveName, primary string) *cnpgv1.Cluster {
	cluster := newTestCluster()
	params := map[string]string{}
	if archiveName != "" {
		params["pgbackrestObjectName"] = archiveName
	}
	cluster.Spec.Plugins = []cnpgv1.PluginConfiguration{{
		Name:       metadata.PluginName,
		Parameters: params,
	}}
	cluster.Status.CurrentPrimary = primary
	return cluster
}

var _ = Describe("nextInterval", func() {
	It("keeps a positive period", func() {
		Expect(nextInterval(30 * time.Minute)).To(Equal(30 * time.Minute))
	})

	It("falls back to the default for zero", func() {
		Expect(nextInterval(0)).To(Equal(defaultCatalogMaintenanceInterval))
	})

	It("falls back to the default for negative values", func() {
		Expect(nextInterval(-5 * time.Second)).To(Equal(defaultCatalogMaintenanceInterval))
	})
})

var _ = Describe("maintenanceInterval", func() {
	It("defaults to the CRD default and stays enabled when unset", func() {
		interval, enabled := maintenanceInterval(newTestArchive(nil))
		Expect(enabled).To(BeTrue())
		Expect(interval).To(Equal(defaultCatalogMaintenanceInterval))
	})

	It("honours a configured interval", func() {
		interval, enabled := maintenanceInterval(newTestArchive(ptr.To[int32](900)))
		Expect(enabled).To(BeTrue())
		Expect(interval).To(Equal(15 * time.Minute))
	})

	It("disables maintenance and returns the default when set to zero", func() {
		interval, enabled := maintenanceInterval(newTestArchive(ptr.To[int32](0)))
		Expect(enabled).To(BeFalse())
		Expect(interval).To(Equal(defaultCatalogMaintenanceInterval))
	})
})

var _ = Describe("windowRead", func() {
	It("is false without an entry for the stanza", func() {
		Expect(windowRead(&pgbackrestv1.Archive{}, testStanza, time.Now())).To(BeFalse())
	})

	It("is false for an entry created by a failed backup only", func() {
		archive := newTestArchive(nil)
		archive.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
			testStanza: {LastFailedBackupTime: &metav1.Time{Time: time.Now()}},
		}
		Expect(windowRead(archive, testStanza, time.Now())).To(BeFalse())
	})

	It("is true once a full or a partial read is recorded", func() {
		now := metav1.Now()
		full := newTestArchive(nil)
		full.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
			testStanza: {LastFullCatalogReadTime: &now, Repositories: testRepositoriesKey, RepositoryBackups: testRepositoryBackups},
		}
		partial := newTestArchive(nil)
		partial.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
			testStanza: {LastPartialCatalogReadTime: &now, Repositories: testRepositoriesKey, RepositoryBackups: testRepositoryBackups},
		}
		Expect(windowRead(full, testStanza, time.Now())).To(BeTrue())
		Expect(windowRead(partial, testStanza, time.Now())).To(BeTrue())
	})

	It("looks at the entry of its own stanza", func() {
		now := metav1.Now()
		archive := newTestArchive(nil)
		archive.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
			"another-stanza": {LastFullCatalogReadTime: &now, Repositories: testRepositoriesKey, RepositoryBackups: testRepositoryBackups},
		}
		Expect(windowRead(archive, testStanza, time.Now())).To(BeFalse())
	})

	It("is false for a fresh read without the per-repository list and true with it", func() {
		now := metav1.Now()
		archive := newTestArchive(nil)
		archive.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
			testStanza: {LastFullCatalogReadTime: &now, Repositories: testRepositoriesKey},
		}
		Expect(windowRead(archive, testStanza, time.Now())).To(BeFalse())

		window := archive.Status.StanzaRecoveryWindow[testStanza]
		window.RepositoryBackups = []pgbackrestv1.RepositoryBackups{{Repo: 1}}
		archive.Status.StanzaRecoveryWindow[testStanza] = window
		Expect(windowRead(archive, testStanza, time.Now())).To(BeTrue())
	})

	DescribeTable("is false once the newest read is older than twice the maintenance interval",
		func(interval *int32, age time.Duration, expected bool) {
			now := time.Now().UTC().Truncate(time.Second)
			full := metav1.NewTime(now.Add(-age - time.Hour))
			partial := metav1.NewTime(now.Add(-age))
			archive := newTestArchive(interval)
			archive.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
				testStanza: {
					LastFullCatalogReadTime: &full, LastPartialCatalogReadTime: &partial,
					Repositories: testRepositoriesKey, RepositoryBackups: testRepositoryBackups,
				},
			}
			Expect(windowRead(archive, testStanza, now)).To(Equal(expected))
		},
		Entry("within twice the configured interval", ptr.To[int32](900), 29*time.Minute, true),
		Entry("older than twice the configured interval", ptr.To[int32](900), 31*time.Minute, false),
		Entry("within twice the default interval when deletion is disabled", ptr.To[int32](0), 59*time.Minute, true),
		Entry("older than twice the default interval when deletion is disabled", ptr.To[int32](0), 61*time.Minute, false),
	)

	It("is false for an entry read from another repository set", func() {
		now := metav1.Now()
		archive := newTestArchive(nil)
		archive.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{
			testStanza: {LastFullCatalogReadTime: &now, Repositories: `[["https://elsewhere","bucket","/path"]]`},
		}
		Expect(windowRead(archive, testStanza, time.Now())).To(BeFalse())
	})
})

var _ = Describe("initialDelay", func() {
	It("stays inside the default maintenance interval", func() {
		for range 100 {
			delay := initialDelay()
			Expect(delay).To(BeNumerically(">=", 0))
			Expect(delay).To(BeNumerically("<", defaultCatalogMaintenanceInterval))
		}
	})
})

var _ = Describe("unreadBackoff", func() {
	DescribeTable("doubles from one minute up to fifteen, never beyond the configured interval",
		func(cycles int, interval, low, high time.Duration) {
			for range 20 {
				backoff := unreadBackoff(cycles, interval)
				Expect(backoff).To(BeNumerically(">=", low))
				Expect(backoff).To(BeNumerically("<=", high))
			}
		},
		Entry("first", 1, defaultCatalogMaintenanceInterval, time.Minute, time.Minute+emptyWindowPollSpread),
		Entry("second", 2, defaultCatalogMaintenanceInterval, 2*time.Minute, 2*time.Minute+emptyWindowPollSpread),
		Entry("third", 3, defaultCatalogMaintenanceInterval, 4*time.Minute, 4*time.Minute+emptyWindowPollSpread),
		Entry("fourth", 4, defaultCatalogMaintenanceInterval, 8*time.Minute, 8*time.Minute+emptyWindowPollSpread),
		Entry("fifth reaches the cap", 5, defaultCatalogMaintenanceInterval, 15*time.Minute, 15*time.Minute+emptyWindowPollSpread),
		Entry("stays at the cap", 50, defaultCatalogMaintenanceInterval, 15*time.Minute, 15*time.Minute+emptyWindowPollSpread),
		Entry("capped by a short interval", 5, 5*time.Minute, 5*time.Minute, 5*time.Minute),
		Entry("capped by the shortest interval", 1, time.Minute, time.Minute, time.Minute),
	)
})

var _ = Describe("CatalogMaintenanceRunnable", func() {
	const podName = "cluster-example-1"
	archiveKey := client.ObjectKey{Namespace: testNamespace, Name: "archive"}

	var (
		clock        time.Time
		readTime     metav1.Time
		base         client.WithWatch
		cli          client.WithWatch
		catalogReads int
		readContext  context.Context
		readResult   *catalog.Catalog
		readErr      error
		statusWrites int
		statusErr    error
		writeCtxErr  error
		runnable     *CatalogMaintenanceRunnable

		backupLists     int
		listHasDeadline bool
		// dropWindows makes the status update behave like an Archive CRD without the status fields: the
		// update is accepted and the object is stored without them. refillSent copies what was stored back
		// into the object that was sent, as a zeroing client decoder would; otherwise it is left as sent.
		dropWindows bool
		// dropRepositoryBackups does the same for an Archive CRD without the per-repository list only.
		dropRepositoryBackups bool
		refillSent            bool
		apiReads              int
	)

	fullCatalog := func() *catalog.Catalog {
		return &catalog.Catalog{
			Stanza: testStanza,
			Repos:  []catalog.PgbackrestRepo{{Key: 1}},
			Backups: []catalog.PgbackrestBackup{{
				ID:   "in-catalog",
				Time: catalog.PgbackrestBackupTime{Start: 1767225000, Stop: 1767225600},
			}},
		}
	}
	partialCatalog := func() *catalog.Catalog {
		c := fullCatalog()
		c.Repos = append(c.Repos, catalog.PgbackrestRepo{Key: 2, Status: catalog.PgbackrestStanzaStatus{Code: 99}})
		c.Status.Code = catalog.StanzaStatusCodeMixed
		return c
	}
	unusableCatalog := func() *catalog.Catalog {
		c := fullCatalog()
		c.Stanza = "another-stanza"
		return c
	}
	archiveWithWindow := func(interval *int32, window *pgbackrestv1.RecoveryWindow) *pgbackrestv1.Archive {
		archive := newTestArchive(interval)
		if window != nil {
			archive.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{testStanza: *window}
		}
		return archive
	}
	readWindow := func() *pgbackrestv1.RecoveryWindow {
		return &pgbackrestv1.RecoveryWindow{
			LastFullCatalogReadTime: &readTime, Repositories: testRepositoriesKey, RepositoryBackups: testRepositoryBackups,
		}
	}
	window := func(ctx context.Context) pgbackrestv1.RecoveryWindow {
		var got pgbackrestv1.Archive
		ExpectWithOffset(1, base.Get(ctx, archiveKey, &got)).To(Succeed())
		return got.Status.StanzaRecoveryWindow[testStanza]
	}
	setup := func(objs ...client.Object) {
		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		Expect(cnpgv1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		base = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
			WithStatusSubresource(&pgbackrestv1.Archive{}).Build()
		cli = interceptor.NewClient(base, interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object,
				opts ...client.SubResourceUpdateOption,
			) error {
				statusWrites++
				writeCtxErr = ctx.Err()
				if statusErr != nil {
					return statusErr
				}
				archive, ok := obj.(*pgbackrestv1.Archive)
				if !ok || (!dropWindows && !dropRepositoryBackups) {
					return c.SubResource(sub).Update(ctx, obj, opts...)
				}
				stored := archive.DeepCopy()
				if dropWindows {
					stored.Status.StanzaRecoveryWindow = nil
				}
				for stanza, window := range stored.Status.StanzaRecoveryWindow {
					window.RepositoryBackups = nil
					stored.Status.StanzaRecoveryWindow[stanza] = window
				}
				if err := c.SubResource(sub).Update(ctx, stored, opts...); err != nil {
					return err
				}
				if refillSent {
					stored.DeepCopyInto(archive)
				}
				return nil
			},
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*cnpgv1.BackupList); ok {
					backupLists++
					_, listHasDeadline = ctx.Deadline()
				}
				return c.List(ctx, list, opts...)
			},
		})
		apiReader := interceptor.NewClient(base, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
				opts ...client.GetOption,
			) error {
				apiReads++
				return c.Get(ctx, key, obj, opts...)
			},
		})
		runnable = &CatalogMaintenanceRunnable{
			Client:         cli,
			APIReader:      apiReader,
			ClusterKey:     types.NamespacedName{Namespace: testNamespace, Name: "cluster-example"},
			CurrentPodName: podName,
			now:            func() time.Time { return clock },
			readCatalog: func(ctx context.Context, _ *pgbackrestApi.PgbackrestConfiguration, _ string, _ []string,
			) (*catalog.Catalog, error) {
				catalogReads++
				readContext = ctx
				return readResult, readErr
			},
		}
	}
	spread := func(d time.Duration) {
		ExpectWithOffset(1, d).To(BeNumerically(">=", emptyWindowPollInterval))
		ExpectWithOffset(1, d).To(BeNumerically("<", emptyWindowPollInterval+emptyWindowPollSpread))
	}

	BeforeEach(func() {
		clock = time.Now().UTC().Truncate(time.Second)
		readTime = metav1.NewTime(clock.Add(-time.Minute))
		catalogReads, statusWrites, backupLists = 0, 0, 0
		readContext, readErr, statusErr, writeCtxErr = nil, nil, nil, nil
		listHasDeadline, dropWindows, dropRepositoryBackups, refillSent, apiReads = false, false, false, false, 0
		readResult = fullCatalog()
	})

	// deadlinesOf records how far ahead the deadline of every Get of the given kinds was.
	deadlinesOf := func(kinds ...client.Object) map[reflect.Type][]time.Duration {
		seen := map[reflect.Type][]time.Duration{}
		runnable.Client = interceptor.NewClient(cli, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
				opts ...client.GetOption,
			) error {
				for _, kind := range kinds {
					if reflect.TypeOf(obj) == reflect.TypeOf(kind) {
						deadline, ok := ctx.Deadline()
						ExpectWithOffset(1, ok).To(BeTrue(), "%T read without a deadline", obj)
						seen[reflect.TypeOf(obj)] = append(seen[reflect.TypeOf(obj)], time.Until(deadline))
					}
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})
		return seen
	}
	boundedByKubernetesReadTimeout := func(seen map[reflect.Type][]time.Duration, kinds ...client.Object) {
		for _, kind := range kinds {
			ExpectWithOffset(1, seen[reflect.TypeOf(kind)]).ToNot(BeEmpty(), "%T was not read", kind)
			for _, remaining := range seen[reflect.TypeOf(kind)] {
				ExpectWithOffset(1, remaining).To(BeNumerically("<=", kubernetesReadTimeout))
				ExpectWithOffset(1, remaining).To(BeNumerically(">", kubernetesReadTimeout-10*time.Second))
			}
		}
	}

	Describe("windowUnread", func() {
		It("does not look at the Archive when the plugin entry of the cluster is disabled", func(ctx SpecContext) {
			cluster := newTestClusterWithPlugin("archive", podName)
			cluster.Spec.Plugins[0].Enabled = ptr.To(false)
			setup(cluster, archiveWithWindow(nil, nil))
			seen := deadlinesOf(&cnpgv1.Cluster{}, &pgbackrestv1.Archive{})

			Expect(runnable.windowUnread(ctx)).To(BeFalse())
			Expect(seen[reflect.TypeOf(&pgbackrestv1.Archive{})]).To(BeEmpty())
		})

		It("bounds its Kubernetes reads", func(ctx SpecContext) {
			setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil))
			seen := deadlinesOf(&cnpgv1.Cluster{}, &pgbackrestv1.Archive{})

			Expect(runnable.windowUnread(ctx)).To(BeTrue())
			boundedByKubernetesReadTimeout(seen, &cnpgv1.Cluster{}, &pgbackrestv1.Archive{})
		})
	})

	Describe("cycle", func() {
		It("bounds the Kubernetes reads but neither the catalog read nor the deletion", func(ctx SpecContext) {
			archive := archiveWithWindow(nil, readWindow())
			// A copy: the repositories of newTestArchive share the array of testConfiguration.
			archive.Spec.Configuration.Repositories = []pgbackrestApi.PgbackrestRepository{testConfiguration.Repositories[0]}
			archive.Spec.Configuration.Repositories[0].AWS = &pgbackrestApi.S3Credentials{
				KeyType:                  pgbackrestApi.KeyTypeShared,
				AccessKeyIDReference:     &machineryapi.SecretKeySelector{LocalObjectReference: machineryapi.LocalObjectReference{Name: "s3"}, Key: "id"},
				SecretAccessKeyReference: &machineryapi.SecretKeySelector{LocalObjectReference: machineryapi.LocalObjectReference{Name: "s3"}, Key: "key"},
			}
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "s3"},
				Data:       map[string][]byte{"id": []byte("id"), "key": []byte("key")},
			}
			setup(newTestClusterWithPlugin("archive", podName), archive, secret,
				newTestBackup("stale", "cluster-example", "stale-id"))
			seen := deadlinesOf(&cnpgv1.Cluster{}, &pgbackrestv1.Archive{}, &corev1.Secret{})

			_, err := runnable.cycle(ctx)

			Expect(err).NotTo(HaveOccurred())
			boundedByKubernetesReadTimeout(seen, &cnpgv1.Cluster{}, &pgbackrestv1.Archive{}, &corev1.Secret{})
			_, catalogReadHasDeadline := readContext.Deadline()
			Expect(catalogReadHasDeadline).To(BeFalse())
			Expect(backupLists).To(Equal(1))
			Expect(listHasDeadline).To(BeFalse())
		})

		It("returns an error and polls again soon when the cluster does not exist", func(ctx SpecContext) {
			setup()

			period, err := runnable.cycle(ctx)

			Expect(err).To(HaveOccurred())
			spread(period)
		})

		DescribeTable("polls again soon when the Cluster or the Archive cannot be read",
			func(ctx SpecContext, primary string, failing client.Object) {
				setup(newTestClusterWithPlugin("archive", primary), archiveWithWindow(nil, nil))
				getErr := errors.New("api server unavailable")
				runnable.Client = interceptor.NewClient(base, interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
						opts ...client.GetOption,
					) error {
						if reflect.TypeOf(obj) == reflect.TypeOf(failing) {
							return getErr
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})

				period, err := runnable.cycle(ctx)

				Expect(err).To(MatchError(getErr))
				spread(period)
				Expect(catalogReads).To(BeZero())
			},
			Entry("primary, Cluster Get fails", podName, &cnpgv1.Cluster{}),
			Entry("primary, Archive Get fails", podName, &pgbackrestv1.Archive{}),
			Entry("replica, Cluster Get fails", "cluster-example-2", &cnpgv1.Cluster{}),
			Entry("replica, Archive Get fails", "cluster-example-2", &pgbackrestv1.Archive{}),
		)

		It("skips the cycle when the plugin is not enabled on the cluster", func(ctx SpecContext) {
			setup(newTestCluster())

			period, err := runnable.cycle(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(period).To(BeZero())
			Expect(catalogReads).To(BeZero())
		})

		It("returns an error when the primary has no archive name", func(ctx SpecContext) {
			setup(newTestClusterWithPlugin("", podName))

			period, err := runnable.cycle(ctx)

			Expect(err).To(MatchError(ContainSubstring("pgbackrestObjectName")))
			Expect(period).To(BeZero())
		})

		It("completes without an error on a replica of a cluster with no Archive of its own", func(ctx SpecContext) {
			setup(newTestClusterWithPlugin("", "cluster-example-2"))

			_, err := runnable.cycle(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(catalogReads).To(BeZero())
		})

		It("returns an error when the archive does not exist", func(ctx SpecContext) {
			setup(newTestClusterWithPlugin("archive", podName))

			_, err := runnable.cycle(ctx)

			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})

		Context("on a replica", func() {
			BeforeEach(func() {
				readResult = fullCatalog()
			})

			It("polls with the short interval and reads no catalog while the window is unread", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", "cluster-example-2"),
					archiveWithWindow(ptr.To[int32](900), nil),
					newTestBackup("stale", "cluster-example", "stale-id"))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				spread(period)
				Expect(catalogReads).To(BeZero())
				Expect(remainingBackupNames(ctx, base)).To(ConsistOf("stale"))
			})

			It("treats an entry created by a failed backup as unread", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", "cluster-example-2"),
					archiveWithWindow(ptr.To[int32](900), &pgbackrestv1.RecoveryWindow{LastFailedBackupTime: &readTime}))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				spread(period)
			})

			It("polls with the short interval while the window has no per-repository list", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", "cluster-example-2"), archiveWithWindow(ptr.To[int32](900),
					&pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: &readTime, Repositories: testRepositoriesKey}))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				spread(period)
				Expect(catalogReads).To(BeZero())
			})

			It("keeps the regular interval once the window has been read", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", "cluster-example-2"),
					archiveWithWindow(ptr.To[int32](900), readWindow()))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(period).To(Equal(15 * time.Minute))
				Expect(catalogReads).To(BeZero())
			})

			It("reads the catalog in the next cycle after it became the primary", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", "cluster-example-2"), archiveWithWindow(nil, nil))
				_, err := runnable.cycle(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(catalogReads).To(BeZero())

				var cluster cnpgv1.Cluster
				Expect(base.Get(ctx, runnable.ClusterKey, &cluster)).To(Succeed())
				cluster.Status.CurrentPrimary = podName
				Expect(base.Update(ctx, &cluster)).To(Succeed())

				_, err = runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(catalogReads).To(Equal(1))
				Expect(window(ctx).LastFullCatalogReadTime).NotTo(BeNil())
			})
		})

		Context("on the primary", func() {
			It("reads the catalog right away while the window is unread and records the window", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(catalogReads).To(Equal(1))
				got := window(ctx)
				Expect(got.LastFullCatalogReadTime).NotTo(BeNil())
				Expect(got.FirstRecoverabilityPoint).NotTo(BeNil())
				Expect(got.LastSuccessfulBackupTime).NotTo(BeNil())
				Expect(period).To(Equal(15 * time.Minute))
			})

			It("reads the catalog right away when the window was written without the per-repository list",
				func(ctx SpecContext) {
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900),
						&pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: &readTime, Repositories: testRepositoriesKey}))
					Expect(runnable.windowUnread(ctx)).To(BeTrue())

					period, err := runnable.cycle(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(catalogReads).To(Equal(1))
					Expect(window(ctx).RepositoryBackups).To(Equal(testRepositoryBackups))
					Expect(period).To(Equal(15 * time.Minute))
				})

			It("records the window of an entry created by a failed backup only", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", podName),
					archiveWithWindow(nil, &pgbackrestv1.RecoveryWindow{LastFailedBackupTime: &readTime}))

				_, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				got := window(ctx)
				Expect(got.LastFullCatalogReadTime).NotTo(BeNil())
				Expect(got.LastFailedBackupTime).NotTo(BeNil())
			})

			It("deletes the Backup objects that left the catalog after refreshing the window", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, readWindow()),
					newTestBackup("stale", "cluster-example", "stale-id"),
					newTestBackup("kept", "cluster-example", "in-catalog"))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(period).To(Equal(defaultCatalogMaintenanceInterval))
				Expect(remainingBackupNames(ctx, base)).To(ConsistOf("kept"))
				Expect(window(ctx).LastFullCatalogReadTime).ToNot(BeNil())
				Expect(window(ctx).LastFullCatalogReadTime.Time).To(BeTemporally(">", readTime.Time))
			})

			It("refreshes the window but deletes nothing when maintenance is disabled", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](0), nil),
					newTestBackup("stale", "cluster-example", "stale-id"))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(catalogReads).To(Equal(1))
				Expect(window(ctx).LastFullCatalogReadTime).NotTo(BeNil())
				Expect(remainingBackupNames(ctx, base)).To(ConsistOf("stale"))
				Expect(period).To(Equal(defaultCatalogMaintenanceInterval))
			})

			It("refreshes the window from a partial catalog and keeps deletion blocked", func(ctx SpecContext) {
				readResult = partialCatalog()
				archive := archiveWithWindow(ptr.To[int32](900), nil)
				archive.Spec.Configuration.Repositories = append(archive.Spec.Configuration.Repositories,
					testConfiguration.Repositories[0])
				setup(newTestClusterWithPlugin("archive", podName), archive,
					newTestBackup("stale", "cluster-example", "stale-id"))

				_, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				got := window(ctx)
				Expect(got.LastPartialCatalogReadTime).NotTo(BeNil())
				Expect(got.LastFullCatalogReadTime).To(BeNil())
				Expect(remainingBackupNames(ctx, base)).To(ConsistOf("stale"))
			})

			It("leaves the status alone for an unusable catalog and keeps polling", func(ctx SpecContext) {
				readResult = unusableCatalog()
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil),
					newTestBackup("stale", "cluster-example", "stale-id"))

				period, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(statusWrites).To(BeZero())
				Expect(window(ctx)).To(Equal(pgbackrestv1.RecoveryWindow{}))
				Expect(remainingBackupNames(ctx, base)).To(ConsistOf("stale"))
				spread(period)
			})

			It("bounds every pgbackrest info call of the catalog read on its own", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, readWindow()))

				_, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				_, hasDeadline := readContext.Deadline()
				Expect(hasDeadline).To(BeFalse())
				timeout, ok := pgbackrestCommand.QueryTimeout(readContext)
				Expect(ok).To(BeTrue())
				Expect(timeout).To(Equal(catalogReadTimeout))
			})

			It("returns an error on a timed out read and polls again soon while the window is unread", func(ctx SpecContext) {
				readResult, readErr = nil, context.DeadlineExceeded
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))

				period, err := runnable.cycle(ctx)

				Expect(err).To(MatchError(context.DeadlineExceeded))
				spread(period)
				Expect(statusWrites).To(BeZero())
			})

			It("polls again soon after a failure while the window is unread", func(ctx SpecContext) {
				// Shared S3 keys without a secret reference fail before the catalog is read.
				archive := archiveWithWindow(ptr.To[int32](900), nil)
				archive.Spec.Configuration.Repositories = []pgbackrestApi.PgbackrestRepository{testConfiguration.Repositories[0]}
				archive.Spec.Configuration.Repositories[0].AWS = &pgbackrestApi.S3Credentials{KeyType: pgbackrestApi.KeyTypeShared}
				setup(newTestClusterWithPlugin("archive", podName), archive)

				period, err := runnable.cycle(ctx)

				Expect(err).To(MatchError(ContainSubstring("missing access key ID")))
				spread(period)
			})

			It("keeps the configured interval when the maintenance fails after the window was read", func(ctx SpecContext) {
				archive := archiveWithWindow(ptr.To[int32](900), readWindow())
				archive.Spec.Configuration.Repositories = []pgbackrestApi.PgbackrestRepository{testConfiguration.Repositories[0]}
				archive.Spec.Configuration.Repositories[0].AWS = &pgbackrestApi.S3Credentials{KeyType: pgbackrestApi.KeyTypeShared}
				setup(newTestClusterWithPlugin("archive", podName), archive)

				period, err := runnable.cycle(ctx)

				Expect(err).To(MatchError(ContainSubstring("missing access key ID")))
				Expect(period).To(Equal(15 * time.Minute))
			})

			It("keeps the configured interval after a read error once the window was read", func(ctx SpecContext) {
				readResult, readErr = nil, errors.New("boom")
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), readWindow()))

				period, err := runnable.cycle(ctx)

				Expect(err).To(MatchError(ContainSubstring("boom")))
				Expect(period).To(Equal(15 * time.Minute))
			})

			It("still deletes the stale Backup objects when the status write fails", func(ctx SpecContext) {
				statusErr = errors.New("status update refused")
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil),
					newTestBackup("stale", "cluster-example", "stale-id"))

				_, err := runnable.cycle(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(statusWrites).To(BeNumerically(">", 0))
				Expect(remainingBackupNames(ctx, base)).To(BeEmpty())
			})

			Context("while the window stays unread", func() {
				It("backs off and does not list the Backups again before their period", func(ctx SpecContext) {
					statusErr = errors.New("status update refused")
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil))

					first, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					second, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())

					spread(first)
					Expect(second).To(BeNumerically(">=", 2*emptyWindowPollInterval))
					Expect(second).To(BeNumerically(">", first))
					Expect(catalogReads).To(Equal(2))
					Expect(backupLists).To(Equal(1))
				})

				It("wakes up for the deletion when it is due before the backoff ends", func(ctx SpecContext) {
					statusErr = errors.New("status update refused")
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](60), nil))

					first, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(first).To(BeNumerically("<=", time.Minute))
					Expect(backupLists).To(Equal(1))

					clock = clock.Add(50 * time.Second)
					second, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(second).To(BeNumerically("<=", 10*time.Second))
					Expect(backupLists).To(Equal(1))

					clock = clock.Add(second)
					_, err = runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(backupLists).To(Equal(2))
				})

				It("never polls less often than the configured interval", func(ctx SpecContext) {
					statusErr = errors.New("status update refused")
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](300), nil))

					for range 6 {
						period, err := runnable.cycle(ctx)
						Expect(err).NotTo(HaveOccurred())
						Expect(period).To(BeNumerically("<=", 5*time.Minute))
					}
				})

				It("starts the backoff over when the pod becomes the primary again", func(ctx SpecContext) {
					statusErr = errors.New("status update refused")
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil))
					setPrimary := func(primary string) {
						var cluster cnpgv1.Cluster
						Expect(base.Get(ctx, runnable.ClusterKey, &cluster)).To(Succeed())
						cluster.Status.CurrentPrimary = primary
						Expect(base.Update(ctx, &cluster)).To(Succeed())
					}

					_, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					second, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(second).To(BeNumerically(">=", 2*emptyWindowPollInterval))

					setPrimary("cluster-example-2")
					_, err = runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					setPrimary(podName)
					again, err := runnable.cycle(ctx)

					Expect(err).NotTo(HaveOccurred())
					spread(again)
				})

				It("starts the backoff over after a cycle that left the window read", func(ctx SpecContext) {
					statusErr = errors.New("status update refused")
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil))
					_, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())

					statusErr = nil
					read, err := runnable.cycle(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(read).To(Equal(defaultCatalogMaintenanceInterval))

					statusErr = errors.New("status update refused")
					clock = clock.Add(2*defaultCatalogMaintenanceInterval + time.Minute)
					again, err := runnable.cycle(ctx)

					Expect(err).NotTo(HaveOccurred())
					spread(again)
				})

				DescribeTable("counts a window that the API server did not persist as unread",
					func(ctx SpecContext, refill bool) {
						dropWindows, refillSent = true, refill
						setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))

						first, err := runnable.cycle(ctx)
						Expect(err).NotTo(HaveOccurred())
						second, err := runnable.cycle(ctx)
						Expect(err).NotTo(HaveOccurred())

						Expect(statusWrites).To(Equal(2))
						spread(first)
						Expect(second).To(BeNumerically(">=", 2*emptyWindowPollInterval))
						Expect(second).To(BeNumerically("<", 15*time.Minute))
					},
					Entry("the sent object is left as it was", false),
					Entry("the sent object is refilled from the response", true),
				)

				DescribeTable("reports a window that the API server did not persist",
					func(ctx SpecContext, refill bool) {
						dropWindows, refillSent = true, refill
						setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))
						var archive pgbackrestv1.Archive
						Expect(base.Get(ctx, archiveKey, &archive)).To(Succeed())
						target := newStatusTarget(&archive, testStanza)

						refresh := runnable.refreshRecoveryWindow(ctx, target,
							newCatalogSnapshot(fullCatalog(), testStanza, target.repositories, clock), fullCatalog(), false)

						Expect(refresh).To(Equal(windowRefresh{read: false, notPersisted: true}))
					},
					Entry("the sent object is left as it was", false),
					Entry("the sent object is refilled from the response", true),
				)

				DescribeTable("reports a window persisted without the per-repository list as not persisted",
					func(ctx SpecContext, refill bool) {
						dropRepositoryBackups, refillSent = true, refill
						setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))
						var archive pgbackrestv1.Archive
						Expect(base.Get(ctx, archiveKey, &archive)).To(Succeed())
						target := newStatusTarget(&archive, testStanza)

						refresh := runnable.refreshRecoveryWindow(ctx, target,
							newCatalogSnapshot(fullCatalog(), testStanza, target.repositories, clock), fullCatalog(), false)

						Expect(refresh).To(Equal(windowRefresh{read: false, notPersisted: true}))
						Expect(window(ctx).LastFullCatalogReadTime).NotTo(BeNil())
						Expect(window(ctx).RepositoryBackups).To(BeEmpty())
					},
					Entry("the sent object is left as it was", false),
					Entry("the sent object is refilled from the response", true),
				)

				It("confirms a persisted window with a fresh read and goes back to the interval", func(ctx SpecContext) {
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))
					var archive pgbackrestv1.Archive
					Expect(base.Get(ctx, archiveKey, &archive)).To(Succeed())
					target := newStatusTarget(&archive, testStanza)

					refresh := runnable.refreshRecoveryWindow(ctx, target,
						newCatalogSnapshot(fullCatalog(), testStanza, target.repositories, clock), fullCatalog(), false)

					Expect(refresh).To(Equal(windowRefresh{read: true}))
					Expect(apiReads).To(Equal(2))
				})

				It("goes back to the interval after the first persisted read", func(ctx SpecContext) {
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))

					period, err := runnable.cycle(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(period).To(Equal(15 * time.Minute))
					Expect(apiReads).To(Equal(2))
				})

				It("does not read the Archive again on a cycle that started with the window read", func(ctx SpecContext) {
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), readWindow()))

					period, err := runnable.cycle(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(statusWrites).To(Equal(1))
					Expect(apiReads).To(Equal(1))
					Expect(period).To(Equal(15 * time.Minute))
				})

				It("runs a deletion skipped by an incomplete catalog as soon as the catalog is complete",
					func(ctx SpecContext) {
						readResult = partialCatalog()
						archive := archiveWithWindow(nil, nil)
						archive.Spec.Configuration.Repositories = append(archive.Spec.Configuration.Repositories,
							pgbackrestApi.PgbackrestRepository{EndpointURL: "https://s3.example.com", Bucket: "bucket-2"})
						setup(newTestClusterWithPlugin("archive", podName), archive,
							newTestBackup("stale", "cluster-example", "stale-id"))

						_, err := runnable.cycle(ctx)
						Expect(err).NotTo(HaveOccurred())
						Expect(backupLists).To(BeZero())

						readResult = fullCatalog()
						readResult.Repos = append(readResult.Repos, catalog.PgbackrestRepo{Key: 2})
						_, err = runnable.cycle(ctx)

						Expect(err).NotTo(HaveOccurred())
						Expect(backupLists).To(Equal(1))
					})
			})

			It("keeps the interval when a newer snapshot is already stored than the cached Archive shows",
				func(ctx SpecContext) {
					newer := metav1.NewTime(clock.Add(time.Minute))
					setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900),
						&pgbackrestv1.RecoveryWindow{
							LastFullCatalogReadTime: &newer, Repositories: testRepositoriesKey,
							RepositoryBackups: testRepositoryBackups,
						}))
					runnable.Client = interceptor.NewClient(cli, interceptor.Funcs{
						Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
							opts ...client.GetOption,
						) error {
							if err := c.Get(ctx, key, obj, opts...); err != nil {
								return err
							}
							if archive, ok := obj.(*pgbackrestv1.Archive); ok {
								archive.Status = pgbackrestv1.ArchiveStatus{}
							}
							return nil
						},
					})

					period, err := runnable.cycle(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(statusWrites).To(BeZero())
					Expect(period).To(Equal(15 * time.Minute))
				})

			It("writes the status even when the cycle context is cancelled meanwhile", func(ctx SpecContext) {
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil))
				cycleCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				runnable.readCatalog = func(context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
				) (*catalog.Catalog, error) {
					cancel()
					return fullCatalog(), nil
				}

				_, err := runnable.cycle(cycleCtx)

				Expect(err).NotTo(HaveOccurred())
				Expect(statusWrites).To(Equal(1))
				Expect(writeCtxErr).NotTo(HaveOccurred())
				Expect(window(ctx).LastFullCatalogReadTime).NotTo(BeNil())
			})
		})
	})

	Describe("Start", func() {
		var (
			waits      []time.Duration
			afterCalls func(n int)
		)

		BeforeEach(func() {
			waits, afterCalls = nil, func(int) {}
		})

		start := func(ctx context.Context) {
			startCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			runnable.after = func(d time.Duration) <-chan time.Time {
				waits = append(waits, d)
				afterCalls(len(waits))
				if len(waits) >= 4 {
					cancel()
					return nil
				}
				ready := make(chan time.Time, 1)
				ready <- time.Time{}
				return ready
			}
			ExpectWithOffset(1, runnable.Start(startCtx)).To(Succeed())
		}

		It("returns when the context is cancelled", func() {
			setup()
			runnable.after = nil
			ctx, cancel := context.WithCancel(context.Background())

			done := make(chan error, 1)
			go func() { done <- runnable.Start(ctx) }()
			cancel()

			Eventually(done, "2s").Should(Receive(BeNil()))
		})

		It("runs the first cycle without the random delay while the window is unread", func(ctx SpecContext) {
			setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(ptr.To[int32](900), nil))

			start(ctx)

			Expect(waits[0]).To(BeNumerically("<", emptyWindowPollSpread))
			Expect(catalogReads).To(BeNumerically(">=", 1))
			Expect(window(ctx).LastFullCatalogReadTime).NotTo(BeNil())
			Expect(waits[1]).To(Equal(15 * time.Minute))
		})

		It("does the same when the window cannot be looked up yet", func(ctx SpecContext) {
			setup()

			start(ctx)

			Expect(waits[0]).To(BeNumerically("<", emptyWindowPollSpread))
		})

		It("waits the spread initial delay when the window has already been read", func(ctx SpecContext) {
			firstWaits := make([]time.Duration, 0, 10)
			for range 10 {
				setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, readWindow()))
				waits = nil
				start(ctx)
				firstWaits = append(firstWaits, waits[0])
			}

			Expect(firstWaits).To(HaveEach(BeNumerically("<", defaultCatalogMaintenanceInterval)))
			Expect(firstWaits).To(ContainElement(BeNumerically(">=", emptyWindowPollSpread)))
		})

		It("starts reading once the pod became the primary without a restart", func(ctx SpecContext) {
			setup(newTestClusterWithPlugin("archive", "cluster-example-2"), archiveWithWindow(nil, nil))
			afterCalls = func(n int) {
				if n != 3 {
					return
				}
				var cluster cnpgv1.Cluster
				Expect(base.Get(ctx, runnable.ClusterKey, &cluster)).To(Succeed())
				cluster.Status.CurrentPrimary = podName
				Expect(base.Update(ctx, &cluster)).To(Succeed())
			}

			start(ctx)

			Expect(waits[0]).To(BeNumerically("<", emptyWindowPollSpread))
			Expect(waits[1:3]).To(HaveEach(BeNumerically("<", emptyWindowPollInterval+emptyWindowPollSpread)))
			Expect(catalogReads).To(Equal(1))
		})

		It("backs off after timed out reads while the window is unread", func(ctx SpecContext) {
			readResult, readErr = nil, context.DeadlineExceeded
			setup(newTestClusterWithPlugin("archive", podName), archiveWithWindow(nil, nil))

			start(ctx)

			Expect(waits[0]).To(BeNumerically("<", emptyWindowPollSpread))
			spread(waits[1])
			Expect(waits[2]).To(BeNumerically(">=", 2*emptyWindowPollInterval))
			Expect(waits[2]).To(BeNumerically("<", 2*emptyWindowPollInterval+emptyWindowPollSpread))
			Expect(waits[3]).To(BeNumerically(">=", 4*emptyWindowPollInterval))
			Expect(catalogReads).To(Equal(3))
		})
	})
})
