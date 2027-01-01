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

package command

import (
	"os"
	"path/filepath"
	"strings"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const fakePgbackrestInfo = `#!/bin/sh
echo "$*" >> "$CALLS"
if [ -n "$EXIT_CODE" ] && [ "$EXIT_CODE" != "0" ]; then
  printf '%s\n' "$STDERR_MSG" >&2
  exit "$EXIT_CODE"
fi
cat "$INFO_OUTPUT"
`

var _ = Describe("GetBackupByAnnotatedName", func() {
	var (
		calls      string
		infoOutput string
		singleRepo *pgbackrestApi.PgbackrestConfiguration
		twoRepos   *pgbackrestApi.PgbackrestConfiguration
	)

	writeInfo := func(payload string) []string {
		Expect(os.WriteFile(infoOutput, []byte(payload), 0o600)).To(Succeed())
		return []string{
			"PATH=" + os.Getenv("PATH"),
			"CALLS=" + calls,
			"INFO_OUTPUT=" + infoOutput,
		}
	}

	readCalls := func() []string {
		content, err := os.ReadFile(calls)
		Expect(err).ToNot(HaveOccurred())
		trimmed := strings.TrimSpace(string(content))
		if trimmed == "" {
			return nil
		}
		return strings.Split(trimmed, "\n")
	}

	BeforeEach(func() {
		binDir := GinkgoT().TempDir()
		Expect(os.WriteFile(
			filepath.Join(binDir, "pgbackrest"),
			[]byte(fakePgbackrestInfo),
			0o755, //nolint:gosec
		)).To(Succeed())
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		workDir := GinkgoT().TempDir()
		calls = filepath.Join(workDir, "calls")
		infoOutput = filepath.Join(workDir, "info.json")

		singleRepo = &pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{
					Bucket:          "bucket-1",
					DestinationPath: "/repo1",
				},
			},
		}
		twoRepos = &pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{
					Bucket:          "bucket-1",
					DestinationPath: "/repo1",
				},
				{
					Bucket:          "bucket-2",
					DestinationPath: "/repo2",
				},
			},
		}
	})

	It("finds the backup in a healthy single-repo catalog with a single info call and no --set", func(ctx SpecContext) {
		env := writeInfo(`[
  {
    "archive": [],
    "backup": [
      {
        "annotation": { "cnpg-backup-name": "backup-20260101120000" },
        "archive": { "start": "000000010000000000000006", "stop": "000000010000000000000006" },
        "label": "20260101-120000F",
        "lsn": { "start": "0/6000028", "stop": "0/6000158" },
        "timestamp": { "start": 1767268800, "stop": 1767268815 },
        "type": "full"
      }
    ],
    "cipher": "none",
    "db": [],
    "name": "test-stanza",
    "repo": [{ "key": 1, "status": { "code": 0, "message": "ok" } }],
    "status": { "code": 0, "message": "ok" }
  }
]`)

		found, err := GetBackupByAnnotatedName(ctx, "backup-20260101120000", "test-stanza", singleRepo, env)
		Expect(err).ToNot(HaveOccurred())
		Expect(found).ToNot(BeNil())
		Expect(found.ID).To(Equal("20260101-120000F"))
		Expect(found.Annotations).To(HaveKeyWithValue(catalog.BackupNameAnnotation, "backup-20260101120000"))
		Expect(found.Time).To(Equal(catalog.PgbackrestBackupTime{Start: 1767268800, Stop: 1767268815}))
		Expect(found.WAL).To(Equal(catalog.PgbackrestBackupWALArchive{
			Start: "000000010000000000000006",
			Stop:  "000000010000000000000006",
		}))
		Expect(found.LSN).To(Equal(catalog.PgbackrestBackupLSN{Start: "0/6000028", Stop: "0/6000158"}))

		invocations := readCalls()
		Expect(invocations).To(HaveLen(1))
		Expect(invocations[0]).To(ContainSubstring("--lock-path " + DefaultLockPath))
		Expect(invocations[0]).ToNot(ContainSubstring("--set"))
	})

	It("succeeds when the backup is found on repo1 while repo2 is unreadable", func(ctx SpecContext) {
		env := writeInfo(`[
  {
    "archive": [],
    "backup": [
      {
        "annotation": { "cnpg-backup-name": "backup-20260101120000" },
        "archive": { "start": "000000010000000000000006", "stop": "000000010000000000000006" },
        "label": "20260101-120000F",
        "lsn": { "start": "0/6000028", "stop": "0/6000158" },
        "timestamp": { "start": 1767268800, "stop": 1767268815 },
        "type": "full"
      }
    ],
    "cipher": "none",
    "db": [],
    "name": "test-stanza",
    "repo": [
      { "key": 1, "status": { "code": 0, "message": "ok" } },
      { "key": 2, "status": { "code": 99, "message": "[HttpRequestError] repo2 unreachable" } }
    ],
    "status": { "code": 4, "message": "different across repos" }
  }
]`)

		found, err := GetBackupByAnnotatedName(ctx, "backup-20260101120000", "test-stanza", twoRepos, env)
		Expect(err).ToNot(HaveOccurred())
		Expect(found).ToNot(BeNil())
		Expect(found.ID).To(Equal("20260101-120000F"))
	})

	DescribeTable("returns a not-found error when absent from a complete catalog",
		func(ctx SpecContext, payload string) {
			env := writeInfo(payload)

			found, err := GetBackupByAnnotatedName(ctx, "backup-missing", "test-stanza", singleRepo, env)
			Expect(found).To(BeNil())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(Equal(`no backup named "backup-missing" found in stanza "test-stanza"`))
		},
		Entry("healthy catalog with other backups (status code 0)", `[
  {
    "archive": [],
    "backup": [
      {
        "annotation": { "cnpg-backup-name": "backup-other" },
        "archive": { "start": "000000010000000000000006", "stop": "000000010000000000000006" },
        "label": "20260101-120000F",
        "lsn": { "start": "0/6000028", "stop": "0/6000158" },
        "timestamp": { "start": 1767268800, "stop": 1767268815 },
        "type": "full"
      }
    ],
    "cipher": "none",
    "db": [],
    "name": "test-stanza",
    "repo": [{ "key": 1, "status": { "code": 0, "message": "ok" } }],
    "status": { "code": 0, "message": "ok" }
  }
]`),
		Entry("healthy empty catalog (status code 2)", `[
  {
    "archive": [],
    "backup": [],
    "cipher": "none",
    "db": [],
    "name": "test-stanza",
    "repo": [{ "key": 1, "status": { "code": 2, "message": "no valid backups" } }],
    "status": { "code": 2, "message": "no valid backups" }
  }
]`),
	)

	It("returns an incomplete-catalog error with diagnostics when repository read fails", func(ctx SpecContext) {
		env := writeInfo(`[
  {
    "archive": [],
    "backup": [],
    "cipher": "none",
    "db": [],
    "name": "test-stanza",
    "repo": [
      {
        "key": 1,
        "status": {
          "code": 99,
          "message": "[HttpRequestError] unable to get TLS certificate"
        }
      }
    ],
    "status": { "code": 99, "message": "other" }
  }
]`)

		found, err := GetBackupByAnnotatedName(ctx, "backup-20260101120000", "test-stanza", singleRepo, env)
		Expect(found).To(BeNil())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("incomplete pgbackrest catalog"))
		Expect(err.Error()).To(ContainSubstring(`stanza status 99 ("other")`))
		Expect(err.Error()).To(ContainSubstring(`repo1=99 ("[HttpRequestError] unable to get TLS certificate")`))
	})

	It("returns a stanza-mismatch error when the catalog describes a different stanza", func(ctx SpecContext) {
		env := writeInfo(`[
  {
    "archive": [],
    "backup": [],
    "cipher": "none",
    "db": [],
    "name": "other-stanza",
    "repo": [{ "key": 1, "status": { "code": 2, "message": "no valid backups" } }],
    "status": { "code": 2, "message": "no valid backups" }
  }
]`)

		found, err := GetBackupByAnnotatedName(ctx, "backup-20260101120000", "test-stanza", singleRepo, env)
		Expect(found).To(BeNil())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(Equal(
			`cannot find backup "backup-20260101120000": catalog describes stanza "other-stanza" instead of "test-stanza"`,
		))
	})

	It("propagates command errors when pgbackrest exits non-zero", func(ctx SpecContext) {
		env := append(writeInfo(""), "EXIT_CODE=39", "STDERR_MSG=ERROR: [039]: invalid option")

		found, err := GetBackupByAnnotatedName(ctx, "backup-20260101120000", "test-stanza", singleRepo, env)
		Expect(found).To(BeNil())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exit status 39"))
	})
})
