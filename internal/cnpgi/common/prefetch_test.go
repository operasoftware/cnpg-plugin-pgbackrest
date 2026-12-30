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
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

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

var _ = Describe("prefetchForRestore", func() {
	const walName = "000000010000000000000010"
	var cluster *cnpgv1.Cluster
	var configuration *pgbackrestApi.WalBackupConfiguration
	var service WALServiceImplementation

	BeforeEach(func() {
		cluster = &cnpgv1.Cluster{}
		cluster.Status.Phase = cnpgv1.PhaseSwitchover
		cluster.Status.CurrentPrimary = "db-1"
		cluster.Status.TargetPrimary = "db-2"
		service = WALServiceImplementation{InstanceName: "db-2"}
		configuration = &pgbackrestApi.WalBackupConfiguration{MaxParallel: 32, ExtraPrefetch: 4}
	})

	It("disables lookahead only while this instance is the switchover target", func() {
		p, err := service.prefetchForRestore(cluster, walName, configuration, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.WALs).To(BeEmpty())
		Expect(p.Parallel).To(Equal(1))

		cluster.Status.CurrentPrimary = cluster.Status.TargetPrimary
		p, err = service.prefetchForRestore(cluster, walName, configuration, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.WALs).To(HaveLen(35))
		Expect(p.Parallel).To(Equal(32))
	})

	DescribeTable("preserves the configured window",
		func(change func(*cnpgv1.Cluster)) {
			change(cluster)
			p, err := service.prefetchForRestore(cluster, walName, configuration, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.WALs).To(HaveLen(35))
		},
		Entry("for a different target", func(c *cnpgv1.Cluster) { c.Status.TargetPrimary = "db-3" }),
		Entry("during failover", func(c *cnpgv1.Cluster) { c.Status.Phase = cnpgv1.PhaseFailOver }),
		Entry("during recovery", func(c *cnpgv1.Cluster) { c.Status.CurrentPrimary = "" }),
		Entry("on a replica cluster", func(c *cnpgv1.Cluster) {
			c.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "upstream", Self: "downstream"}
		}),
	)

	It("preserves lookahead and partial WAL handling for a controlled promotion", func() {
		p, err := service.prefetchForRestore(cluster, walName, configuration, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.WALs).To(HaveLen(35))

		p, err = service.prefetchForRestore(cluster, walName, nil, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.WALs).To(ConsistOf(walName + ".partial"))
	})
})
