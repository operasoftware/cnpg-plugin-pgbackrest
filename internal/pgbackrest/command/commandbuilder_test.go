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

package command

import (
	"context"
	"fmt"
	"strings"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/testutil"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("pgbackrestWalRestoreOptions", func() {
	var storageConf *pgbackrestApi.PgbackrestConfiguration
	BeforeEach(func() {
		storageConf = &pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{
					Bucket:          "bucket-name",
					DestinationPath: "/",
				},
			},
		}
	})

	It("should generate correct arguments without the wal stanza", func(ctx SpecContext) {
		options, err := CloudWalRestoreOptions(ctx, storageConf, "test-cluster", "/var/lib/postgres/pgdata")
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(
				Equal(
					"--repo1-type s3 --repo1-s3-bucket bucket-name --repo1-path / --pg1-path /var/lib/postgres/pgdata --log-level-stderr warn --log-level-console off --stanza test-cluster --log-level-file off",
				))
	})

	It("should pass --log-level-file exactly once", func(ctx SpecContext) {
		options, err := CloudWalRestoreOptions(ctx, storageConf, "test-cluster", "/var/lib/postgres/pgdata")
		Expect(err).ToNot(HaveOccurred())
		Expect(testutil.CountOption(options, "--log-level-file")).To(Equal(1))
		Expect(strings.Join(options, " ")).To(ContainSubstring("--log-level-file off"))
	})

	DescribeTable("should keep the --log-level-file of restoreAdditionalCommandArgs instead of the default",
		func(ctx SpecContext, userArgs []string, expectedTail string) {
			storageConf.Wal = &pgbackrestApi.WalBackupConfiguration{
				RestoreAdditionalCommandArgs: userArgs,
			}
			options, err := CloudWalRestoreOptions(ctx, storageConf, "test-cluster", "/var/lib/postgres/pgdata")
			Expect(err).ToNot(HaveOccurred())
			Expect(testutil.CountOption(options, "--log-level-file")).To(Equal(1))
			Expect(strings.Join(options, " ")).To(Equal(
				"--repo1-type s3 --repo1-s3-bucket bucket-name --repo1-path / --pg1-path /var/lib/postgres/pgdata " +
					"--log-level-stderr warn --log-level-console off --stanza test-cluster " + expectedTail))
		},
		Entry("two-element spelling", []string{"--log-level-file", "debug"}, "--log-level-file debug"),
		Entry("equals spelling", []string{"--log-level-file=debug"}, "--log-level-file=debug"),
		Entry("two-element spelling with a value used by another option",
			[]string{"--log-level-file", "warn"}, "--log-level-file warn"),
	)

	It("should honor configured stderr log level", func(ctx SpecContext) {
		storageConf.Log = &pgbackrestApi.LogConfiguration{
			LevelStderr: "trace",
		}
		options, err := CloudWalRestoreOptions(ctx, storageConf, "test-cluster", "/var/lib/postgres/pgdata")
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(ContainSubstring("--log-level-stderr trace --log-level-console off --stanza test-cluster --log-level-file off"))
	})

	It("should generate correct arguments", func(ctx SpecContext) {
		extraOptions := []string{"--protocol-timeout=60"}
		storageConf.Wal = &pgbackrestApi.WalBackupConfiguration{
			RestoreAdditionalCommandArgs: extraOptions,
		}
		options, err := CloudWalRestoreOptions(ctx, storageConf, "test-cluster", "/var/lib/postgres/pgdata")
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(
				Equal(
					"--repo1-type s3 --repo1-s3-bucket bucket-name --repo1-path / --pg1-path /var/lib/postgres/pgdata --log-level-stderr warn --log-level-console off --stanza test-cluster --protocol-timeout=60 --log-level-file off",
				))
	})
})

var _ = Describe("appendLogOptions", func() {
	It("should use the default log levels when no log configuration is provided", func(ctx SpecContext) {
		config := &pgbackrestApi.PgbackrestConfiguration{}
		options, err := appendLogOptions(ctx, nil, config)
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(Equal("--log-level-stderr warn --log-level-console off --log-level-file off"))
	})

	It("should honor the configured stderr log level while keeping console off", func(ctx SpecContext) {
		config := &pgbackrestApi.PgbackrestConfiguration{
			Log: &pgbackrestApi.LogConfiguration{
				LevelStderr: "debug",
			},
		}
		options, err := appendLogOptions(ctx, nil, config)
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(Equal("--log-level-stderr debug --log-level-console off --log-level-file off"))
	})

	It("should default to warn when log configuration is present but levelStderr is empty", func(ctx SpecContext) {
		config := &pgbackrestApi.PgbackrestConfiguration{
			Log: &pgbackrestApi.LogConfiguration{},
		}
		options, err := appendLogOptions(ctx, nil, config)
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(Equal("--log-level-stderr warn --log-level-console off --log-level-file off"))
	})

	It("should default to warn when configuration is nil", func(ctx SpecContext) {
		options, err := appendLogOptions(ctx, nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(Equal("--log-level-stderr warn --log-level-console off --log-level-file off"))
	})

	It("should build the info command with --log-level-file exactly once", func(ctx SpecContext) {
		options, err := AppendLogOptionsFromConfiguration(ctx, []string{"info", "--output", "json"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(testutil.CountOption(options, "--log-level-file")).To(Equal(1))
	})

	DescribeTable("should not add --log-level-file when it is already present",
		func(existing ...string) {
			options, err := appendLogOptions(context.Background(), existing, nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(testutil.CountOption(options, "--log-level-file")).To(Equal(1))
			Expect(options).To(ContainElements(existing))
		},
		Entry("two-element spelling", "--log-level-file", "debug"),
		Entry("equals spelling", "--log-level-file=debug"),
	)

	DescribeTable("should accept all supported stderr log levels",
		func(level string) {
			config := &pgbackrestApi.PgbackrestConfiguration{
				Log: &pgbackrestApi.LogConfiguration{
					LevelStderr: level,
				},
			}
			options, err := appendLogOptions(context.Background(), nil, config)
			Expect(err).ToNot(HaveOccurred())
			Expect(strings.Join(options, " ")).
				To(Equal(fmt.Sprintf("--log-level-stderr %s --log-level-console off --log-level-file off", level)))
		},
		Entry("off", "off"),
		Entry("error", "error"),
		Entry("warn", "warn"),
		Entry("info", "info"),
		Entry("detail", "detail"),
		Entry("debug", "debug"),
		Entry("trace", "trace"),
	)
})

var _ = Describe("PgbackrestRetention", func() {
	var config *pgbackrestApi.PgbackrestConfiguration
	var history int32 = 8
	retention := pgbackrestApi.PgbackrestRetention{
		Archive:     5,
		ArchiveType: "full",
		Full:        6,
		FullType:    "count",
		Diff:        7,
		History:     &history,
	}
	BeforeEach(func() {
		config = &pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{
					Retention: &retention,
				},
			},
		}
	})

	It("should generate correct argument list for retention policy", func(ctx SpecContext) {
		var empty []string
		options, err := AppendRetentionOptionsFromConfiguration(ctx, empty, config)
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.Join(options, " ")).
			To(
				And(
					ContainSubstring("--repo1-retention-archive-type full"),
					ContainSubstring("--repo1-retention-full-type count"),
					ContainSubstring("--repo1-retention-archive 5"),
					ContainSubstring("--repo1-retention-full 6"),
					ContainSubstring("--repo1-retention-diff 7"),
					ContainSubstring("--repo1-retention-history 8"),
				))
	})
})
