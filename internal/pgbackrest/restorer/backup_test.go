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
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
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

var _ = Describe("Restore of postgresql.auto.conf", func() {
	var pgData string

	BeforeEach(func() {
		pgData = GinkgoT().TempDir()
		binDir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(binDir, "pgbackrest"), []byte("#!/bin/sh\n"), 0o700)).To(Succeed()) // #nosec G306
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	})

	It("replaces a read-only postgresql.auto.conf", func(ctx SpecContext) {
		autoConf := filepath.Join(pgData, "postgresql.auto.conf")
		Expect(os.WriteFile(autoConf, []byte("work_mem = '1MB'\n"), 0o400)).To(Succeed())

		command := NewRestoreCommand(&pgbackrestApi.PgbackrestConfiguration{}, pgData)
		Expect(command.Restore(ctx, "test-backup", "cluster-name", os.Environ())).To(Succeed())

		content, err := os.ReadFile(autoConf) // #nosec G304
		Expect(err).ToNot(HaveOccurred())
		Expect(string(content)).ToNot(ContainSubstring("work_mem"))
	})
})
