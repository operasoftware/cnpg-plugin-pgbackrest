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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	pgbackrestv1 "github.com/operasoftware/cnpg-plugin-pgbackrest/api/v1"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
)

var _ = Describe("mergeRecoveryWindow", func() {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	t0, t1, t2 := base, base.Add(time.Minute), base.Add(2*time.Minute)
	f0, f1, f2 := base.Add(-48*time.Hour), base.Add(-24*time.Hour), base.Add(-12*time.Hour)
	l1, l2 := base.Add(-6*time.Hour), base.Add(-3*time.Hour)

	mt := func(t time.Time) *metav1.Time {
		v := metav1.NewTime(t)
		return &v
	}
	tp := func(t time.Time) *time.Time { return &t }

	// viaJSON mimics a value that went through the API server.
	viaJSON := func(w pgbackrestv1.RecoveryWindow) pgbackrestv1.RecoveryWindow {
		raw, err := json.Marshal(w)
		Expect(err).ToNot(HaveOccurred())
		var out pgbackrestv1.RecoveryWindow
		Expect(json.Unmarshal(raw, &out)).To(Succeed())
		return out
	}

	stored := viaJSON(pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t0.Add(900 * time.Millisecond))})

	DescribeTable("merging a snapshot into the stored window",
		func(current pgbackrestv1.RecoveryWindow, snap catalogSnapshot, expected pgbackrestv1.RecoveryWindow, expectedChanged bool) {
			merged, outcome, _ := mergeRecoveryWindow(current, snap)
			Expect(outcome == windowWritten).To(Equal(expectedChanged))
			Expect(merged).To(Equal(expected))
		},
		Entry("full read into an empty window",
			pgbackrestv1.RecoveryWindow{},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1),
			}, true),
		Entry("full read moves both bounds in any direction",
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2), LastFullCatalogReadTime: mt(t1),
			},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogFull, First: tp(f2), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f2), LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t2),
			}, true),
		Entry("full read of an emptied catalog clears the bounds",
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1),
			},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogFull},
			pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t2)}, true),
		Entry("partial read does not move first forward or last backward",
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2), LastFullCatalogReadTime: mt(t1),
			},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogPartial, First: tp(f2), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2),
				LastFullCatalogReadTime: mt(t1), LastPartialCatalogReadTime: mt(t2),
			}, true),
		Entry("partial read does not move first backward",
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1),
			},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogPartial, First: tp(f0)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1),
				LastFullCatalogReadTime: mt(t1), LastPartialCatalogReadTime: mt(t2),
			}, true),
		Entry("partial read moves last forward",
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1),
			},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogPartial, Last: tp(l2)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2),
				LastFullCatalogReadTime: mt(t1), LastPartialCatalogReadTime: mt(t2),
			}, true),
		Entry("partial read fills an empty window",
			pgbackrestv1.RecoveryWindow{},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogPartial, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1), LastPartialCatalogReadTime: mt(t1),
			}, true),
		Entry("partial read without last keeps the stored last",
			pgbackrestv1.RecoveryWindow{LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1)},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogPartial},
			pgbackrestv1.RecoveryWindow{
				LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1), LastPartialCatalogReadTime: mt(t2),
			}, true),
		Entry("stale partial read is dropped",
			pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t2)},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogPartial, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t2)}, false),
		Entry("full read at the same time as the stored one is dropped",
			pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t1)},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t1)}, false),
		Entry("sub-second part lost in the API server does not make a snapshot fresh",
			stored,
			catalogSnapshot{ReadStartedAt: t0.Add(100 * time.Millisecond), Completeness: catalog.CatalogPartial, Last: tp(l1)},
			stored, false),
		Entry("full read older than the stored partial read is dropped",
			pgbackrestv1.RecoveryWindow{LastPartialCatalogReadTime: mt(t2)},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{LastPartialCatalogReadTime: mt(t2)}, false),
		Entry("a stored read time far ahead of the snapshot is not trusted and does not make it stale",
			pgbackrestv1.RecoveryWindow{FirstRecoverabilityPoint: mt(f0), LastFullCatalogReadTime: mt(t1.Add(10 * time.Minute))},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1),
			}, true),
		Entry("a stored read time slightly ahead of the snapshot still makes it stale",
			pgbackrestv1.RecoveryWindow{FirstRecoverabilityPoint: mt(f0), LastFullCatalogReadTime: mt(t1.Add(time.Minute))},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{FirstRecoverabilityPoint: mt(f0), LastFullCatalogReadTime: mt(t1.Add(time.Minute))},
			false),
		Entry("a trusted stored read time still makes it stale next to one from the future",
			pgbackrestv1.RecoveryWindow{
				LastFullCatalogReadTime: mt(t1.Add(time.Minute)), LastPartialCatalogReadTime: mt(t1.Add(10 * time.Minute)),
			},
			catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1)},
			pgbackrestv1.RecoveryWindow{
				LastFullCatalogReadTime: mt(t1.Add(time.Minute)), LastPartialCatalogReadTime: mt(t1.Add(10 * time.Minute)),
			}, false),
		Entry("unusable snapshot changes nothing",
			pgbackrestv1.RecoveryWindow{FirstRecoverabilityPoint: mt(f1), LastFullCatalogReadTime: mt(t1)},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogUnusable, First: tp(f2), Last: tp(l2)},
			pgbackrestv1.RecoveryWindow{FirstRecoverabilityPoint: mt(f1), LastFullCatalogReadTime: mt(t1)}, false),
		Entry("full read leaves the last failed backup time alone",
			pgbackrestv1.RecoveryWindow{LastFailedBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1)},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l2)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2),
				LastFailedBackupTime: mt(l1), LastFullCatalogReadTime: mt(t2),
			}, true),
		Entry("partial read leaves the last failed backup time alone",
			pgbackrestv1.RecoveryWindow{LastFailedBackupTime: mt(l1), LastFullCatalogReadTime: mt(t1)},
			catalogSnapshot{ReadStartedAt: t2, Completeness: catalog.CatalogPartial, First: tp(f1), Last: tp(l2)},
			pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2), LastFailedBackupTime: mt(l1),
				LastFullCatalogReadTime: mt(t1), LastPartialCatalogReadTime: mt(t2),
			}, true),
	)

	Describe("after the repositories changed", func() {
		const keyA, keyB = `[["a"]]`, `[["b"]]`

		It("keeps the window when the same set is read in another order", func() {
			keyAB := newRepositorySet(&pgbackrestApi.PgbackrestConfiguration{
				Repositories: []pgbackrestApi.PgbackrestRepository{{Bucket: "a"}, {Bucket: "b"}},
			}).key
			keyBA := newRepositorySet(&pgbackrestApi.PgbackrestConfiguration{
				Repositories: []pgbackrestApi.PgbackrestRepository{{Bucket: "b"}, {Bucket: "a"}},
			}).key
			full, outcome, _ := mergeRecoveryWindow(pgbackrestv1.RecoveryWindow{}, catalogSnapshot{
				ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l2), Repositories: keyAB,
			})
			Expect(outcome).To(Equal(windowWritten))

			merged, outcome, _ := mergeRecoveryWindow(full, catalogSnapshot{
				ReadStartedAt: t2, Completeness: catalog.CatalogPartial, First: tp(f2), Last: tp(l1), Repositories: keyBA,
			})

			Expect(outcome).To(Equal(windowWritten))
			Expect(merged).To(Equal(pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l2),
				LastFullCatalogReadTime: mt(t1), LastPartialCatalogReadTime: mt(t2), Repositories: keyAB,
			}))
		})

		It("keeps no value of the previous set after a partial read of the new one", func() {
			stored := pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f0), LastSuccessfulBackupTime: mt(l2), LastFailedBackupTime: mt(l1),
				LastFullCatalogReadTime: mt(t1), Repositories: keyA,
			}

			merged, outcome, _ := mergeRecoveryWindow(stored, catalogSnapshot{
				ReadStartedAt: t2, Completeness: catalog.CatalogPartial, First: tp(f2), Last: tp(l1), Repositories: keyB,
			})

			Expect(outcome).To(Equal(windowWritten))
			Expect(merged).To(Equal(pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f2), LastSuccessfulBackupTime: mt(l1), LastFailedBackupTime: mt(l1),
				LastPartialCatalogReadTime: mt(t2), Repositories: keyB,
			}))
		})

		It("accepts the first snapshot of the new set although the old set was read later", func() {
			stored := pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f0), LastFullCatalogReadTime: mt(t2), Repositories: keyA,
			}

			merged, outcome, _ := mergeRecoveryWindow(stored, catalogSnapshot{
				ReadStartedAt: t1, Completeness: catalog.CatalogFull, First: tp(f1), Last: tp(l1), Repositories: keyB,
			})

			Expect(outcome).To(Equal(windowWritten))
			Expect(merged).To(Equal(pgbackrestv1.RecoveryWindow{
				FirstRecoverabilityPoint: mt(f1), LastSuccessfulBackupTime: mt(l1),
				LastFullCatalogReadTime: mt(t1), Repositories: keyB,
			}))
		})

		It("treats read times stored without a repository set as another set", func() {
			stored := pgbackrestv1.RecoveryWindow{FirstRecoverabilityPoint: mt(f0), LastFullCatalogReadTime: mt(t1)}

			merged, outcome, _ := mergeRecoveryWindow(stored, catalogSnapshot{
				ReadStartedAt: t2, Completeness: catalog.CatalogPartial, Repositories: keyA,
			})

			Expect(outcome).To(Equal(windowWritten))
			Expect(merged).To(Equal(pgbackrestv1.RecoveryWindow{LastPartialCatalogReadTime: mt(t2), Repositories: keyA}))
		})
	})

	It("flags a stored read time from the future that it did not trust", func() {
		snap := catalogSnapshot{ReadStartedAt: t1, Completeness: catalog.CatalogFull}

		_, _, ignored := mergeRecoveryWindow(pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t1.Add(10 * time.Minute))}, snap)
		Expect(ignored).To(BeTrue())

		_, _, ignored = mergeRecoveryWindow(pgbackrestv1.RecoveryWindow{LastFullCatalogReadTime: mt(t0)}, snap)
		Expect(ignored).To(BeFalse())
	})

	It("does not alias the pointers the merge passes through untouched", func() {
		current := pgbackrestv1.RecoveryWindow{
			FirstRecoverabilityPoint: mt(f1),
			LastFailedBackupTime:     mt(l1),
			LastFullCatalogReadTime:  mt(t1),
		}
		merged, outcome, _ := mergeRecoveryWindow(current, catalogSnapshot{
			ReadStartedAt: t2, Completeness: catalog.CatalogPartial, First: tp(f0),
		})
		Expect(outcome).To(Equal(windowWritten))

		merged.FirstRecoverabilityPoint.Time = t0
		merged.LastFailedBackupTime.Time = t0
		merged.LastFullCatalogReadTime.Time = t0

		Expect(current.FirstRecoverabilityPoint.Time).To(Equal(f1))
		Expect(current.LastFailedBackupTime.Time).To(Equal(l1))
		Expect(current.LastFullCatalogReadTime.Time).To(Equal(t1))
	})
})

