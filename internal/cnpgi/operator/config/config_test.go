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

package config

import (
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"k8s.io/utils/ptr"

	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PluginConfiguration", func() {
	DescribeTable("Validate",
		func(configuration PluginConfiguration, valid bool) {
			err := configuration.Validate()
			if valid {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(HaveOccurred())
			}
		},
		Entry("archive only", PluginConfiguration{PgbackrestObjectName: "archive"}, true),
		Entry("recovery only", PluginConfiguration{RecoveryPgbackrestObjectName: "recovery"}, true),
		Entry("replica source only", PluginConfiguration{ReplicaSourcePgbackrestObjectName: "source"}, true),
		Entry("nothing referenced", PluginConfiguration{}, false),
	)

	It("accepts a replica-source-only cluster", func() {
		cluster := &cnpgv1.Cluster{
			Spec: cnpgv1.ClusterSpec{
				ReplicaCluster: &cnpgv1.ReplicaClusterConfiguration{
					Source:  "origin",
					Enabled: ptr.To(true),
				},
				ExternalClusters: []cnpgv1.ExternalCluster{
					{
						Name: "origin",
						PluginConfiguration: &cnpgv1.PluginConfiguration{
							Name:       metadata.PluginName,
							Parameters: map[string]string{"pgbackrestObjectName": "origin-archive"},
						},
					},
				},
			},
		}

		configuration := NewFromCluster(cluster)
		Expect(configuration.ReplicaSourcePgbackrestObjectName).To(Equal("origin-archive"))
		Expect(configuration.Validate()).To(Succeed())
	})

	Describe("SidecarImage", func() {
		pluginWith := func(params map[string]string) *cnpgv1.PluginConfiguration {
			return &cnpgv1.PluginConfiguration{Name: metadata.PluginName, Parameters: params}
		}
		clusterWith := func(own, recovery, replica map[string]string) *cnpgv1.Cluster {
			cluster := &cnpgv1.Cluster{
				Spec: cnpgv1.ClusterSpec{
					Bootstrap: &cnpgv1.BootstrapConfiguration{
						Recovery: &cnpgv1.BootstrapRecovery{Source: "recovery-origin"},
					},
					ReplicaCluster: &cnpgv1.ReplicaClusterConfiguration{
						Source:  "replica-origin",
						Enabled: ptr.To(true),
					},
					ExternalClusters: []cnpgv1.ExternalCluster{
						{Name: "recovery-origin", PluginConfiguration: pluginWith(recovery)},
						{Name: "replica-origin", PluginConfiguration: pluginWith(replica)},
					},
				},
			}
			if own != nil {
				cluster.Spec.Plugins = []cnpgv1.PluginConfiguration{*pluginWith(own)}
			}
			return cluster
		}

		It("is empty when the parameter is not set anywhere", func() {
			cluster := clusterWith(
				map[string]string{"pgbackrestObjectName": "own"},
				map[string]string{"pgbackrestObjectName": "recovery"},
				map[string]string{"pgbackrestObjectName": "replica"},
			)
			Expect(NewFromCluster(cluster).SidecarImage).To(BeEmpty())
		})

		It("reads the parameter from the cluster plugin", func() {
			cluster := clusterWith(
				map[string]string{"sidecarImage": "own:1"},
				map[string]string{"sidecarImage": "recovery:1"},
				map[string]string{"sidecarImage": "replica:1"},
			)
			Expect(NewFromCluster(cluster).SidecarImage).To(Equal("own:1"))
		})

		It("reads the parameter from the plugin entry with enabled: false", func() {
			cluster := clusterWith(map[string]string{"sidecarImage": "own:1"}, nil, nil)
			cluster.Spec.Plugins[0].Enabled = ptr.To(false)
			Expect(NewFromCluster(cluster).SidecarImage).To(Equal("own:1"))
		})

		It("falls back to the recovery source, then to the replica source", func() {
			cluster := clusterWith(
				map[string]string{"pgbackrestObjectName": "own"},
				map[string]string{"sidecarImage": "recovery:1"},
				map[string]string{"sidecarImage": "replica:1"},
			)
			Expect(NewFromCluster(cluster).SidecarImage).To(Equal("recovery:1"))

			cluster = clusterWith(nil, nil, map[string]string{"sidecarImage": "replica:1"})
			Expect(NewFromCluster(cluster).SidecarImage).To(Equal("replica:1"))
		})

		It("ignores sources that belong to another plugin", func() {
			cluster := clusterWith(nil, nil, map[string]string{"sidecarImage": "replica:1"})
			cluster.Spec.ExternalClusters[1].PluginConfiguration.Name = "other.plugin"
			Expect(NewFromCluster(cluster).SidecarImage).To(BeEmpty())
		})
	})
})
