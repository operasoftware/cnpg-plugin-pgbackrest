/*
Copyright The CloudNativePG Contributors
Copyright 2025, Opera Norway AS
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

package catalog

import (
	"bytes"
	"time"

	ctrlLog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// TODO: finish this list

// TODO: Finish those tests
var _ = Describe("pgbackrest info parsing", func() {
	// Pgbackrest returns info as a list of JSON objects, likely one for each repo.
	const pgbackrestInfoOutput = `[
  {
    "archive": [
      {
        "database": { "id": 1, "repo-key": 1 },
        "id": "17-1",
        "max": "00000001000000000000001F",
        "min": "000000010000000000000001"
      }
    ],
    "backup": [
      {
        "annotation": {
          "cnpg-backup-name": "backup-20250331142029",
          "dummy-annotation": "foo"
        },
        "archive": {
          "start": "000000010000000000000006",
          "stop": "000000010000000000000006"
        },
        "backrest": { "format": 5, "version": "2.54.2" },
        "database": { "id": 1, "repo-key": 1 },
        "error": false,
        "info": {
          "delta": 30690569,
          "repository": { "delta": 3661879, "size": 3661879 },
          "size": 30690569
        },
        "label": "20250331-142029F",
        "lsn": { "start": "0/6000028", "stop": "0/6000158" },
        "prior": null,
        "reference": null,
        "timestamp": { "start": 1743430829, "stop": 1743430841 },
        "type": "full"
      },
      {
        "annotation": {
          "cnpg-backup-name": "backup-20250331150451"
        },
        "archive": {
          "start": "000000010000000000000009",
          "stop": "000000010000000000000009"
        },
        "backrest": { "format": 5, "version": "2.54.2" },
        "database": { "id": 1, "repo-key": 1 },
        "error": false,
        "info": {
          "delta": 24834,
          "repository": { "delta": 1324, "size": 3661992 },
          "size": 30690569
        },
        "label": "20250331-142029F_20250331-150451I",
        "lsn": { "start": "0/9000028", "stop": "0/9000158" },
        "prior": "20250331-142029F",
        "reference": ["20250331-142029F"],
        "timestamp": { "start": 1743433491, "stop": 1743433492 },
        "type": "incr"
      },
      {
        "annotation": {
          "cnpg-backup-name": "backup-20250401132030"
        },
        "archive": {
          "start": "00000001000000000000000D",
          "stop": "00000001000000000000000D"
        },
        "backrest": { "format": 5, "version": "2.54.2" },
        "database": { "id": 1, "repo-key": 1 },
        "error": false,
        "info": {
          "delta": 24833,
          "repository": { "delta": 1440, "size": 3662108 },
          "size": 30690568
        },
        "label": "20250401-132030I",
        "lsn": { "start": "0/D000028", "stop": "0/D000158" },
        "prior": null,
        "reference": null,
        "timestamp": { "start": 1743513630, "stop": 1743513632 },
        "type": "full"
      }
    ],
    "cipher": "none",
    "db": [
      { "id": 1, "repo-key": 1, "system-id": 7487970936345972767, "version": "17" }
    ],
    "name": "cluster-example-pgbackrest",
    "repo": [{ "cipher": "none", "key": 1, "status": { "code": 0, "message": "ok" } }],
    "status": { "code": 0, "lock": { "backup": { "held": false } }, "message": "ok" }
  }
]`

	It("must parse a correct output", func() {
		result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Backups).To(HaveLen(3))
		Expect(result.Backups[0].ID).To(Equal("20250331-142029F"))
		Expect(result.Backups[0].Time.Start).To(Equal(int64(1743430829)))
		Expect(result.Backups[0].Time.Stop).To(Equal(int64(1743430841)))
		Expect(result.Backups[0].Database.RepoKey).To(Equal(1))
		Expect(result.Databases[0].RepoKey).To(Equal(1))
		Expect(result.Databases[0].SystemID).To(Equal(int64(7487970936345972767)))
		Expect(result.DatabaseVersion(1, 1)).To(Equal("17"))
	})

	It("must extract the latest backup id", func() {
		result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.LatestBackupInfo().ID).To(Equal("20250401-132030I"))
	})

	It("can detect the first recoverability point", func() {
		result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect((*result.FirstRecoverabilityPoint()).In(time.UTC)).To(
			Equal(time.Date(2025, 3, 31, 14, 20, 41, 0, time.UTC)))
	})

	It("reports the stanza as present when the status code is zero", func() {
		result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.StanzaMissing()).To(BeFalse())
	})

	It("reports the stanza as missing when the status code is 1", func() {
		const missingStanzaOutput = `[
  {
    "archive": [],
    "backup": [],
    "cipher": "none",
    "db": [],
    "name": "cluster-example-pgbackrest",
    "status": { "code": 1, "message": "missing stanza path" }
  }
]`
		result, err := NewCatalogFromPgbackrestInfo(missingStanzaOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.StanzaMissing()).To(BeTrue())
		Expect(result.Status.Message).To(Equal("missing stanza path"))
	})

	It("must parse the repositories of a complete answer", func() {
		result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.Repos).To(HaveLen(1))
		Expect(result.Repos[0].Key).To(Equal(1))
		Expect(result.Repos[0].Status.Code).To(Equal(StanzaStatusCodeOk))
		Expect(result.DescribesRepositories(1)).To(BeTrue())

		// the stanza is configured with a repository this answer says nothing about
		Expect(result.DescribesRepositories(2)).To(BeFalse())
	})

	It("must accept a stanza whose second repository holds no backup yet", func() {
		// pgBackRest writes a backup to a single repository, so a stanza spanning two
		// of them reports "mixed" as a matter of course
		emptySecondRepoOutput := `[
  {
    "archive": [],
    "backup": [
      {
        "annotation": { "cnpg-backup-name": "backup-20250401132030" },
        "archive": { "start": "00000001000000000000000D", "stop": "00000001000000000000000D" },
        "database": { "id": 1, "repo-key": 1 },
        "error": false,
        "label": "20250401-132030F",
        "lsn": { "start": "0/D000028", "stop": "0/D000158" },
        "prior": null,
        "reference": null,
        "timestamp": { "start": 1743513630, "stop": 1743513632 },
        "type": "full"
      }
    ],
    "cipher": "none",
    "db": [],
    "name": "cluster-example-pgbackrest",
    "repo": [
      { "cipher": "none", "key": 1, "status": { "code": 0, "message": "ok" } },
      { "cipher": "none", "key": 2, "status": { "code": 2, "message": "no valid backups" } }
    ],
    "status": { "code": 4, "message": "different across repos" }
  }
]`
		result, err := NewCatalogFromPgbackrestInfo(emptySecondRepoOutput)
		Expect(err).ToNot(HaveOccurred())
		Expect(result.DescribesRepositories(2)).To(BeTrue())
	})

	It("must refuse a stanza whose second repository could not be read", func() {
		partialOutput := `[
  {
    "archive": [],
    "backup": [
      {
        "annotation": { "cnpg-backup-name": "backup-20250401132030" },
        "archive": { "start": "00000001000000000000000D", "stop": "00000001000000000000000D" },
        "database": { "id": 1, "repo-key": 1 },
        "error": false,
        "label": "20250401-132030F",
        "lsn": { "start": "0/D000028", "stop": "0/D000158" },
        "prior": null,
        "reference": null,
        "timestamp": { "start": 1743513630, "stop": 1743513632 },
        "type": "full"
      }
    ],
    "cipher": "none",
    "db": [],
    "name": "cluster-example-pgbackrest",
    "repo": [
      { "cipher": "none", "key": 1, "status": { "code": 0, "message": "ok" } },
      { "cipher": "none", "key": 2, "status": { "code": 99, "message": "other" } }
    ],
    "status": { "code": 4, "message": "different across repos" }
  }
]`
		result, err := NewCatalogFromPgbackrestInfo(partialOutput)
		Expect(err).ToNot(HaveOccurred())

		// the backups of the repository that could not be read are simply absent
		Expect(result.Backups).To(HaveLen(1))
		Expect(result.DescribesRepositories(2)).To(BeFalse())
	})

	DescribeTable("weighs every criterion of a complete description on its own",
		func(stanzaCode int, repoCodes []int, configured int, expected bool) {
			c := &Catalog{Status: PgbackrestStanzaStatus{Code: stanzaCode}}
			for idx, code := range repoCodes {
				c.Repos = append(c.Repos, PgbackrestRepo{Key: idx + 1, Status: PgbackrestStanzaStatus{Code: code}})
			}
			Expect(c.DescribesRepositories(configured)).To(Equal(expected))
		},
		Entry("everything ok", 0, []int{0}, 1, true),
		Entry("an empty repository alongside a used one", 4, []int{0, 2}, 2, true),
		Entry("every repository empty", 2, []int{2, 2}, 2, true),
		Entry("one repository unreadable", 0, []int{0, 99}, 2, false),
		Entry("one repository missing the stanza", 0, []int{0, 1}, 2, false),
		Entry("a database mismatch across repositories", 5, []int{0, 0}, 2, false),
		Entry("a stanza missing everywhere", 1, []int{1}, 1, false),
		Entry("fewer repositories than configured", 0, []int{0}, 2, false),
		Entry("more repositories than configured", 0, []int{0, 0}, 1, false),
	)

	Describe("FindBackupFromAnnotatedName", func() {
		It("returns the matching completed backup with all parsed fields", func(ctx SpecContext) {
			result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
			Expect(err).ToNot(HaveOccurred())

			var logBuf bytes.Buffer
			logCtx := ctrlLog.IntoContext(ctx, zap.New(zap.WriteTo(&logBuf)))

			found := result.FindBackupFromAnnotatedName(logCtx, "backup-20250331150451")
			Expect(found).ToNot(BeNil())
			Expect(found.ID).To(Equal("20250331-142029F_20250331-150451I"))
			Expect(found.Type).To(Equal("incr"))
			Expect(found.Prior).To(Equal("20250331-142029F"))
			Expect(found.Time).To(Equal(PgbackrestBackupTime{Start: 1743433491, Stop: 1743433492}))
			Expect(found.WAL).To(Equal(PgbackrestBackupWALArchive{
				Start: "000000010000000000000009",
				Stop:  "000000010000000000000009",
			}))
			Expect(found.LSN).To(Equal(PgbackrestBackupLSN{Start: "0/9000028", Stop: "0/9000158"}))
			Expect(found.Annotations).To(HaveKeyWithValue(BackupNameAnnotation, "backup-20250331150451"))
			Expect(logBuf.String()).To(BeEmpty())
		})

		It("returns the newest match when multiple entries share the same annotation", func(ctx SpecContext) {
			c := &Catalog{
				Backups: []PgbackrestBackup{
					{
						ID:          "20250331-142029F",
						Annotations: map[string]string{BackupNameAnnotation: "backup-dup"},
						Time:        PgbackrestBackupTime{Start: 100, Stop: 110},
					},
					{
						ID:          "20250331-150451F",
						Annotations: map[string]string{BackupNameAnnotation: "backup-dup"},
						Time:        PgbackrestBackupTime{Start: 200, Stop: 210},
					},
				},
			}

			found := c.FindBackupFromAnnotatedName(ctx, "backup-dup")
			Expect(found).ToNot(BeNil())
			Expect(found.ID).To(Equal("20250331-150451F"))
		})

		It("returns nil when the backup name is unknown", func(ctx SpecContext) {
			result, err := NewCatalogFromPgbackrestInfo(pgbackrestInfoOutput)
			Expect(err).ToNot(HaveOccurred())

			Expect(result.FindBackupFromAnnotatedName(ctx, "backup-nonexistent")).To(BeNil())
		})

		It("returns nil for an empty backup name even when unannotated backups exist", func(ctx SpecContext) {
			c := &Catalog{
				Backups: []PgbackrestBackup{
					{
						ID:   "20250331-142029F",
						Time: PgbackrestBackupTime{Start: 100, Stop: 110},
					},
					{
						ID:          "20250331-150451F",
						Annotations: map[string]string{"other": "value"},
						Time:        PgbackrestBackupTime{Start: 200, Stop: 210},
					},
				},
			}

			Expect(c.FindBackupFromAnnotatedName(ctx, "")).To(BeNil())
		})

		It("logs a warning and skips incomplete matching backups missing start or stop timestamps", func(ctx SpecContext) {
			c := &Catalog{
				Stanza: "test-stanza",
				Backups: []PgbackrestBackup{
					{
						ID:          "20250331-142029F",
						Annotations: map[string]string{BackupNameAnnotation: "backup-no-start"},
						Time:        PgbackrestBackupTime{Start: 0, Stop: 110},
					},
					{
						ID:          "20250331-150451F",
						Annotations: map[string]string{BackupNameAnnotation: "backup-no-stop"},
						Time:        PgbackrestBackupTime{Start: 200, Stop: 0},
					},
					{
						ID:          "20250331-160000F",
						Annotations: map[string]string{BackupNameAnnotation: "backup-other-incomplete"},
						Time:        PgbackrestBackupTime{Start: 300, Stop: 0},
					},
				},
			}

			var logBuf bytes.Buffer
			logCtx := ctrlLog.IntoContext(ctx, zap.New(zap.WriteTo(&logBuf)))

			Expect(c.FindBackupFromAnnotatedName(logCtx, "backup-no-start")).To(BeNil())
			Expect(logBuf.String()).To(And(
				ContainSubstring("Found matching backup that is not completed yet"),
				ContainSubstring(`"name":"backup-no-start"`),
				ContainSubstring(`"backupID":"20250331-142029F"`),
				ContainSubstring(`"stanza":"test-stanza"`),
				ContainSubstring(`"startTime":0`),
				ContainSubstring(`"stopTime":110`),
			))

			logBuf.Reset()
			Expect(c.FindBackupFromAnnotatedName(logCtx, "backup-no-stop")).To(BeNil())
			Expect(logBuf.String()).To(And(
				ContainSubstring("Found matching backup that is not completed yet"),
				ContainSubstring(`"name":"backup-no-stop"`),
				ContainSubstring(`"backupID":"20250331-150451F"`),
				ContainSubstring(`"stanza":"test-stanza"`),
				ContainSubstring(`"startTime":200`),
				ContainSubstring(`"stopTime":0`),
			))

			logBuf.Reset()
			Expect(c.FindBackupFromAnnotatedName(logCtx, "backup-nonexistent")).To(BeNil())
			Expect(logBuf.String()).To(BeEmpty())
		})
	})

	Describe("DescribeStatus", func() {
		It("formats missing stanza status without repositories", func() {
			c := &Catalog{
				Status: PgbackrestStanzaStatus{
					Code:    StanzaStatusCodeMissing,
					Message: "missing stanza path",
				},
			}

			Expect(c.DescribeStatus()).To(Equal(`stanza status 1 ("missing stanza path")`))
		})

		It("formats single-repo error status with its message", func() {
			c := &Catalog{
				Status: PgbackrestStanzaStatus{
					Code:    99,
					Message: "other",
				},
				Repos: []PgbackrestRepo{
					{
						Key: 1,
						Status: PgbackrestStanzaStatus{
							Code:    99,
							Message: "[HttpRequestError] unable to connect",
						},
					},
				},
			}

			Expect(c.DescribeStatus()).To(Equal(
				`stanza status 99 ("other"); repositories: repo1=99 ("[HttpRequestError] unable to connect")`,
			))
		})

		It("formats multi-repo mixed status", func() {
			c := &Catalog{
				Status: PgbackrestStanzaStatus{
					Code:    StanzaStatusCodeMixed,
					Message: "different across repos",
				},
				Repos: []PgbackrestRepo{
					{
						Key: 1,
						Status: PgbackrestStanzaStatus{
							Code:    StanzaStatusCodeOk,
							Message: "ok",
						},
					},
					{
						Key: 2,
						Status: PgbackrestStanzaStatus{
							Code:    99,
							Message: "other",
						},
					},
				},
			}

			Expect(c.DescribeStatus()).To(Equal(
				`stanza status 4 ("different across repos"); repositories: repo1=0 ("ok"), repo2=99 ("other")`,
			))
		})
	})

	// It("can find the closest backup info when there is one", func() {
	// 	recoveryTarget := &v1.RecoveryTarget{TargetTime: time.Now().Format("2006-01-02 15:04:04")}
	// 	closestBackupInfo, err := catalog.FindBackupInfo(recoveryTarget)
	// 	Expect(err).ToNot(HaveOccurred())
	// 	Expect(closestBackupInfo.ID).To(Equal("202101031200"))

	// 	recoveryTarget = &v1.RecoveryTarget{TargetTime: time.Date(2021, 1, 2, 12, 30, 0,
	// 		0, time.UTC).Format("2006-01-02 15:04:04")}
	// 	closestBackupInfo, err = catalog.FindBackupInfo(recoveryTarget)
	// 	Expect(err).ToNot(HaveOccurred())
	// 	Expect(closestBackupInfo.ID).To(Equal("202101021200"))
	// })

	// It("will return an empty result when the closest backup cannot be found", func() {
	// 	recoveryTarget := &v1.RecoveryTarget{TargetTime: time.Date(2019, 1, 2, 12, 30,
	// 		0, 0, time.UTC).Format("2006-01-02 15:04:04")}
	// 	closestBackupInfo, err := catalog.FindBackupInfo(recoveryTarget)
	// 	Expect(err).ToNot(HaveOccurred())
	// 	Expect(closestBackupInfo).To(BeNil())
	// })

	// It("can find the backup info when BackupID is provided", func() {
	// 	recoveryTarget := &v1.RecoveryTarget{TargetName: "recovery_point_1", BackupID: "202101021200"}
	// 	BackupInfo, err := catalog.FindBackupInfo(recoveryTarget)
	// 	Expect(err).ToNot(HaveOccurred())
	// 	Expect(BackupInfo.ID).To(Equal("202101021200"))

	// 	trueVal := true
	// 	recoveryTarget = &v1.RecoveryTarget{TargetImmediate: &trueVal, BackupID: "202101011200"}
	// 	BackupInfo, err = catalog.FindBackupInfo(recoveryTarget)
	// 	Expect(err).ToNot(HaveOccurred())
	// 	Expect(BackupInfo.ID).To(Equal("202101011200"))
	// })
})