var _ = Describe("mergeRecoveryWindow repository backups", func() {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	readOld, readNew := base, base.Add(time.Hour)
	T1, T2, T3 := base.Add(-72*time.Hour), base.Add(-48*time.Hour), base.Add(-24*time.Hour)

	mt := func(t time.Time) *metav1.Time {
		v := metav1.NewTime(t)
		return &v
	}
	entry := func(repo int32, full time.Time) pgbackrestv1.RepositoryBackups {
		return pgbackrestv1.RepositoryBackups{Repo: repo, LastFullBackupTime: mt(full)}
	}
	window := func(read time.Time, repositories string, backups ...pgbackrestv1.RepositoryBackups) pgbackrestv1.RecoveryWindow {
		return pgbackrestv1.RecoveryWindow{
			LastFullCatalogReadTime: mt(read), Repositories: repositories, RepositoryBackups: backups,
		}
	}
	snapshot := func(completeness catalog.Completeness, backups ...pgbackrestv1.RepositoryBackups) catalogSnapshot {
		return catalogSnapshot{
			ReadStartedAt: readNew, Completeness: completeness, Repositories: "set", RepositoryBackups: backups,
		}
	}

	It("replaces the whole list on a full read", func() {
		current := window(readOld, "set", entry(3, T1))
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogFull, entry(1, T2), entry(2, T3)))
		Expect(outcome).To(Equal(windowWritten))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{entry(1, T2), entry(2, T3)}))
	})

	It("replaces only the repositories read on a partial read", func() {
		current := window(readOld, "set", entry(1, T1), entry(2, T2))
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogPartial, entry(1, T3)))
		Expect(outcome).To(Equal(windowWritten))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{entry(1, T3), entry(2, T2)}))
	})

	It("records only the repository read on a partial read with no earlier entry for the other one", func() {
		current := window(readOld, "set")
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogPartial, entry(2, T3)))
		Expect(outcome).To(Equal(windowWritten))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{entry(2, T3)}))
	})

	It("keeps the list sorted by repository", func() {
		current := window(readOld, "set", entry(2, T2), entry(4, T2))
		merged, _, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogPartial, entry(3, T3), entry(1, T3)))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{
			entry(1, T3), entry(2, T2), entry(3, T3), entry(4, T2),
		}))
	})

	It("leaves the list alone when the catalog is unusable", func() {
		current := window(readOld, "set", entry(1, T1))
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogUnusable, entry(1, T3)))
		Expect(outcome).ToNot(Equal(windowWritten))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{entry(1, T1)}))
	})

	It("leaves the list alone when the snapshot is stale", func() {
		current := window(readNew.Add(time.Minute), "set", entry(1, T1))
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogFull, entry(1, T3)))
		Expect(outcome).To(Equal(windowStaleSnapshot))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{entry(1, T1)}))
	})

	It("drops the list of another repository set", func() {
		current := window(readOld, "other", entry(1, T1), entry(2, T2))
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogPartial, entry(1, T3)))
		Expect(outcome).To(Equal(windowWritten))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{entry(1, T3)}))
	})

	It("does not share the list with the stored window", func() {
		current := window(readOld, "set", entry(1, T1))
		merged, _, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogPartial, entry(2, T3)))
		merged.RepositoryBackups[0].LastFullBackupTime.Time = T3
		Expect(current.RepositoryBackups[0].LastFullBackupTime.Time).To(Equal(T1))
	})

	It("does not share the stored entries it keeps", func() {
		stored := []pgbackrestv1.RepositoryBackups{entry(1, T1)}
		merged := mergeRepositoryBackups(stored, []pgbackrestv1.RepositoryBackups{entry(2, T3)})
		merged[0].LastFullBackupTime.Time = T3
		Expect(stored[0].LastFullBackupTime.Time).To(Equal(T1))
	})

	It("records a read repository without backups over its stored entry on a partial read", func() {
		current := window(readOld, "set", entry(1, T1), entry(2, T2))
		merged, outcome, _ := mergeRecoveryWindow(current, snapshot(catalog.CatalogPartial, pgbackrestv1.RepositoryBackups{Repo: 1}))
		Expect(outcome).To(Equal(windowWritten))
		Expect(merged.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{{Repo: 1}, entry(2, T2)}))
	})
})

