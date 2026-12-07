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

package specs

import (
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"
)

var _ = Describe("BuildRole", func() {
	archive := func(name string) pgbackrestv1.Archive {
		return pgbackrestv1.Archive{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}}
	}

	cluster := func(own string) *cnpgv1.Cluster {
		parameters := map[string]string{}
		if own != "" {
			parameters["pgbackrestObjectName"] = own
		}
		return &cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cluster-example"},
			Spec: cnpgv1.ClusterSpec{
				Plugins: []cnpgv1.PluginConfiguration{
					{Name: metadata.PluginName, Parameters: parameters},
				},
				Bootstrap: &cnpgv1.BootstrapConfiguration{
					Recovery: &cnpgv1.BootstrapRecovery{Source: "origin"},
				},
				ReplicaCluster: &cnpgv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "origin"},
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
	}

	rulesFor := func(role *rbacv1.Role, resource string) []rbacv1.PolicyRule {
		var found []rbacv1.PolicyRule
		for _, rule := range role.Rules {
			for _, r := range rule.Resources {
				if r == resource {
					found = append(found, rule)
				}
			}
		}
		return found
	}

	It("lets the sidecar write the status of its own Archive only", func() {
		role := BuildRole(cluster("own-archive"), []pgbackrestv1.Archive{
			archive("own-archive"), archive("origin-archive"),
		})

		statusRules := rulesFor(role, "archives/status")
		Expect(statusRules).To(HaveLen(1))
		Expect(statusRules[0].APIGroups).To(ConsistOf("pgbackrest.cnpg.opera.com"))
		Expect(statusRules[0].Verbs).To(ConsistOf("update"))
		Expect(statusRules[0].ResourceNames).To(Equal([]string{"own-archive"}))
	})

	It("still lets the sidecar read every referenced Archive", func() {
		role := BuildRole(cluster("own-archive"), []pgbackrestv1.Archive{
			archive("own-archive"), archive("origin-archive"),
		})

		readRules := rulesFor(role, "archives")
		Expect(readRules).To(HaveLen(1))
		Expect(readRules[0].Verbs).To(ConsistOf("get", "watch", "list"))
		Expect(readRules[0].ResourceNames).To(Equal([]string{"origin-archive", "own-archive"}))
	})

	It("adds no write rule when the plugin entry of the cluster is disabled", func() {
		disabled := cluster("own-archive")
		disabled.Spec.Plugins[0].Enabled = ptr.To(false)

		role := BuildRole(disabled, []pgbackrestv1.Archive{archive("own-archive"), archive("origin-archive")})

		Expect(rulesFor(role, "archives/status")).To(BeEmpty())
	})

	It("adds no write rule when the cluster has no Archive of its own", func() {
		role := BuildRole(cluster(""), []pgbackrestv1.Archive{archive("origin-archive")})

		Expect(rulesFor(role, "archives/status")).To(BeEmpty())
	})
})
