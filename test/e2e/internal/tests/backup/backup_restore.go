/*
Copyright 2024, The CloudNativePG Contributors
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

package backup

import (
	"fmt"
	"slices"
	"strings"
	"time"

	v1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	internalClient "github.com/operasoftware/cnpg-plugin-pgbackrest/test/e2e/internal/client"
	internalCluster "github.com/operasoftware/cnpg-plugin-pgbackrest/test/e2e/internal/cluster"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/test/e2e/internal/command"
	nmsp "github.com/operasoftware/cnpg-plugin-pgbackrest/test/e2e/internal/namespace"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/test/e2e/internal/objectstore"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Backup and restore", func() {
	var namespace *corev1.Namespace
	var cl client.Client
	BeforeEach(func(ctx SpecContext) {
		var err error
		cl, _, err = internalClient.NewClient()
		Expect(err).NotTo(HaveOccurred())
		namespace, err = nmsp.CreateUniqueNamespace(ctx, cl, "backup-restore")
		Expect(err).NotTo(HaveOccurred())
	})
	AfterEach(func(ctx SpecContext) {
		Expect(cl.Delete(ctx, namespace)).To(Succeed())
	})

	DescribeTable("should backup and restore a cluster",
		func(
			ctx SpecContext,
			factory testCaseFactory,
		) {
			testResources := factory.createBackupRestoreTestResources(namespace.Name)

			By("starting the object store deployment")
			Expect(testResources.ObjectStoreResources.Create(ctx, cl)).To(Succeed())

			By("creating the Archive")
			Expect(cl.Create(ctx, testResources.Archive)).To(Succeed())

			By("Creating a CloudNativePG cluster")
			src := testResources.SrcCluster
			Expect(cl.Create(ctx, testResources.SrcCluster)).To(Succeed())

			By("Having the Cluster ready")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(
					ctx,
					types.NamespacedName{
						Name:      src.Name,
						Namespace: src.Namespace,
					},
					src)).To(Succeed())
				g.Expect(internalCluster.IsReady(*src)).To(BeTrue())
			}).WithTimeout(10 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("Adding data to PostgreSQL")
			clientSet, cfg, err := internalClient.NewClientSet()
			Expect(err).NotTo(HaveOccurred())
			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "CREATE TABLE test (i int); INSERT INTO test VALUES (1);"})
			Expect(err).NotTo(HaveOccurred())

			By("Creating a backup")
			backup := testResources.SrcBackup
			Expect(cl.Create(ctx, backup)).To(Succeed())

			By("Waiting for the backup to complete")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(ctx, types.NamespacedName{Name: backup.Name, Namespace: backup.Namespace},
					backup)).To(Succeed())
				g.Expect(backup.Status.Phase).To(BeEquivalentTo(v1.BackupPhaseCompleted))
			}).Within(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

			By("Adding data after the backup")
			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{
					"psql", "-tAc",
					"SELECT pg_switch_wal()" +
						"; INSERT INTO test VALUES (2)",
				})
			Expect(err).NotTo(HaveOccurred())
			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{
					"psql", "-tAc",
					"SELECT pg_switch_wal()",
				})
			Expect(err).NotTo(HaveOccurred())

			By("Restoring the backup")
			dst := testResources.DstCluster
			Expect(cl.Create(ctx, dst)).To(Succeed())

			By("Having the Cluster ready")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(ctx,
					types.NamespacedName{Name: dst.Name, Namespace: dst.Namespace},
					dst)).To(Succeed())
				g.Expect(internalCluster.IsReady(*dst)).To(BeTrue())
			}).WithTimeout(10 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("Verifying the data exists in the restored instance")
			output, _, err := command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: dst.Namespace,
					PodName:       fmt.Sprintf("%v-1", dst.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT count(*) FROM test;"})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(BeEquivalentTo("2\n"))

			By("taking a backup from the restored cluster")
			backup = testResources.DstBackup
			Expect(cl.Create(ctx, backup)).To(Succeed())

			By("Waiting for the backup to complete")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(ctx, types.NamespacedName{Name: backup.Name, Namespace: backup.Namespace},
					backup)).To(Succeed())
				g.Expect(backup.Status.Phase).To(BeEquivalentTo(v1.BackupPhaseCompleted))
			}).Within(3 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
		},
		Entry(
			"using the plugin for backup and restore on S3",
			&s3BackupPluginBackupPluginRestore{},
		),
	)

	DescribeTable("should perform point-in-time recovery",
		func(
			ctx SpecContext,
			factory pitrTestCaseFactory,
		) {
			testResources := factory.createBackupRestoreTestResources(namespace.Name)

			By("starting the object store deployment")
			Expect(testResources.ObjectStoreResources.Create(ctx, cl)).To(Succeed())

			By("creating the Archive")
			Expect(cl.Create(ctx, testResources.Archive)).To(Succeed())

			By("creating a CloudNativePG cluster")
			src := testResources.SrcCluster
			Expect(cl.Create(ctx, testResources.SrcCluster)).To(Succeed())

			By("having the cluster ready")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(
					ctx,
					types.NamespacedName{
						Name:      src.Name,
						Namespace: src.Namespace,
					},
					src)).To(Succeed())
				g.Expect(internalCluster.IsReady(*src)).To(BeTrue())
			}).WithTimeout(10 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("adding initial data to PostgreSQL")
			clientSet, cfg, err := internalClient.NewClientSet()
			Expect(err).NotTo(HaveOccurred())
			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "CREATE TABLE pitr_test (id int, data text, created_at timestamp DEFAULT now());"})
			Expect(err).NotTo(HaveOccurred())

			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "INSERT INTO pitr_test (id, data) VALUES (1, 'before_backup');"})
			Expect(err).NotTo(HaveOccurred())

			By("creating a backup")
			backup := testResources.SrcBackup
			Expect(cl.Create(ctx, backup)).To(Succeed())

			By("waiting for the backup to complete")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(ctx, types.NamespacedName{Name: backup.Name, Namespace: backup.Namespace},
					backup)).To(Succeed())
				g.Expect(backup.Status.Phase).To(BeEquivalentTo(v1.BackupPhaseCompleted))
			}).Within(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "INSERT INTO pitr_test (id, data) VALUES (2, 'after_backup');"})
			Expect(err).NotTo(HaveOccurred())

			By("recording timestamp for PITR target after adding more data")
			time.Sleep(2 * time.Second) // Ensure timestamp difference

			// Record a timestamp for PITR target
			output, _, err := command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT now()::text;"})
			Expect(err).NotTo(HaveOccurred())
			pitrTargetTime := strings.TrimSpace(output)

			By("adding final data that should not appear in PITR restore")
			_, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "INSERT INTO pitr_test (id, data) VALUES (3, 'should_not_appear_in_pitr');"})
			Expect(err).NotTo(HaveOccurred())

			By("switching WAL after the final transaction")
			output, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: src.Namespace,
					PodName:       fmt.Sprintf("%v-1", src.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT pg_walfile_name(pg_switch_wal());"})
			Expect(err).NotTo(HaveOccurred())
			wal := strings.TrimSpace(output)
			Expect(wal).To(MatchRegexp("^[0-9A-F]{24}$"))

			By("waiting for WAL segment " + wal + " in MinIO")
			check := objectstore.NewWALCheckJob(namespace.Name, minio, src.Name, wal)
			Expect(cl.Create(ctx, check)).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(ctx, client.ObjectKeyFromObject(check), check)).To(Succeed())
				g.Expect(check.Status.Succeeded).To(Equal(int32(1)))
			}).Within(2 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())

			By("performing point-in-time recovery to specific timestamp")
			pitrCluster := factory.createPITRCluster(namespace.Name, pitrTargetTime)
			Expect(cl.Create(ctx, pitrCluster)).To(Succeed())

			By("having the PITR cluster ready")
			Eventually(func(g Gomega) {
				g.Expect(cl.Get(ctx,
					types.NamespacedName{Name: pitrCluster.Name, Namespace: pitrCluster.Namespace},
					pitrCluster)).To(Succeed())
				g.Expect(internalCluster.IsReady(*pitrCluster)).To(BeTrue())
			}).WithTimeout(10 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("verifying PITR recovered to correct point in time")

			output, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: pitrCluster.Namespace,
					PodName:       fmt.Sprintf("%v-1", pitrCluster.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT COUNT(*) FROM pitr_test WHERE data = 'before_backup';"})
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(output)).To(Equal("1"), "Should have initial data from before backup")

			output, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: pitrCluster.Namespace,
					PodName:       fmt.Sprintf("%v-1", pitrCluster.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT COUNT(*) FROM pitr_test WHERE data = 'after_backup';"})
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(output)).To(Equal("1"), "Should have data added after backup")

			output, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: pitrCluster.Namespace,
					PodName:       fmt.Sprintf("%v-1", pitrCluster.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT COUNT(*) FROM pitr_test WHERE data = 'should_not_appear_in_pitr';"})
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(output)).To(Equal("0"), "Should NOT have data after PITR target time")

			By("verifying total record count matches expected PITR state")
			output, _, err = command.ExecuteInContainer(ctx,
				*clientSet,
				cfg,
				command.ContainerLocator{
					NamespaceName: pitrCluster.Namespace,
					PodName:       fmt.Sprintf("%v-1", pitrCluster.Name),
					ContainerName: "postgres",
				},
				nil,
				[]string{"psql", "-tAc", "SELECT COUNT(*) FROM pitr_test;"})
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(output)).To(Equal("2"), "Should have exactly 2 records in PITR restore (1 before backup + 1 after backup)")
		},
		Entry(
			"using TargetTime with plugin",
			&s3BackupPluginTargetTimeRestore{},
		),
	)

	It("should restore into a recovery-only cluster and drop the sidecar after bootstrap", func(ctx SpecContext) {
		testResources := s3BackupPluginBackupPluginRestore{}.createBackupRestoreTestResources(namespace.Name)

		By("starting the object store deployment")
		Expect(testResources.ObjectStoreResources.Create(ctx, cl)).To(Succeed())

		By("creating the Archive")
		Expect(cl.Create(ctx, testResources.Archive)).To(Succeed())

		By("creating the source cluster")
		src := testResources.SrcCluster
		Expect(cl.Create(ctx, src)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(cl.Get(ctx, types.NamespacedName{Name: src.Name, Namespace: src.Namespace}, src)).To(Succeed())
			g.Expect(internalCluster.IsReady(*src)).To(BeTrue())
		}).WithTimeout(10 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

		clientSet, cfg, err := internalClient.NewClientSet()
		Expect(err).NotTo(HaveOccurred())
		srcPrimary := command.ContainerLocator{
			NamespaceName: src.Namespace,
			PodName:       fmt.Sprintf("%v-1", src.Name),
			ContainerName: "postgres",
		}

		By("adding data and taking a backup")
		_, _, err = command.ExecuteInContainer(ctx, *clientSet, cfg, srcPrimary, nil,
			[]string{"psql", "-tAc", "CREATE TABLE test (i int); INSERT INTO test VALUES (1);"})
		Expect(err).NotTo(HaveOccurred())

		backup := testResources.SrcBackup
		Expect(cl.Create(ctx, backup)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(cl.Get(ctx, types.NamespacedName{Name: backup.Name, Namespace: backup.Namespace},
				backup)).To(Succeed())
			g.Expect(backup.Status.Phase).To(BeEquivalentTo(v1.BackupPhaseCompleted))
		}).Within(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		By("archiving a WAL segment written after the backup")
		_, _, err = command.ExecuteInContainer(ctx, *clientSet, cfg, srcPrimary, nil,
			[]string{"psql", "-tAc", "SELECT pg_switch_wal()" + "; INSERT INTO test VALUES (2)"})
		Expect(err).NotTo(HaveOccurred())
		_, _, err = command.ExecuteInContainer(ctx, *clientSet, cfg, srcPrimary, nil,
			[]string{"psql", "-tAc", "SELECT pg_switch_wal()"})
		Expect(err).NotTo(HaveOccurred())

		By("restoring into a cluster that does not archive")
		dst := newRecoveryOnlyCluster(namespace.Name)
		Expect(cl.Create(ctx, dst)).To(Succeed())

		By("having the cluster ready without the plugin sidecar in any pod")
		Eventually(func(g Gomega) {
			g.Expect(cl.Get(ctx, types.NamespacedName{Name: dst.Name, Namespace: dst.Namespace}, dst)).To(Succeed())
			g.Expect(internalCluster.IsReady(*dst)).To(BeTrue())

			var pods corev1.PodList
			g.Expect(cl.List(ctx, &pods,
				client.InNamespace(dst.Namespace),
				client.MatchingLabels{
					utils.ClusterLabelName: dst.Name,
					utils.PodRoleLabelName: string(utils.PodRoleInstance),
				},
			)).To(Succeed())
			g.Expect(pods.Items).To(HaveLen(dst.Spec.Instances))
			for _, pod := range pods.Items {
				isSidecar := func(c corev1.Container) bool { return c.Name == "plugin-pgbackrest" }
				g.Expect(slices.ContainsFunc(pod.Spec.InitContainers, isSidecar)).To(BeFalse(), pod.Name)
				g.Expect(slices.ContainsFunc(pod.Spec.Containers, isSidecar)).To(BeFalse(), pod.Name)
			}
		}).WithTimeout(15 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

		By("verifying the restored data")
		output, _, err := command.ExecuteInContainer(ctx, *clientSet, cfg,
			command.ContainerLocator{
				NamespaceName: dst.Namespace,
				PodName:       dst.Status.CurrentPrimary,
				ContainerName: "postgres",
			},
			nil,
			[]string{"psql", "-tAc", "SELECT count(*) FROM test;"})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(BeEquivalentTo("2\n"))
	})
})