var _ = Describe("repository sets", func() {
	repository := func(endpoint, bucket, path string) pgbackrestApi.PgbackrestRepository {
		return pgbackrestApi.PgbackrestRepository{EndpointURL: endpoint, Bucket: bucket, DestinationPath: path}
	}
	keyOf := func(repositories ...pgbackrestApi.PgbackrestRepository) string {
		return newRepositorySet(&pgbackrestApi.PgbackrestConfiguration{Repositories: repositories}).key
	}
	a := repository("https://s3.example.com", "bucket-a", "/cluster")
	b := repository("https://s3.example.com", "bucket-b", "/cluster")

	It("counts the configured repositories", func() {
		Expect(newRepositorySet(&pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{a, b},
		}).count).To(Equal(2))
	})

	It("does not depend on the order of the repositories", func() {
		Expect(keyOf(a, b)).To(Equal(keyOf(b, a)))
	})

	It("tells different sets apart", func() {
		Expect(keyOf(a)).ToNot(Equal(keyOf(b)))
		Expect(keyOf(a)).ToNot(Equal(keyOf(a, b)))
		Expect(keyOf(a)).ToNot(BeEmpty())
	})

	It("is not fooled by separators inside the fields", func() {
		Expect(keyOf(repository("https://s3", "bucket/x", "/y"))).
			ToNot(Equal(keyOf(repository("https://s3", "bucket", "/x/y"))))
	})
})

