/*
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

package common

import (
	"os"
	"path/filepath"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("walsToPrefetch", func() {
	const walName = "000000010000000000000010"

	DescribeTable("prefetches maxParallel - 1 + extraPrefetch WAL files",
		func(configuration *pgbackrestApi.WalBackupConfiguration, wals, parallel int) {
			prefetch, err := walsToPrefetch(walName, configuration, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(prefetch.WALs).To(HaveLen(wals))
			Expect(prefetch.Parallel).To(Equal(parallel))
			if wals > 0 {
				Expect(prefetch.WALs[0]).To(Equal("000000010000000000000011"))
			}
		},
		Entry("without a WAL configuration", nil, 0, 1),
		Entry("with maxParallel 1", &pgbackrestApi.WalBackupConfiguration{MaxParallel: 1}, 0, 1),
		Entry("with maxParallel 1, ignoring extraPrefetch",
			&pgbackrestApi.WalBackupConfiguration{MaxParallel: 1, ExtraPrefetch: 8}, 0, 1),
		Entry("with maxParallel 4", &pgbackrestApi.WalBackupConfiguration{MaxParallel: 4}, 3, 4),
		Entry("with maxParallel 4 and extraPrefetch 12",
			&pgbackrestApi.WalBackupConfiguration{MaxParallel: 4, ExtraPrefetch: 12}, 15, 4),
	)

	It("prefetches nothing for a file that is not a regular WAL", func() {
		prefetch, err := walsToPrefetch("00000002.history",
			&pgbackrestApi.WalBackupConfiguration{MaxParallel: 4, ExtraPrefetch: 12}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(prefetch.WALs).To(BeEmpty())
	})
})

var _ = Describe("WAL prefetch during switchover", func() {
	var cluster *cnpgv1.Cluster
	var service WALServiceImplementation

	BeforeEach(func() {
		cluster = &cnpgv1.Cluster{}
		cluster.Status.Phase = cnpgv1.PhaseSwitchover
		cluster.Status.CurrentPrimary = "db-1"
		cluster.Status.TargetPrimary = "db-2"
		service = WALServiceImplementation{InstanceName: "db-2"}
	})

	It("defers prefetch only while the primary change is pending", func() {
		Expect(service.isSwitchoverTarget(cluster, false)).To(BeTrue())
		Expect(service.isSwitchoverTarget(cluster, true)).To(BeFalse())

		cluster.Status.CurrentPrimary = cluster.Status.TargetPrimary
		Expect(service.isSwitchoverTarget(cluster, false)).To(BeFalse())
	})

	DescribeTable("keeps eager prefetch",
		func(change func(*cnpgv1.Cluster)) {
			change(cluster)
			Expect(service.isSwitchoverTarget(cluster, false)).To(BeFalse())
		},
		Entry("for a different target", func(c *cnpgv1.Cluster) { c.Status.TargetPrimary = "db-3" }),
		Entry("during failover", func(c *cnpgv1.Cluster) { c.Status.Phase = cnpgv1.PhaseFailOver }),
		Entry("during recovery", func(c *cnpgv1.Cluster) { c.Status.CurrentPrimary = "" }),
		Entry("on a replica cluster", func(c *cnpgv1.Cluster) {
			c.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "upstream", Self: "downstream"}
		}),
	)

	It("preserves the partial WAL lookup for a controlled promotion", func() {
		const walName = "000000010000000000000010"
		p, err := walsToPrefetch(walName, nil, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.WALs).To(ConsistOf(walName + ".partial"))
	})

	Context("on the switchover target", func() {
		const (
			first  = "000000010000000000000010"
			second = "000000010000000000000011"
			third  = "000000010000000000000012"
		)
		var calls string
		var archive pgbackrestv1.Archive

		BeforeEach(func() {
			dir := GinkgoT().TempDir()
			calls = filepath.Join(dir, "calls")
			service.SpoolDirectory = GinkgoT().TempDir()
			archive.Spec.Configuration.Wal = &pgbackrestApi.WalBackupConfiguration{MaxParallel: 2}
			GinkgoT().Setenv("CALLS", calls)
			GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			const fake = `#!/bin/sh
while [ "$#" -gt 3 ]; do shift; done
echo "$2" >> "$CALLS"
case "$2" in
  *20) exit 1 ;;
  *30) exit 2 ;;
esac
echo "$2" > "$3"
`
			Expect(os.WriteFile(filepath.Join(dir, "pgbackrest"), []byte(fake), 0o755)).To(Succeed()) //nolint:gosec
		})

		restore := func(ctx SpecContext, name string) error {
			dest := filepath.Join(GinkgoT().TempDir(), "RECOVERYXLOG")
			return service.restoreFromPgbackrestArchive(ctx, cluster, &archive, "db", name, dest, false)
		}

		It("does not prefetch on repeated misses, errors or a successful history lookup", func(ctx SpecContext) {
			const missing = "000000010000000000000020"
			const failed = "000000010000000000000030"
			Expect(restore(ctx, missing)).To(MatchError(newWALNotFoundError()))
			Expect(restore(ctx, missing)).To(MatchError(newWALNotFoundError()))
			Expect(restore(ctx, failed)).To(HaveOccurred())
			Expect(restore(ctx, "00000002.history")).To(Succeed())
			Consistently(func() ([]byte, error) { return os.ReadFile(calls) }).
				WithTimeout(200 * time.Millisecond).
				Should(BeEquivalentTo(missing + "\n" + missing + "\n" + failed + "\n00000002.history\n"))
		})

		It("advances the window after both an archive hit and a spool hit", func(ctx SpecContext) {
			Expect(restore(ctx, first)).To(Succeed())
			Eventually(filepath.Join(service.SpoolDirectory, second)).Should(BeAnExistingFile())
			Expect(restore(ctx, second)).To(Succeed())
			Eventually(filepath.Join(service.SpoolDirectory, third)).Should(BeAnExistingFile())
			Expect(os.ReadFile(calls)).To(BeEquivalentTo(first + "\n" + second + "\n" + third + "\n"))
		})
	})
})
