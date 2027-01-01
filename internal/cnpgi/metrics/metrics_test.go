/*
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

package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	cnpgiMetrics "github.com/cloudnative-pg/cnpg-i/pkg/metrics"
	cnpgMachineryAPIV1 "github.com/cloudnative-pg/machinery/pkg/api"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/cnpgi/metadata"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type metricSampleKey struct {
	name   string
	labels string
}

func indexMetrics(collected []*cnpgiMetrics.CollectMetric) map[metricSampleKey]float64 {
	indexed := make(map[metricSampleKey]float64, len(collected))
	for _, m := range collected {
		key := metricSampleKey{
			name:   m.FqName,
			labels: seriesKey("", m.VariableLabels),
		}
		indexed[key] = m.Value
	}
	return indexed
}

func sampleKey(fqName string, labels ...string) metricSampleKey {
	return metricSampleKey{
		name:   fqName,
		labels: seriesKey("", labels),
	}
}

func mustParseCatalog(rawJSON string) *catalog.Catalog {
	GinkgoHelper()
	parsed, err := catalog.NewCatalogFromPgbackrestInfo(rawJSON)
	Expect(err).NotTo(HaveOccurred())
	return parsed
}

type prometheusCollectorFunc struct {
	describe func(chan<- *prometheus.Desc)
	collect  func(chan<- prometheus.Metric)
}

func (c prometheusCollectorFunc) Describe(ch chan<- *prometheus.Desc) {
	c.describe(ch)
}

func (c prometheusCollectorFunc) Collect(ch chan<- prometheus.Metric) {
	c.collect(ch)
}

// validateWithPrometheusRegistry mirrors CloudNativePG's sendPluginMetrics + Prometheus HTTP scrape:
// every CollectMetric must match a defined Metric descriptor, use its declared ValueType, have the
// exact VariableLabels arity, and gather without duplicate label sets. Returns gathered families by name.
func validateWithPrometheusRegistry(
	defs []*cnpgiMetrics.Metric,
	collected []*cnpgiMetrics.CollectMetric,
) map[string]*dto.MetricFamily {
	GinkgoHelper()

	descs := make(map[string]*prometheus.Desc, len(defs))
	typesByName := make(map[string]prometheus.ValueType, len(defs))
	for _, def := range defs {
		Expect(def.FqName).NotTo(BeEmpty())
		Expect(def.Help).NotTo(BeEmpty())
		Expect(def.ValueType.GetType()).To(Equal(cnpgiMetrics.MetricType_TYPE_GAUGE))
		Expect(descs).NotTo(HaveKey(def.FqName), "duplicate metric definition %s", def.FqName)
		descs[def.FqName] = prometheus.NewDesc(def.FqName, def.Help, def.VariableLabels, def.ConstLabels)
		typesByName[def.FqName] = prometheus.ValueType(def.ValueType.GetType())
	}

	reg := prometheus.NewPedanticRegistry()
	Expect(reg.Register(prometheusCollectorFunc{
		describe: func(ch chan<- *prometheus.Desc) {
			for _, desc := range descs {
				ch <- desc
			}
		},
		collect: func(ch chan<- prometheus.Metric) {
			for _, m := range collected {
				desc, ok := descs[m.FqName]
				Expect(ok).To(BeTrue(), "undefined metric %s", m.FqName)
				cm, err := prometheus.NewConstMetric(desc, typesByName[m.FqName], m.Value, m.VariableLabels...)
				Expect(err).NotTo(HaveOccurred(), "invalid metric %s (%v)", m.FqName, m.VariableLabels)
				ch <- cm
			}
		},
	})).To(Succeed())

	families, err := reg.Gather()
	Expect(err).NotTo(HaveOccurred())

	byName := make(map[string]*dto.MetricFamily, len(families))
	for _, fam := range families {
		byName[fam.GetName()] = fam
	}
	return byName
}

func findNamedGaugeSample(
	families map[string]*dto.MetricFamily,
	metricName string,
	expectedLabels map[string]string,
) (float64, bool) {
	fam, ok := families[metricName]
	if !ok {
		return 0, false
	}
	for _, sample := range fam.GetMetric() {
		pairs := sample.GetLabel()
		if len(pairs) != len(expectedLabels) {
			continue
		}
		matched := true
		for _, lp := range pairs {
			if val, exists := expectedLabels[lp.GetName()]; !exists || val != lp.GetValue() {
				matched = false
				break
			}
		}
		if matched {
			return sample.GetGauge().GetValue(), true
		}
	}
	return 0, false
}

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	Expect(corev1.AddToScheme(s)).To(Succeed())
	Expect(cnpgv1.AddToScheme(s)).To(Succeed())
	Expect(pgbackrestv1.AddToScheme(s)).To(Succeed())
	return s
}

func newTestCluster(name, namespace, archiveName, currentPrimary string) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "postgresql.cnpg.io/v1",
			Kind:       "Cluster",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: cnpgv1.ClusterSpec{
			Instances: 3,
			Plugins: []cnpgv1.PluginConfiguration{
				{
					Name:    metadata.PluginName,
					Enabled: ptr.To(true),
					Parameters: map[string]string{
						"pgbackrestObjectName": archiveName,
					},
				},
			},
		},
		Status: cnpgv1.ClusterStatus{
			CurrentPrimary: currentPrimary,
		},
	}
}

func newTestArchive(name, namespace string, metricsCfg *pgbackrestv1.MetricsConfiguration) *pgbackrestv1.Archive {
	return &pgbackrestv1.Archive{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: pgbackrestv1.ArchiveSpec{
			Configuration: pgbackrestApi.PgbackrestConfiguration{
				Repositories: []pgbackrestApi.PgbackrestRepository{
					{
						Bucket:          "backups",
						DestinationPath: "/",
					},
				},
			},
			Metrics: metricsCfg,
		},
	}
}

func mustMarshalCluster(cluster *cnpgv1.Cluster) []byte {
	GinkgoHelper()
	raw, err := json.Marshal(cluster)
	Expect(err).NotTo(HaveOccurred())
	return raw
}

const multiRepoInfoJSON = `[
  {
    "name": "app-cluster",
    "cipher": "none",
    "status": {
      "code": 0,
      "message": "ok",
      "lock": {
        "backup": {
          "held": true,
          "size": 1000,
          "size-cplt": 400,
          "repo": [
            {
              "key": 1,
              "size": 1000,
              "size-cplt": 400
            }
          ]
        },
        "restore": {
          "held": false
        }
      }
    },
    "db": [
      {
        "id": 1,
        "repo-key": 1,
        "system-id": 7123456789,
        "version": "16"
      },
      {
        "id": 1,
        "repo-key": 2,
        "system-id": 7123456789,
        "version": "16"
      }
    ],
    "repo": [
      {
        "key": 1,
        "cipher": "aes-256-cbc",
        "status": {
          "code": 0,
          "message": "ok"
        }
      },
      {
        "key": 2,
        "cipher": "none",
        "status": {
          "code": 0,
          "message": "ok"
        }
      }
    ],
    "archive": [
      {
        "database": { "id": 1, "repo-key": 1 },
        "id": "16-1",
        "min": "000000010000000000000001",
        "max": "00000001000000000000000F"
      },
      {
        "database": { "id": 1, "repo-key": 2 },
        "id": "16-1",
        "min": "",
        "max": ""
      }
    ],
    "backup": [
      {
        "label": "20260312-120000F",
        "type": "full",
        "prior": "",
        "reference": [],
        "timestamp": {
          "start": 1773316800,
          "stop": 1773316920
        },
        "database": { "id": 1, "repo-key": 1 },
        "archive": {
          "start": "000000010000000000000002",
          "stop": "000000010000000000000005"
        },
        "lsn": {
          "start": "0/2000028",
          "stop": "0/50000B8"
        },
        "annotation": {
          "cnpg-backup-name": "backup-full-1"
        },
        "backrest": {
          "format": 5,
          "version": "2.60.1"
        },
        "info": {
          "delta": 100000,
          "size": 100000,
          "repository": {
            "delta": 50000,
            "size": 50000
          }
        }
      },
      {
        "label": "20260312-120000F_20260312-130000D",
        "type": "diff",
        "prior": "20260312-120000F",
        "reference": ["20260312-120000F"],
        "timestamp": {
          "start": 1773320400,
          "stop": 1773320430
        },
        "database": { "id": 1, "repo-key": 1 },
        "archive": {
          "start": "000000010000000000000006",
          "stop": "000000010000000000000007"
        },
        "lsn": {
          "start": "",
          "stop": ""
        },
        "error": true,
        "annotation": {
          "cnpg-backup-name": "backup-diff-1",
          "extra": "val"
        },
        "backrest": {
          "format": 5,
          "version": "2.60.1"
        },
        "info": {
          "delta": 20000,
          "size": 110000,
          "repository": {
            "delta": 8000,
            "delta-map": 128,
            "size-map": 1024
          }
        }
      },
      {
        "label": "20260312-123000F",
        "type": "full",
        "prior": "",
        "reference": [],
        "timestamp": {
          "start": 1773318600,
          "stop": 1773318660
        },
        "database": { "id": 1, "repo-key": 2 },
        "archive": {
          "start": "000000010000000000000003",
          "stop": "000000010000000000000004"
        },
        "lsn": {
          "start": "0/3000000",
          "stop": "0/4000000"
        },
        "backrest": {
          "format": 5,
          "version": "2.60.1"
        },
        "info": {
          "delta": 105000,
          "size": 105000,
          "repository": {
            "delta": 52000,
            "size": 52000
          }
        }
      }
    ]
  }
]`

var _ = Describe("Snapshot Builder and pgbackrest_exporter v0.25.0 Parity", func() {
	It("builds valid Prometheus metrics covering multi-repo locks, backups, references, and live ages", func() {
		stanzas, err := catalog.ParseCatalogsFromPgbackrestInfo(multiRepoInfoJSON)
		Expect(err).NotTo(HaveOccurred())

		snap := buildSnapshot(2060001, "app-cluster", stanzas, true)

		t0 := time.Unix(1773320500, 0)
		rendered := snap.render(t0)

		defs := metricDefinitions()
		Expect(defs).To(HaveLen(36))
		families := validateWithPrometheusRegistry(defs, rendered)

		// Verify named Prometheus label/value mappings directly from gathered MetricFamilies
		// so same-arity label reordering would fail immediately.
		val, ok := findNamedGaugeSample(families, "pgbackrest_stanza_backup_repo_complete_bytes", map[string]string{
			"repo_key": "1",
			"stanza":   "app-cluster",
		})
		Expect(ok).To(BeTrue())
		Expect(val).To(Equal(400.0))

		val, ok = findNamedGaugeSample(families, "pgbackrest_stanza_backup_repo_complete_bytes", map[string]string{
			"repo_key": "2",
			"stanza":   "app-cluster",
		})
		Expect(ok).To(BeTrue())
		Expect(val).To(Equal(0.0))

		val, ok = findNamedGaugeSample(families, "pgbackrest_wal_archive_status", map[string]string{
			"database_id": "1",
			"pg_version":  "16",
			"repo_key":    "1",
			"stanza":      "app-cluster",
			"wal_max":     "",
			"wal_min":     "",
		})
		Expect(ok).To(BeTrue())
		Expect(val).To(Equal(1.0))

		val, ok = findNamedGaugeSample(families, "pgbackrest_backup_info", map[string]string{
			"backrest_ver": "2.60.1",
			"backup_name":  "20260312-120000F_20260312-130000D",
			"backup_type":  "diff",
			"block_incr":   "y",
			"database_id":  "1",
			"lsn_start":    "-",
			"lsn_stop":     "-",
			"pg_version":   "16",
			"prior":        "20260312-120000F",
			"repo_key":     "1",
			"stanza":       "app-cluster",
			"wal_start":    "000000010000000000000006",
			"wal_stop":     "000000010000000000000007",
		})
		Expect(ok).To(BeTrue())
		Expect(val).To(Equal(1.0))

		val, ok = findNamedGaugeSample(families, "pgbackrest_backup_last_references", map[string]string{
			"ref_backup":  "full",
			"backup_type": "diff",
			"block_incr":  "y",
			"stanza":      "app-cluster",
		})
		Expect(ok).To(BeTrue())
		Expect(val).To(Equal(1.0))

		idx := indexMetrics(rendered)

		// Version & exporter status
		Expect(idx[sampleKey("pgbackrest_version_info")]).To(Equal(2060001.0))
		Expect(idx[sampleKey("pgbackrest_exporter_status", "app-cluster")]).To(Equal(1.0))

		// Stanza & per-repo backup progress (repo 2 keeps stable zero series while repo 1 is active)
		Expect(idx[sampleKey("pgbackrest_stanza_status", "app-cluster")]).To(Equal(0.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_lock_status", "app-cluster")]).To(Equal(1.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_total_bytes", "app-cluster")]).To(Equal(1000.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_complete_bytes", "app-cluster")]).To(Equal(400.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_repo_total_bytes", "1", "app-cluster")]).To(Equal(1000.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_repo_complete_bytes", "1", "app-cluster")]).To(Equal(400.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_repo_total_bytes", "2", "app-cluster")]).To(Equal(0.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_repo_complete_bytes", "2", "app-cluster")]).To(Equal(0.0))

		// Repo statuses
		Expect(idx[sampleKey("pgbackrest_repo_status", "aes-256-cbc", "1", "app-cluster")]).To(Equal(0.0))
		Expect(idx[sampleKey("pgbackrest_repo_status", "none", "2", "app-cluster")]).To(Equal(0.0))

		// WAL status uses empty wal_max/wal_min labels by default to prevent series churn
		Expect(idx[sampleKey("pgbackrest_wal_archive_status", "1", "16", "1", "app-cluster", "", "")]).To(Equal(1.0))
		Expect(idx[sampleKey("pgbackrest_wal_archive_status", "1", "16", "2", "app-cluster", "", "")]).To(Equal(0.0))

		// Block-incremental diff backup with empty LSNs formatted as "-"
		Expect(idx[sampleKey(
			"pgbackrest_backup_info",
			"2.60.1", "20260312-120000F_20260312-130000D", "diff", "y", "1",
			"-", "-", "16", "20260312-120000F", "1", "app-cluster",
			"000000010000000000000006", "000000010000000000000007",
		)]).To(Equal(1.0))
		Expect(idx[sampleKey(
			"pgbackrest_backup_duration_seconds",
			"20260312-120000F_20260312-130000D", "diff", "y", "1", "1", "app-cluster",
			"2026-03-12 13:00:00", "2026-03-12 13:00:30",
		)]).To(Equal(30.0))
		Expect(idx[sampleKey(
			"pgbackrest_backup_repo_size_map_bytes",
			"20260312-120000F_20260312-130000D", "diff", "y", "1", "1", "app-cluster",
		)]).To(Equal(1024.0))
		Expect(idx[sampleKey(
			"pgbackrest_backup_error_status",
			"20260312-120000F_20260312-130000D", "diff", "y", "1", "1", "app-cluster",
		)]).To(Equal(1.0))
		Expect(idx[sampleKey(
			"pgbackrest_backup_annotations",
			"20260312-120000F_20260312-130000D", "diff", "y", "1", "1", "app-cluster",
		)]).To(Equal(2.0))

		// Global last backups:
		// - latest full is repo2's 20260312-123000F (stop 1773318660, duration 60s, block_incr="n")
		// - latest diff and incr inherit repo1's 20260312-130000D (stop 1773320430, duration 30s, block_incr="y")
		Expect(idx[sampleKey("pgbackrest_backup_last_duration_seconds", "full", "n", "app-cluster")]).To(Equal(60.0))
		Expect(idx[sampleKey("pgbackrest_backup_last_duration_seconds", "diff", "y", "app-cluster")]).To(Equal(30.0))
		Expect(idx[sampleKey("pgbackrest_backup_last_duration_seconds", "incr", "y", "app-cluster")]).To(Equal(30.0))
		Expect(idx[sampleKey("pgbackrest_backup_since_last_completion_seconds", "full", "n", "app-cluster")]).
			To(Equal(1840.0))
		Expect(idx[sampleKey("pgbackrest_backup_since_last_completion_seconds", "diff", "y", "app-cluster")]).
			To(Equal(70.0))
		Expect(idx[sampleKey("pgbackrest_backup_since_last_completion_seconds", "incr", "y", "app-cluster")]).
			To(Equal(70.0))

		// Last backup references
		Expect(idx[sampleKey("pgbackrest_backup_last_references", "full", "diff", "y", "app-cluster")]).To(Equal(1.0))
		Expect(idx[sampleKey("pgbackrest_backup_last_references", "diff", "diff", "y", "app-cluster")]).To(Equal(0.0))
		Expect(idx[sampleKey("pgbackrest_backup_last_references", "incr", "diff", "y", "app-cluster")]).To(Equal(0.0))

		// Per-repository last backup metrics:
		// - repo 1 has full (stop 1773316920, dur 120s) and diff/incr (stop 1773320430, dur 30s)
		// - repo 2 has only full (stop 1773318660, dur 60s), so full/diff/incr all take that full backup
		Expect(idx[sampleKey("pgbackrest_backup_repo_last_duration_seconds", "full", "n", "1", "app-cluster")]).
			To(Equal(120.0))
		Expect(idx[sampleKey("pgbackrest_backup_repo_last_duration_seconds", "diff", "y", "1", "app-cluster")]).
			To(Equal(30.0))
		Expect(idx[sampleKey("pgbackrest_backup_repo_since_last_completion_seconds", "full", "n", "2", "app-cluster")]).
			To(Equal(1840.0))
		Expect(idx[sampleKey("pgbackrest_backup_repo_since_last_completion_seconds", "incr", "n", "2", "app-cluster")]).
			To(Equal(1840.0))

		// Advancing scrape clock updates completion age metrics without re-parsing JSON
		idxLater := indexMetrics(snap.render(t0.Add(15 * time.Second)))
		Expect(idxLater[sampleKey("pgbackrest_backup_since_last_completion_seconds", "diff", "y", "app-cluster")]).
			To(Equal(85.0))
		Expect(idxLater[sampleKey("pgbackrest_backup_repo_since_last_completion_seconds", "full", "n", "2", "app-cluster")]).
			To(Equal(1855.0))
	})

	It("falls back to repo_key=0 when repo list is omitted and skips zero-timestamp or full-less last metrics", func() {
		const legacyJSON = `[{
			"name": "legacy-stanza",
			"cipher": "none",
			"status": {"code": 2, "message": "no valid backups", "lock": {"backup": {"held": false}, "restore": {"held": false}}},
			"db": [],
			"archive": [],
			"backup": [
				{
					"label": "20260312-000000F",
					"type": "full",
					"timestamp": {"start": 0, "stop": 0},
					"database": {"id": 1, "repo-key": 1},
					"archive": {"start": "000000010000000000000001", "stop": "000000010000000000000001"},
					"lsn": {"start": "0/1000000", "stop": "0/1000000"},
					"backrest": {"format": 5, "version": "2.30"},
					"info": {"delta": 100, "size": 100, "repository": {"delta": 50, "size": 50}}
				},
				{
					"label": "20260312-130000D",
					"type": "diff",
					"timestamp": {"start": 1773320400, "stop": 1773320430},
					"database": {"id": 1, "repo-key": 1},
					"archive": {"start": "000000010000000000000001", "stop": "000000010000000000000001"},
					"lsn": {"start": "0/1000000", "stop": "0/1000000"},
					"backrest": {"format": 5, "version": "2.30"},
					"info": {"delta": 100, "size": 100, "repository": {"delta": 50, "size": 50}}
				}
			]
		}]`

		stanzas, err := catalog.ParseCatalogsFromPgbackrestInfo(legacyJSON)
		Expect(err).NotTo(HaveOccurred())

		rendered := buildSnapshot(2030000, "legacy-stanza", stanzas, true).render(time.Unix(1773320500, 0))
		validateWithPrometheusRegistry(metricDefinitions(), rendered)

		idx := indexMetrics(rendered)
		Expect(idx[sampleKey("pgbackrest_repo_status", "none", "0", "legacy-stanza")]).To(Equal(0.0))
		Expect(idx[sampleKey("pgbackrest_stanza_backup_repo_total_bytes", "0", "legacy-stanza")]).To(Equal(0.0))
		// Zero-timestamp backup is skipped in per-backup metrics as well as last-backup summaries.
		Expect(idx).NotTo(HaveKey(
			sampleKey("pgbackrest_backup_size_bytes", "20260312-000000F", "full", "n", "1", "1", "legacy-stanza"),
		))
		Expect(idx).NotTo(HaveKey(sampleKey("pgbackrest_backup_last_duration_seconds", "diff", "n", "legacy-stanza")))
		Expect(idx).NotTo(HaveKey(
			sampleKey("pgbackrest_backup_repo_last_duration_seconds", "diff", "n", "1", "legacy-stanza"),
		))
	})
})

var _ = Describe("Metrics Service, Primary-Only Short-Circuit, and Failover", func() {
	var (
		scheme    *runtime.Scheme
		k8sClient client.WithWatch
		cluster   *cnpgv1.Cluster
		archive   *pgbackrestv1.Archive
	)

	BeforeEach(func() {
		scheme = newTestScheme()
		cluster = newTestCluster("pg-cluster", "default", "minio-archive", "pg-cluster-1")
		archive = newTestArchive("minio-archive", "default", nil)
		k8sClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(cluster, archive).
			Build()
	})

	It("exposes CNPG-I capabilities and metric definitions", func(ctx SpecContext) {
		svc := NewServiceImplementation(NewCollector(k8sClient, "pg-cluster-1"))

		capRes, err := svc.GetCapabilities(ctx, &cnpgiMetrics.MetricsCapabilitiesRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(capRes.Capabilities).To(HaveLen(1))
		Expect(capRes.Capabilities[0].GetRpc().GetType()).To(Equal(cnpgiMetrics.MetricsCapability_RPC_TYPE_METRICS))

		defRes, err := svc.Define(ctx, &cnpgiMetrics.DefineMetricsRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(defRes.Metrics).To(HaveLen(36))
	})

	It("parses numeric pgBackRest version output via queryPgBackRestVersion", func(ctx SpecContext) {
		binDir := GinkgoT().TempDir()
		scriptPath := filepath.Join(binDir, "pgbackrest")
		Expect(os.WriteFile(
			scriptPath,
			[]byte("#!/bin/sh\nif [ \"$1\" = \"version\" ] && [ \"$2\" = \"--output\" ] && [ \"$3\" = \"num\" ]; then\n  echo \"2060001\"\n  exit 0\nfi\nexit 1\n"),
			0o755, //nolint:gosec
		)).To(Succeed())
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		ver, err := queryPgBackRestVersion(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ver).To(Equal(2060001.0))
	})

	It("short-circuits on standby pods without calling pgbackrest", func(ctx SpecContext) {
		var infoCalls atomic.Int32
		standbyCollector := NewCollector(k8sClient, "pg-cluster-2")
		standbyCollector.catalogQuery = func(
			context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
		) (*catalog.Catalog, error) {
			infoCalls.Add(1)
			return mustParseCatalog(multiRepoInfoJSON), nil
		}

		runnable := &Runnable{
			Client:         k8sClient,
			ClusterKey:     types.NamespacedName{Namespace: "default", Name: "pg-cluster"},
			CurrentPodName: "pg-cluster-2",
			Collector:      standbyCollector,
			DisableJitter:  true,
		}

		period, err := runnable.cycle(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(period).To(Equal(DefaultConfigRecheckInterval))
		Expect(infoCalls.Load()).To(Equal(int32(0)))

		collected, err := standbyCollector.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(collected).To(BeEmpty())
		Expect(standbyCollector.TriggerCh()).NotTo(Receive())
	})

	It("switches metrics emission from demoted primary to promoted standby on failover", func(ctx SpecContext) {
		var pod1InfoCalls, pod2InfoCalls atomic.Int32

		pod1Collector := NewCollector(k8sClient, "pg-cluster-1")
		pod1Collector.versionQuery = func(context.Context) (float64, error) { return 2060001, nil }
		pod1Collector.catalogQuery = func(
			context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
		) (*catalog.Catalog, error) {
			pod1InfoCalls.Add(1)
			return mustParseCatalog(multiRepoInfoJSON), nil
		}

		pod2Collector := NewCollector(k8sClient, "pg-cluster-2")
		pod2Collector.versionQuery = func(context.Context) (float64, error) { return 2060001, nil }
		pod2Collector.catalogQuery = func(
			context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
		) (*catalog.Catalog, error) {
			pod2InfoCalls.Add(1)
			return mustParseCatalog(multiRepoInfoJSON), nil
		}

		// Initial state: pg-cluster-1 is primary, pg-cluster-2 is standby.
		pod1Runnable := &Runnable{
			Client:         k8sClient,
			ClusterKey:     types.NamespacedName{Namespace: "default", Name: "pg-cluster"},
			CurrentPodName: "pg-cluster-1",
			Collector:      pod1Collector,
			DisableJitter:  true,
		}
		_, err := pod1Runnable.cycle(ctx)
		Expect(err).NotTo(HaveOccurred())

		pod1Metrics, err := pod1Collector.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(pod1Metrics).NotTo(BeEmpty())

		// Start pg-cluster-2's background runnable while it is still a standby.
		runCtx, cancelRun := context.WithCancel(ctx)
		defer cancelRun()

		pod2Runnable := &Runnable{
			Client:         k8sClient,
			ClusterKey:     types.NamespacedName{Namespace: "default", Name: "pg-cluster"},
			CurrentPodName: "pg-cluster-2",
			Collector:      pod2Collector,
			DisableJitter:  true,
		}
		doneCh := make(chan error, 1)
		go func() {
			doneCh <- pod2Runnable.Start(runCtx)
		}()

		Consistently(pod2InfoCalls.Load, 100*time.Millisecond, 20*time.Millisecond).Should(Equal(int32(0)))

		// Simulate failover to pg-cluster-2.
		cluster.Status.CurrentPrimary = "pg-cluster-2"
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())

		// Demoted old primary immediately stops emitting metrics on the very next scrape.
		demotedMetrics, err := pod1Collector.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(demotedMetrics).To(BeEmpty())

		// Scraping the newly promoted primary wakes its background runnable immediately via TriggerCh
		// without waiting for the 60s collection interval.
		_, err = pod2Collector.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())

		Eventually(func(g Gomega) {
			promotedMetrics, collectErr := pod2Collector.Collect(ctx, mustMarshalCluster(cluster))
			g.Expect(collectErr).NotTo(HaveOccurred())
			g.Expect(promotedMetrics).NotTo(BeEmpty())
			idx := indexMetrics(promotedMetrics)
			g.Expect(idx[sampleKey("pgbackrest_exporter_status", "pg-cluster")]).To(Equal(1.0))
		}, 2*time.Second, 25*time.Millisecond).Should(Succeed())

		Expect(pod2InfoCalls.Load()).To(Equal(int32(1)))

		cancelRun()
		Eventually(doneCh).Should(Receive(BeNil()))
	})

	It("reports pgbackrest_exporter_status=0 without failing scrapes when pgbackrest info fails", func(ctx SpecContext) {
		var versionCalls atomic.Int32
		col := NewCollector(k8sClient, "pg-cluster-1")
		col.versionQuery = func(context.Context) (float64, error) {
			versionCalls.Add(1)
			return 2060001, nil
		}
		col.catalogQuery = func(
			context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
		) (*catalog.Catalog, error) {
			return nil, errors.New("S3 connection refused")
		}

		target := metricsTarget{namespace: "default", archiveName: "minio-archive", stanza: "pg-cluster"}
		gen := col.ActivateTarget(target)
		col.Refresh(ctx, gen, target, archive)
		col.Refresh(ctx, gen, target, archive)

		// Version binary is static and cached after the first successful lookup.
		Expect(versionCalls.Load()).To(Equal(int32(1)))

		collected, err := col.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		validateWithPrometheusRegistry(metricDefinitions(), collected)

		idx := indexMetrics(collected)
		Expect(idx).To(HaveLen(2))
		Expect(idx[sampleKey("pgbackrest_version_info")]).To(Equal(2060001.0))
		Expect(idx[sampleKey("pgbackrest_exporter_status", "pg-cluster")]).To(Equal(0.0))
	})

	It("fences stale in-flight refreshes across demote and re-promote transitions", func(ctx SpecContext) {
		startedCh := make(chan context.Context, 1)
		releaseCh := make(chan struct{})

		col := NewCollector(k8sClient, "pg-cluster-1")
		col.versionQuery = func(context.Context) (float64, error) { return 2060001, nil }
		col.catalogQuery = func(
			callCtx context.Context, _ *pgbackrestApi.PgbackrestConfiguration, _ string, _ []string,
		) (*catalog.Catalog, error) {
			startedCh <- callCtx
			<-releaseCh
			// Deliberately ignore context cancellation and return a valid catalog to prove generation fencing
			// still drops stale results even if the subprocess finished right before SIGKILL landed.
			return mustParseCatalog(multiRepoInfoJSON), nil
		}

		target := metricsTarget{namespace: "default", archiveName: "minio-archive", stanza: "pg-cluster"}
		gen1 := col.ActivateTarget(target)

		refreshDone := make(chan struct{})
		go func() {
			defer close(refreshDone)
			col.Refresh(ctx, gen1, target, archive)
		}()

		var inFlightCtx context.Context
		Eventually(startedCh).Should(Receive(&inFlightCtx))

		// Pod is demoted and then re-promoted while gen1's Refresh is still running.
		col.Deactivate()
		Expect(inFlightCtx.Err()).To(MatchError(context.Canceled))

		gen2 := col.ActivateTarget(target)
		Expect(gen2).To(BeNumerically(">", gen1))

		// Let gen1's slow Refresh finish; its result must be discarded.
		close(releaseCh)
		Eventually(refreshDone).Should(BeClosed())

		collected, err := col.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(collected).To(BeEmpty())
	})

	It("applies live Archive interval reductions and disablement on a running loop without waiting the old interval", func(ctx SpecContext) {
		var infoCalls atomic.Int32
		nowUnix := atomic.Int64{}
		nowUnix.Store(1773320500)

		// Start with a 1-hour interval on the Archive.
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: "minio-archive"}, archive)).To(Succeed())
		archive.Spec.Metrics = &pgbackrestv1.MetricsConfiguration{
			Enabled:            ptr.To(true),
			CollectionInterval: ptr.To(int32(3600)),
		}
		Expect(k8sClient.Update(ctx, archive)).To(Succeed())

		col := NewCollector(k8sClient, "pg-cluster-1")
		col.versionQuery = func(context.Context) (float64, error) { return 2060001, nil }
		col.catalogQuery = func(
			context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
		) (*catalog.Catalog, error) {
			infoCalls.Add(1)
			return mustParseCatalog(multiRepoInfoJSON), nil
		}

		runCtx, cancelRun := context.WithCancel(ctx)
		defer cancelRun()

		runnable := &Runnable{
			Client:                k8sClient,
			ClusterKey:            types.NamespacedName{Namespace: "default", Name: "pg-cluster"},
			CurrentPodName:        "pg-cluster-1",
			Collector:             col,
			ConfigRecheckInterval: 25 * time.Millisecond,
			DisableJitter:         true,
			Now:                   func() time.Time { return time.Unix(nowUnix.Load(), 0) },
		}

		doneCh := make(chan error, 1)
		go func() {
			doneCh <- runnable.Start(runCtx)
		}()

		Eventually(infoCalls.Load, 2*time.Second, 15*time.Millisecond).Should(Equal(int32(1)))
		Consistently(infoCalls.Load, 80*time.Millisecond, 20*time.Millisecond).Should(Equal(int32(1)))

		// Advance simulated clock by 20s and lower interval from 3600s -> 15s on live Archive.
		nowUnix.Add(20)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: "minio-archive"}, archive)).To(Succeed())
		archive.Spec.Metrics.CollectionInterval = ptr.To(int32(15))
		Expect(k8sClient.Update(ctx, archive)).To(Succeed())

		Eventually(infoCalls.Load, 2*time.Second, 15*time.Millisecond).Should(Equal(int32(2)))

		// Live opt-out (enabled -> false) clears cached metrics within ConfigRecheckInterval.
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: "minio-archive"}, archive)).To(Succeed())
		archive.Spec.Metrics.Enabled = ptr.To(false)
		Expect(k8sClient.Update(ctx, archive)).To(Succeed())

		Eventually(func(g Gomega) {
			collected, collectErr := col.Collect(ctx, mustMarshalCluster(cluster))
			g.Expect(collectErr).NotTo(HaveOccurred())
			g.Expect(collected).To(BeEmpty())
		}, 2*time.Second, 15*time.Millisecond).Should(Succeed())

		cancelRun()
		Eventually(doneCh).Should(Receive(BeNil()))
	})

	It("downgrades exporter_status to 0 when Cluster GET fails at a scheduled refresh boundary", func(ctx SpecContext) {
		currentTime := time.Unix(1773320500, 0)
		col := NewCollector(k8sClient, "pg-cluster-1")
		col.versionQuery = func(context.Context) (float64, error) { return 2060001, nil }
		col.catalogQuery = func(
			context.Context, *pgbackrestApi.PgbackrestConfiguration, string, []string,
		) (*catalog.Catalog, error) {
			return mustParseCatalog(multiRepoInfoJSON), nil
		}

		runnable := &Runnable{
			Client:         k8sClient,
			ClusterKey:     types.NamespacedName{Namespace: "default", Name: "pg-cluster"},
			CurrentPodName: "pg-cluster-1",
			Collector:      col,
			DisableJitter:  true,
			Now:            func() time.Time { return currentTime },
		}

		_, err := runnable.cycle(ctx)
		Expect(err).NotTo(HaveOccurred())

		collected, err := col.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(indexMetrics(collected)[sampleKey("pgbackrest_exporter_status", "pg-cluster")]).To(Equal(1.0))

		// Delete Cluster to simulate API failure once the 60s refresh window has elapsed.
		deletedSnapshot := cluster.DeepCopy()
		Expect(k8sClient.Delete(ctx, cluster)).To(Succeed())
		currentTime = currentTime.Add(61 * time.Second)

		_, err = runnable.cycle(ctx)
		Expect(err).To(HaveOccurred())

		collected, err = col.Collect(ctx, mustMarshalCluster(deletedSnapshot))
		Expect(err).NotTo(HaveOccurred())
		idx := indexMetrics(collected)
		Expect(idx[sampleKey("pgbackrest_exporter_status", "pg-cluster")]).To(Equal(0.0))
		Expect(idx).To(HaveLen(2))
	})

	It("handles missing credentials Secrets, command timeouts, destination switches, and malformed JSON safely", func(ctx SpecContext) {
		// 1. Malformed cluster JSON in Collect returns empty result rather than failing the pod scrape.
		col := NewCollector(k8sClient, "pg-cluster-1")
		col.versionQuery = func(context.Context) (float64, error) { return 2060001, nil }

		badMetrics, err := col.Collect(ctx, []byte("{not-valid-json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(badMetrics).To(BeEmpty())

		// 2. Missing S3 credentials Secret records pgbackrest_exporter_status=0.
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: "minio-archive"}, archive)).To(Succeed())
		archive.Spec.Configuration.Repositories[0].AWS = &pgbackrestApi.S3Credentials{
			AccessKeyIDReference: &cnpgMachineryAPIV1.SecretKeySelector{
				LocalObjectReference: cnpgMachineryAPIV1.LocalObjectReference{Name: "missing-secret"},
				Key:                  "ACCESS_KEY_ID",
			},
		}
		Expect(k8sClient.Update(ctx, archive)).To(Succeed())

		runnable := &Runnable{
			Client:         k8sClient,
			ClusterKey:     types.NamespacedName{Namespace: "default", Name: "pg-cluster"},
			CurrentPodName: "pg-cluster-1",
			Collector:      col,
			CommandTimeout: 40 * time.Millisecond,
			DisableJitter:  true,
		}
		_, err = runnable.cycle(ctx)
		Expect(err).NotTo(HaveOccurred())

		collected, err := col.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(indexMetrics(collected)[sampleKey("pgbackrest_exporter_status", "pg-cluster")]).To(Equal(0.0))

		// 3. CommandTimeout cancels a hung catalogQuery and records pgbackrest_exporter_status=0.
		archive.Spec.Configuration.Repositories[0].AWS = nil
		Expect(k8sClient.Update(ctx, archive)).To(Succeed())

		col.catalogQuery = func(
			callCtx context.Context, _ *pgbackrestApi.PgbackrestConfiguration, _ string, _ []string,
		) (*catalog.Catalog, error) {
			<-callCtx.Done()
			return nil, callCtx.Err()
		}
		runnable.lastRefreshAt = time.Time{}
		_, err = runnable.cycle(ctx)
		Expect(err).NotTo(HaveOccurred())

		collected, err = col.Collect(ctx, mustMarshalCluster(cluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(indexMetrics(collected)[sampleKey("pgbackrest_exporter_status", "pg-cluster")]).To(Equal(0.0))

		// 4. Switching pgbackrestObjectName on the scraped Cluster immediately hides the old destination's snapshot.
		switchedCluster := cluster.DeepCopy()
		switchedCluster.Spec.Plugins[0].Parameters["pgbackrestObjectName"] = "other-archive"
		switchedMetrics, err := col.Collect(ctx, mustMarshalCluster(switchedCluster))
		Expect(err).NotTo(HaveOccurred())
		Expect(switchedMetrics).To(BeEmpty())
	})
})