var _ = Describe("newCatalogSnapshot", func() {
	It("treats a nil catalog as unusable", func() {
		snap := newCatalogSnapshot(nil, "main", repositorySet{count: 2}, time.Now())
		Expect(snap.Completeness).To(Equal(catalog.CatalogUnusable))
		Expect(snap.First).To(BeNil())
		Expect(snap.Last).To(BeNil())

		_, outcome, _ := mergeRecoveryWindow(pgbackrestv1.RecoveryWindow{}, snap)
		Expect(outcome).ToNot(Equal(windowWritten))
	})

	It("truncates the read start to whole seconds in UTC", func() {
		started := time.Date(2026, 1, 1, 12, 0, 0, 900_000_000, time.FixedZone("x", 3600))
		snap := newCatalogSnapshot(nil, "main", repositorySet{count: 2}, started)
		Expect(snap.ReadStartedAt).To(Equal(time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC)))
	})
})

var _ = Describe("newCatalogSnapshot repository backups", func() {
	It("takes the last backups of every repository from the catalog, in whole seconds", func() {
		parsed, err := catalog.NewCatalogFromPgbackrestInfo(infoBothRepositoriesRead)
		Expect(err).ToNot(HaveOccurred())

		snap := newCatalogSnapshot(parsed, "main", repositorySet{count: 2}, time.Now())

		first := metav1.NewTime(time.Unix(1767261660, 0).UTC())
		second := metav1.NewTime(time.Unix(1767348060, 0).UTC())
		Expect(snap.RepositoryBackups).To(Equal([]pgbackrestv1.RepositoryBackups{
			{Repo: 1, LastFullBackupTime: &first},
			{Repo: 2, LastFullBackupTime: &second},
		}))
	})
})

