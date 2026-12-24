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

package restorer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"k8s.io/utils/ptr"
)

var _ = Describe("GetPgbackrestRestoreOptions", func() {
	var pluginConfig *pgbackrestApi.PgbackrestConfiguration
	pgDataDir := "/pg/data"
	backupName := "test-backup"
	stanza := "cluster-name"

	BeforeEach(func() {
		pluginConfig = &pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{
					Bucket:          "bucket-name",
					DestinationPath: "/",
				},
			},
		}
	})

	It("should generate correct arguments", func(ctx SpecContext) {
		command := NewRestoreCommand(pluginConfig, pgDataDir)

		options, err := command.GetPgbackrestRestoreOptions(ctx, backupName, stanza)

		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(
				And(
					ContainSubstring("--lock-path /controller/tmp/pgbackrest"),
					ContainSubstring("--repo1-type s3"),
					ContainSubstring("--repo1-s3-bucket bucket-name"),
					ContainSubstring("--repo1-path /"),
					ContainSubstring("--pg1-path %s", pgDataDir),
					ContainSubstring("--log-level-stderr warn"),
					ContainSubstring("--log-level-console off"),
					ContainSubstring("--stanza %s", stanza),
					ContainSubstring("restore --set %s", backupName),
					ContainSubstring("--type=preserve"),
				),
			)
	})

	It("should include options from the restore configuration", func(ctx SpecContext) {
		pluginConfig.Restore = &pgbackrestApi.DataRestoreConfiguration{
			AdditionalCommandArgs: []string{"--db-exclude=foo", "--db-include=bar"},
		}
		command := NewRestoreCommand(pluginConfig, pgDataDir)

		options, err := command.GetPgbackrestRestoreOptions(ctx, backupName, stanza)

		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(
				And(
					ContainSubstring("--db-exclude=foo"),
					ContainSubstring("--db-include=bar"),
				),
			)
	})

	It("should include job parallelism", func(ctx SpecContext) {
		jobs := int32(4)
		pluginConfig.Restore = &pgbackrestApi.DataRestoreConfiguration{
			Jobs: &jobs,
		}
		command := NewRestoreCommand(pluginConfig, pgDataDir)

		options, err := command.GetPgbackrestRestoreOptions(ctx, backupName, stanza)

		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(ContainSubstring("--process-max 4"))
	})
})

var _ = Describe("Restore recovery type", func() {
	It("leaves the recovery options chosen by the user in charge", func(ctx SpecContext) {
		command := NewRestoreCommand(&pgbackrestApi.PgbackrestConfiguration{
			Restore: &pgbackrestApi.DataRestoreConfiguration{
				AdditionalCommandArgs: []string{"--target-timeline=2"},
			},
		}, "/pg/data")

		options, err := command.GetPgbackrestRestoreOptions(ctx, "test-backup", "cluster-name")

		Expect(err).ToNot(HaveOccurred())
		Expect(options).ToNot(ContainElement("--type=preserve"))
	})
})

var _ = Describe("Restore with delta retries", func() {
	var pgData, calls string

	// fakePgbackrest logs each call and fails with exitCode the first `failures` times
	fakePgbackrest := func(failures, exitCode int) {
		binDir := GinkgoT().TempDir()
		calls = filepath.Join(binDir, "calls")
		script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\n[ $(wc -l < %q) -gt %d ] || exit %d\n",
			calls, calls, failures, exitCode)
		Expect(os.WriteFile(filepath.Join(binDir, "pgbackrest"), []byte(script), 0o700)).To(Succeed()) // #nosec G306
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	recordedCalls := func() []string {
		content, err := os.ReadFile(calls) // #nosec G304
		Expect(err).ToNot(HaveOccurred())
		return strings.Split(strings.TrimSpace(string(content)), "\n")
	}

	restore := func(ctx context.Context, restoreConfig *pgbackrestApi.DataRestoreConfiguration) error {
		command := NewRestoreCommand(&pgbackrestApi.PgbackrestConfiguration{Restore: restoreConfig}, pgData)
		command.retryDelay = 0
		return command.Restore(ctx, "test-backup", "cluster-name", os.Environ())
	}

	BeforeEach(func() {
		pgData = GinkgoT().TempDir()
	})

	It("retries with delta after a temporary failure", func(ctx SpecContext) {
		fakePgbackrest(1, 42)

		Expect(restore(ctx, nil)).To(Succeed())

		Expect(recordedCalls()).To(HaveLen(2))
		Expect(recordedCalls()[0]).ToNot(ContainSubstring("--delta"))
		Expect(recordedCalls()[1]).To(ContainSubstring("--delta"))
	})

	It("gives up after the configured number of retries", func(ctx SpecContext) {
		fakePgbackrest(10, 42)

		Expect(restore(ctx, nil)).To(MatchError(ContainSubstring("exit code 42")))

		Expect(recordedCalls()).To(HaveLen(1 + pgbackrestApi.DefaultDeltaRetries))
	})

	It("does not retry an invalid command line", func(ctx SpecContext) {
		fakePgbackrest(10, 31)

		Expect(restore(ctx, nil)).To(MatchError(ContainSubstring("Invalid option")))

		Expect(recordedCalls()).To(HaveLen(1))
	})

	It("does not retry when retries are disabled", func(ctx SpecContext) {
		fakePgbackrest(10, 42)

		Expect(restore(ctx, &pgbackrestApi.DataRestoreConfiguration{DeltaRetries: ptr.To(int32(0))})).ToNot(Succeed())

		Expect(recordedCalls()).To(HaveLen(1))
	})

	It("replaces a read-only postgresql.auto.conf", func(ctx SpecContext) {
		fakePgbackrest(0, 0)
		autoConf := filepath.Join(pgData, "postgresql.auto.conf")
		Expect(os.WriteFile(autoConf, []byte("work_mem = '1MB'\n"), 0o400)).To(Succeed())

		Expect(restore(ctx, nil)).To(Succeed())

		content, err := os.ReadFile(autoConf) // #nosec G304
		Expect(err).ToNot(HaveOccurred())
		Expect(string(content)).ToNot(ContainSubstring("work_mem"))
	})
})