var _ = Describe("recovery window status writes", func() {
	const stanza = "main"
	key := client.ObjectKey{Namespace: "default", Name: "archive"}
	readAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	var (
		updates   int
		readerGet int
		archive   *pgbackrestv1.Archive
		reader    client.Client
		writer    client.Client
		conflicts int
		// onConflict runs before a conflict is returned, as a concurrent writer would.
		onConflict func(ctx context.Context, c client.Client)
	)

	targetFor := func(stanza string) statusTarget {
		return newStatusTarget(archive, stanza)
	}
	tp := func(t time.Time) *time.Time { return &t }
	fullSnap := func(at time.Time) catalogSnapshot {
		return catalogSnapshot{
			ReadStartedAt: at,
			Completeness:  catalog.CatalogFull,
			First:         tp(at.Add(-48 * time.Hour)),
			Last:          tp(at.Add(-time.Hour)),
			Repositories:  newRepositorySet(&archive.Spec.Configuration).key,
		}
	}
	update := func(ctx context.Context, target statusTarget, snap catalogSnapshot) error {
		_, err := updateRecoveryWindow(ctx, reader, writer, target, snap)
		return err
	}
	current := func(ctx context.Context) pgbackrestv1.Archive {
		var got pgbackrestv1.Archive
		Expect(reader.Get(ctx, key, &got)).To(Succeed())
		return got
	}

	BeforeEach(func() {
		updates, readerGet, conflicts = 0, 0, 0
		onConflict = nil
		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		archive = &pgbackrestv1.Archive{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, UID: "uid-1", Generation: 3},
			Spec:       pgbackrestv1.ArchiveSpec{Configuration: testConfiguration},
		}
		base := fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(archive).
			WithStatusSubresource(&pgbackrestv1.Archive{}).
			Build()
		writer = interceptor.NewClient(base, interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object,
				opts ...client.SubResourceUpdateOption,
			) error {
				updates++
				if conflicts > 0 {
					conflicts--
					if onConflict != nil {
						onConflict(ctx, c)
					}
					return apierrors.NewConflict(
						schema.GroupResource{Group: "pgbackrest.cnpg.opera.com", Resource: "archives"}, key.Name, nil)
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		})
		reader = interceptor.NewClient(base, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object,
				opts ...client.GetOption,
			) error {
				readerGet++
				return c.Get(ctx, k, obj, opts...)
			},
		})
		Expect(base.Get(context.Background(), key, archive)).To(Succeed())
	})

	It("creates the map and the entry of its own stanza and keeps other stanzas", func(ctx SpecContext) {
		otherReadAt := readAt.Add(-time.Hour)
		Expect(update(ctx, targetFor("other"), fullSnap(otherReadAt))).To(Succeed())
		other := current(ctx).Status.StanzaRecoveryWindow["other"]

		Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())

		got := current(ctx).Status.StanzaRecoveryWindow
		Expect(got).To(HaveKey(stanza))
		Expect(got[stanza].LastFullCatalogReadTime).ToNot(BeNil())
		Expect(got[stanza].LastFullCatalogReadTime.Time).To(BeTemporally("==", readAt))
		Expect(got).To(HaveKey("other"))
		Expect(got["other"]).To(Equal(other))
		Expect(got["other"].LastFullCatalogReadTime).ToNot(BeNil())
		Expect(got["other"].LastFullCatalogReadTime.Time).To(BeTemporally("==", otherReadAt))
	})

	It("returns NotFound from the reader as an error", func(ctx SpecContext) {
		missing := targetFor(stanza)
		missing.archiveKey.Name = "missing"

		_, err := updateRecoveryWindow(ctx, reader, writer, missing, fullSnap(readAt))
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		err = setLastFailedBackupTime(ctx, reader, writer, missing, readAt)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(updates).To(BeZero())
	})

	It("does not write again when the Archive read after a conflict already holds a newer snapshot",
		func(ctx SpecContext) {
			conflicts = 1
			onConflict = func(ctx context.Context, c client.Client) {
				var stored pgbackrestv1.Archive
				Expect(c.Get(ctx, key, &stored)).To(Succeed())
				newer := metav1.NewTime(readAt.Add(time.Minute))
				stored.Status.StanzaRecoveryWindow = map[string]pgbackrestv1.RecoveryWindow{stanza: {
					LastFullCatalogReadTime: &newer, Repositories: newRepositorySet(&archive.Spec.Configuration).key,
				}}
				Expect(c.SubResource("status").Update(ctx, &stored)).To(Succeed())
			}

			got, err := updateRecoveryWindow(ctx, reader, writer, targetFor(stanza), fullSnap(readAt))

			Expect(err).ToNot(HaveOccurred())
			Expect(updates).To(Equal(1))
			Expect(readerGet).To(Equal(2))
			Expect(got.outcome).To(Equal(windowStaleSnapshot))
			Expect(current(ctx).Status.StanzaRecoveryWindow[stanza].LastFullCatalogReadTime).ToNot(BeNil())
			Expect(current(ctx).Status.StanzaRecoveryWindow[stanza].LastFullCatalogReadTime.Time).
				To(BeTemporally("==", readAt.Add(time.Minute)))
		})

	It("creates the map when the Archive has none", func(ctx SpecContext) {
		Expect(current(ctx).Status.StanzaRecoveryWindow).To(BeNil())
		Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())
		Expect(current(ctx).Status.StanzaRecoveryWindow).To(HaveKey(stanza))
	})

	Describe("reports why it did or did not write", func() {
		It("reports a written snapshot with the stored window", func(ctx SpecContext) {
			got, err := updateRecoveryWindow(ctx, reader, writer, targetFor(stanza), fullSnap(readAt))
			Expect(err).ToNot(HaveOccurred())
			Expect(got.outcome).To(Equal(windowWritten))
			Expect(got.window.LastFullCatalogReadTime).ToNot(BeNil())
		})

		It("reports a snapshot older than the stored one as stale", func(ctx SpecContext) {
			Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())

			got, err := updateRecoveryWindow(ctx, reader, writer, targetFor(stanza), fullSnap(readAt.Add(-time.Minute)))

			Expect(err).ToNot(HaveOccurred())
			Expect(got.outcome).To(Equal(windowStaleSnapshot))
			Expect(updates).To(Equal(1))
		})

		It("reports an Archive that changed since the catalog was read", func(ctx SpecContext) {
			target := targetFor(stanza)
			target.expect.Generation++

			got, err := updateRecoveryWindow(ctx, reader, writer, target, fullSnap(readAt))

			Expect(err).ToNot(HaveOccurred())
			Expect(got.outcome).To(Equal(windowArchiveChanged))
		})

		It("reports an unusable catalog", func(ctx SpecContext) {
			snap := catalogSnapshot{ReadStartedAt: readAt, Completeness: catalog.CatalogUnusable}

			got, err := updateRecoveryWindow(ctx, reader, writer, targetFor(stanza), snap)

			Expect(err).ToNot(HaveOccurred())
			Expect(got.outcome).To(Equal(windowCatalogUnusable))
		})
	})

	It("does not update the status when nothing changed", func(ctx SpecContext) {
		snap := catalogSnapshot{ReadStartedAt: readAt, Completeness: catalog.CatalogUnusable}
		Expect(update(ctx, targetFor(stanza), snap)).To(Succeed())
		Expect(updates).To(BeZero())
	})

	It("rereads through the reader and retries after a conflict", func(ctx SpecContext) {
		conflicts = 1
		Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())
		Expect(updates).To(Equal(2))
		Expect(readerGet).To(Equal(2))
		Expect(current(ctx).Status.StanzaRecoveryWindow).To(HaveKey(stanza))
	})

	DescribeTable("skips the write when the Archive is not the one the catalog was read for",
		func(ctx SpecContext, expect func() archiveIdentity) {
			target := targetFor(stanza)
			target.expect = expect()
			Expect(update(ctx, target, fullSnap(readAt))).To(Succeed())
			Expect(updates).To(BeZero())
			Expect(current(ctx).Status.StanzaRecoveryWindow).To(BeEmpty())
		},
		Entry("different UID", func() archiveIdentity {
			return archiveIdentity{UID: "recreated", Generation: archive.Generation}
		}),
		Entry("different generation", func() archiveIdentity {
			return archiveIdentity{UID: archive.UID, Generation: archive.Generation - 1}
		}),
	)

	DescribeTable("skips the failure record when the Archive is not the one the backup was started for",
		func(ctx SpecContext, expect func() archiveIdentity) {
			target := targetFor(stanza)
			target.expect = expect()
			Expect(setLastFailedBackupTime(ctx, reader, writer, target, readAt)).To(Succeed())
			Expect(updates).To(BeZero())
			Expect(current(ctx).Status.StanzaRecoveryWindow).To(BeEmpty())
		},
		Entry("different UID", func() archiveIdentity {
			return archiveIdentity{UID: "recreated", Generation: archive.Generation}
		}),
		Entry("different generation", func() archiveIdentity {
			return archiveIdentity{UID: archive.UID, Generation: archive.Generation - 1}
		}),
	)

	It("never moves lastFailedBackupTime backwards", func(ctx SpecContext) {
		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt)).To(Succeed())
		Expect(updates).To(Equal(1))
		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt.Add(-time.Hour))).To(Succeed())
		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt)).To(Succeed())
		Expect(updates).To(Equal(1))
		Expect(current(ctx).Status.StanzaRecoveryWindow[stanza].LastFailedBackupTime).ToNot(BeNil())
		Expect(current(ctx).Status.StanzaRecoveryWindow[stanza].LastFailedBackupTime.Time).To(BeTemporally("==", readAt))

		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt.Add(time.Hour))).To(Succeed())
		Expect(current(ctx).Status.StanzaRecoveryWindow[stanza].LastFailedBackupTime).ToNot(BeNil())
		Expect(current(ctx).Status.StanzaRecoveryWindow[stanza].LastFailedBackupTime.Time).
			To(BeTemporally("==", readAt.Add(time.Hour)))
	})

	It("drops the window of another repository set when the first event after the change is a failure",
		func(ctx SpecContext) {
			Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())
			changed := current(ctx)
			changed.Spec.Configuration.Repositories = []pgbackrestApi.PgbackrestRepository{
				{EndpointURL: "https://elsewhere", Bucket: "bucket", DestinationPath: "/path"},
			}
			Expect(writer.Update(ctx, &changed)).To(Succeed())
			moved := newStatusTarget(&changed, stanza)

			Expect(setLastFailedBackupTime(ctx, reader, writer, moved, readAt)).To(Succeed())

			after := current(ctx)
			got := after.Status.StanzaRecoveryWindow[stanza]
			Expect(got.LastFailedBackupTime).ToNot(BeNil())
			Expect(got.LastFailedBackupTime.Time).To(BeTemporally("==", readAt))
			got.LastFailedBackupTime = nil
			Expect(got).To(Equal(pgbackrestv1.RecoveryWindow{Repositories: moved.repositories.key}))
			Expect(windowRead(&after, stanza, readAt)).To(BeFalse())
		})

	It("drops the window of another repository set even when the failure is not newer", func(ctx SpecContext) {
		Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())
		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt)).To(Succeed())
		moved := targetFor(stanza)
		moved.repositories.key = `[["https://elsewhere","bucket","/path"]]`

		Expect(setLastFailedBackupTime(ctx, reader, writer, moved, readAt.Add(-time.Hour))).To(Succeed())

		got := current(ctx).Status.StanzaRecoveryWindow[stanza]
		Expect(got.LastFailedBackupTime).ToNot(BeNil())
		Expect(got.LastFailedBackupTime.Time).To(BeTemporally("==", readAt))
		Expect(got.LastFullCatalogReadTime).To(BeNil())
		Expect(got.FirstRecoverabilityPoint).To(BeNil())
		Expect(got.Repositories).To(Equal(moved.repositories.key))
	})

	It("keeps the per-repository list of the same repository set when recording a failure", func(ctx SpecContext) {
		full := metav1.NewTime(readAt.Add(-48 * time.Hour))
		backups := []pgbackrestv1.RepositoryBackups{{Repo: 1, LastFullBackupTime: &full}}
		snap := fullSnap(readAt)
		snap.RepositoryBackups = backups
		Expect(update(ctx, targetFor(stanza), snap)).To(Succeed())

		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt.Add(time.Minute))).To(Succeed())

		got := current(ctx).Status.StanzaRecoveryWindow[stanza]
		Expect(got.LastFailedBackupTime).ToNot(BeNil())
		Expect(inUTC(got.RepositoryBackups)).To(Equal(backups))
	})

	It("leaves the other window fields untouched when recording a failure", func(ctx SpecContext) {
		Expect(update(ctx, targetFor(stanza), fullSnap(readAt))).To(Succeed())
		before := current(ctx).Status.StanzaRecoveryWindow[stanza]

		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor(stanza), readAt)).To(Succeed())
		Expect(setLastFailedBackupTime(ctx, reader, writer, targetFor("other"), readAt)).To(Succeed())
		Expect(current(ctx).Status.StanzaRecoveryWindow).To(HaveKey("other"))

		after := current(ctx).Status.StanzaRecoveryWindow[stanza]
		Expect(after.LastFailedBackupTime).ToNot(BeNil())
		after.LastFailedBackupTime = nil
		Expect(after).To(Equal(before))
	})
})

// inUTC returns the list with its times in UTC: a time read back through a client is in the local zone.
func inUTC(backups []pgbackrestv1.RepositoryBackups) []pgbackrestv1.RepositoryBackups {
	result := make([]pgbackrestv1.RepositoryBackups, 0, len(backups))
	for idx := range backups {
		entry := *backups[idx].DeepCopy()
		for _, t := range []*metav1.Time{entry.LastFullBackupTime, entry.LastDiffBackupTime, entry.LastIncrBackupTime} {
			if t != nil {
				t.Time = t.UTC()
			}
		}
		result = append(result, entry)
	}
	return result
}

// The fixtures follow the shape of `pgbackrest info --output json` (pgBackRest 2.58, src/command/info/info.c)
// for a stanza written to two repositories.
const (
	infoBothRepositoriesRead = `[{
  "archive": [
    {"database": {"id": 1, "repo-key": 1}, "id": "17-1", "max": "000000010000000000000020", "min": "000000010000000000000003"},
    {"database": {"id": 1, "repo-key": 2}, "id": "17-1", "max": "000000010000000000000020", "min": "000000010000000000000007"}
  ],
  "backup": [
    {
      "annotation": {"cnpg-backup-name": "backup-20260101100000"},
      "archive": {"start": "000000010000000000000003", "stop": "000000010000000000000003"},
      "backrest": {"format": 5, "version": "2.58.0"},
      "database": {"id": 1, "repo-key": 1},
      "error": false,
      "info": {"delta": 30690569, "repository": {"delta": 3661879, "size": 3661879}, "size": 30690569},
      "label": "20260101-100000F",
      "lsn": {"start": "0/3000028", "stop": "0/3000158"},
      "prior": null, "reference": null,
      "timestamp": {"start": 1767261600, "stop": 1767261660},
      "type": "full"
    },
    {
      "annotation": {"cnpg-backup-name": "backup-20260102100000"},
      "archive": {"start": "000000010000000000000007", "stop": "000000010000000000000007"},
      "backrest": {"format": 5, "version": "2.58.0"},
      "database": {"id": 1, "repo-key": 2},
      "error": false,
      "info": {"delta": 30690570, "repository": {"delta": 3661880, "size": 3661880}, "size": 30690570},
      "label": "20260102-100000F",
      "lsn": {"start": "0/7000028", "stop": "0/7000158"},
      "prior": null, "reference": null,
      "timestamp": {"start": 1767348000, "stop": 1767348060},
      "type": "full"
    }
  ],
  "cipher": "none",
  "db": [
    {"id": 1, "repo-key": 1, "system-id": 7487970936345972767, "version": "17"},
    {"id": 1, "repo-key": 2, "system-id": 7487970936345972767, "version": "17"}
  ],
  "name": "main",
  "repo": [
    {"cipher": "none", "key": 1, "status": {"code": 0, "message": "ok"}},
    {"cipher": "none", "key": 2, "status": {"code": 0, "message": "ok"}}
  ],
  "status": {"code": 0, "lock": {"backup": {"held": false}, "restore": {"held": false}}, "message": "ok"}
}]`

	infoSecondRepositoryFailed = `[{
  "archive": [
    {"database": {"id": 1, "repo-key": 1}, "id": "17-1", "max": "000000010000000000000020", "min": "000000010000000000000003"}
  ],
  "backup": [
    {
      "annotation": {"cnpg-backup-name": "backup-20260101100000"},
      "archive": {"start": "000000010000000000000003", "stop": "000000010000000000000003"},
      "backrest": {"format": 5, "version": "2.58.0"},
      "database": {"id": 1, "repo-key": 1},
      "error": false,
      "info": {"delta": 30690569, "repository": {"delta": 3661879, "size": 3661879}, "size": 30690569},
      "label": "20260101-100000F",
      "lsn": {"start": "0/3000028", "stop": "0/3000158"},
      "prior": null, "reference": null,
      "timestamp": {"start": 1767261600, "stop": 1767261660},
      "type": "full"
    }
  ],
  "cipher": "none",
  "db": [{"id": 1, "repo-key": 1, "system-id": 7487970936345972767, "version": "17"}],
  "name": "main",
  "repo": [
    {"cipher": "none", "key": 1, "status": {"code": 0, "message": "ok"}},
    {"cipher": "none", "key": 2, "status": {"code": 99,
      "message": "[HostConnectError] timeout connecting to 's3.example.com:443' (repo2-s3-endpoint)"}}
  ],
  "status": {"code": 4, "lock": {"backup": {"held": false}, "restore": {"held": false}},
    "message": "different across repos"}
}]`

	infoBothRepositoriesFailed = `[{
  "archive": [],
  "backup": [],
  "cipher": "none",
  "db": [],
  "name": "main",
  "repo": [
    {"cipher": "none", "key": 1, "status": {"code": 99,
      "message": "[ProtocolError] HTTP request failed with 403 (Forbidden):\n*** Path/Query ***:\nGET /?list-type=2"}},
    {"cipher": "none", "key": 2, "status": {"code": 99,
      "message": "[HostConnectError] timeout connecting to 's3.example.com:443' (repo2-s3-endpoint)"}}
  ],
  "status": {"code": 99, "lock": {"backup": {"held": false}, "restore": {"held": false}}, "message": "other"}
}]`
)

var _ = Describe("the recovery window recorded from pgbackrest info", func() {
	const stanza = "main"
	key := client.ObjectKey{Namespace: "default", Name: "archive"}
	readAt := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	firstStop := time.Unix(1767261660, 0)
	lastStop := time.Unix(1767348060, 0)

	var (
		archive *pgbackrestv1.Archive
		cli     client.WithWatch
	)

	BeforeEach(func() {
		scheme := runtime.NewScheme()
		Expect(pgbackrestv1.AddToScheme(scheme)).To(Succeed())
		archive = &pgbackrestv1.Archive{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, UID: "uid-1", Generation: 1},
			Spec: pgbackrestv1.ArchiveSpec{Configuration: pgbackrestApi.PgbackrestConfiguration{
				Repositories: []pgbackrestApi.PgbackrestRepository{
					{EndpointURL: "https://s3.example.com", Bucket: "bucket-1", DestinationPath: "/main"},
					{EndpointURL: "https://s3.example.com", Bucket: "bucket-2", DestinationPath: "/main"},
				},
			}},
		}
		cli = fake.NewClientBuilder().WithScheme(scheme).WithObjects(archive).
			WithStatusSubresource(&pgbackrestv1.Archive{}).Build()
		Expect(cli.Get(context.Background(), key, archive)).To(Succeed())
	})

	parse := func(rawJSON string) *catalog.Catalog {
		parsed, err := catalog.NewCatalogFromPgbackrestInfo(rawJSON)
		Expect(err).ToNot(HaveOccurred())
		return parsed
	}
	recordAt := func(
		ctx context.Context, parsed *catalog.Catalog, at time.Time,
	) (windowUpdate, pgbackrestv1.RecoveryWindow, bool) {
		target := newStatusTarget(archive, stanza)
		snap := newCatalogSnapshot(parsed, stanza, target.repositories, at)

		update, err := updateRecoveryWindow(ctx, cli, cli, target, snap)
		Expect(err).ToNot(HaveOccurred())

		var stored pgbackrestv1.Archive
		Expect(cli.Get(ctx, key, &stored)).To(Succeed())
		window, found := stored.Status.StanzaRecoveryWindow[stanza]
		return update, window, found
	}
	record := func(ctx context.Context, rawJSON string) (windowUpdate, pgbackrestv1.RecoveryWindow, bool) {
		return recordAt(ctx, parse(rawJSON), readAt)
	}

	It("records a full read when both repositories were read", func(ctx SpecContext) {
		update, window, found := record(ctx, infoBothRepositoriesRead)

		Expect(update.outcome).To(Equal(windowWritten))
		Expect(found).To(BeTrue())
		Expect(window.FirstRecoverabilityPoint).ToNot(BeNil())
		Expect(window.FirstRecoverabilityPoint.Time).To(BeTemporally("==", firstStop))
		Expect(window.LastSuccessfulBackupTime).ToNot(BeNil())
		Expect(window.LastSuccessfulBackupTime.Time).To(BeTemporally("==", lastStop))
		Expect(window.LastFullCatalogReadTime).ToNot(BeNil())
		Expect(window.LastFullCatalogReadTime.Time).To(BeTemporally("==", readAt))
		Expect(window.LastPartialCatalogReadTime).To(BeNil())
		Expect(window.Repositories).To(Equal(newRepositorySet(&archive.Spec.Configuration).key))
	})

	It("records a partial read from the repository that could be read", func(ctx SpecContext) {
		update, window, found := record(ctx, infoSecondRepositoryFailed)

		Expect(update.outcome).To(Equal(windowWritten))
		Expect(found).To(BeTrue())
		Expect(window.FirstRecoverabilityPoint).ToNot(BeNil())
		Expect(window.FirstRecoverabilityPoint.Time).To(BeTemporally("==", firstStop))
		Expect(window.LastSuccessfulBackupTime).ToNot(BeNil())
		Expect(window.LastSuccessfulBackupTime.Time).To(BeTemporally("==", firstStop))
		Expect(window.LastFullCatalogReadTime).To(BeNil())
		Expect(window.LastPartialCatalogReadTime).ToNot(BeNil())
		Expect(window.LastPartialCatalogReadTime.Time).To(BeTemporally("==", readAt))
	})

	It("refreshes the repository read on a partial read and keeps the other one of the earlier full read",
		func(ctx SpecContext) {
			diffStop := time.Unix(1767400000, 0).UTC()
			full := parse(infoBothRepositoriesRead)
			full.Backups = append(full.Backups, catalog.PgbackrestBackup{
				ID: "20260101-100000F_20260102-232640D", Type: "diff",
				Database: catalog.PgbackrestBackupDatabase{ID: 1, RepoKey: 1},
				Time:     catalog.PgbackrestBackupTime{Start: diffStop.Unix() - 60, Stop: diffStop.Unix()},
			})
			update, window, _ := recordAt(ctx, full, readAt.Add(-time.Hour))
			Expect(update.outcome).To(Equal(windowWritten))
			Expect(window.RepositoryBackups).To(HaveLen(2))
			Expect(window.RepositoryBackups[0].LastDiffBackupTime).ToNot(BeNil())

			update, window, _ = recordAt(ctx, parse(infoSecondRepositoryFailed), readAt)

			Expect(update.outcome).To(Equal(windowWritten))
			first := metav1.NewTime(firstStop.UTC())
			last := metav1.NewTime(lastStop.UTC())
			Expect(inUTC(window.RepositoryBackups)).To(Equal([]pgbackrestv1.RepositoryBackups{
				{Repo: 1, LastFullBackupTime: &first},
				{Repo: 2, LastFullBackupTime: &last},
			}))
		})

	It("leaves the status untouched when no repository could be read", func(ctx SpecContext) {
		update, _, found := record(ctx, infoBothRepositoriesFailed)

		Expect(update.outcome).To(Equal(windowCatalogUnusable))
		Expect(found).To(BeFalse())
	})
})
