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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	fullInfoJSON = `[{"name":"main","backup":[
		{"label":"20250101-000000F","annotation":{"cnpg-backup-name":"backup-1"}},
		{"label":"20250102-000000F","annotation":{"cnpg-backup-name":"backup-2"}}]}]`
	singleInfoJSON = `[{"name":"main","backup":[
		{"label":"20250102-000000F","annotation":{"cnpg-backup-name":"backup-2"}}]}]`
	emptyInfoJSON = `[{"name":"main","backup":[]}]`
)

var _ = Describe("GetBackupByAnnotatedName", func() {
	var (
		cfg   *pgbackrestApi.PgbackrestConfiguration
		calls int
	)

	BeforeEach(func() {
		cfg = &pgbackrestApi.PgbackrestConfiguration{
			Repositories: []pgbackrestApi.PgbackrestRepository{
				{Bucket: "bucket-name", DestinationPath: "/"},
			},
		}
		calls = 0
		original := runPgbackrest
		DeferCleanup(func() { runPgbackrest = original })
	})

	stub := func(single string) {
		runPgbackrest = func(_ context.Context, _ []string, args ...string) (string, error) {
			calls++
			for _, a := range args {
				if a == "--set" {
					return single, nil
				}
			}
			return fullInfoJSON, nil
		}
	}

	It("returns ErrBackupNotFound when the name is absent from the full list", func() {
		stub(singleInfoJSON)
		single, full, err := GetBackupByAnnotatedName(context.Background(), "missing", "main", cfg, nil)
		Expect(err).To(MatchError(ErrBackupNotFound))
		Expect(single).To(BeNil())
		Expect(full).To(BeNil())
	})

	It("returns ErrBackupNotFound when the backup disappears before info --set", func() {
		stub(emptyInfoJSON)
		single, full, err := GetBackupByAnnotatedName(context.Background(), "backup-2", "main", cfg, nil)
		Expect(err).To(MatchError(ErrBackupNotFound))
		Expect(single).To(BeNil())
		Expect(full).To(BeNil())
	})

	It("returns both catalogs with exactly two pgbackrest calls", func() {
		stub(singleInfoJSON)
		single, full, err := GetBackupByAnnotatedName(context.Background(), "backup-2", "main", cfg, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(single.Backups).To(HaveLen(1))
		Expect(full.Backups).To(HaveLen(2))
		Expect(calls).To(Equal(2))
	})

	It("asks info --set for the ID of the named backup", func() {
		var setArgs []string
		runPgbackrest = func(_ context.Context, _ []string, args ...string) (string, error) {
			calls++
			if idx := slices.Index(args, "--set"); idx >= 0 {
				setArgs = args[idx:]
				return singleInfoJSON, nil
			}
			return fullInfoJSON, nil
		}

		_, _, err := GetBackupByAnnotatedName(context.Background(), "backup-2", "main", cfg, nil)

		Expect(err).ToNot(HaveOccurred())
		Expect(setArgs).To(Equal([]string{"--set", "20250102-000000F"}))
	})

	It("returns the error of info --set", func() {
		setErr := errors.New("info --set failed")
		runPgbackrest = func(_ context.Context, _ []string, args ...string) (string, error) {
			calls++
			if slices.Contains(args, "--set") {
				return "", setErr
			}
			return fullInfoJSON, nil
		}

		single, full, err := GetBackupByAnnotatedName(context.Background(), "backup-2", "main", cfg, nil)

		Expect(err).To(MatchError(setErr))
		Expect(single).To(BeNil())
		Expect(full).To(BeNil())
		Expect(calls).To(Equal(2))
	})

	Context("with a query timeout", func() {
		const timeout = 300 * time.Millisecond

		// sleepy answers like pgbackrest after sleeping the given time on each call, unless the context ends first.
		sleepy := func(sleeps ...time.Duration) {
			runPgbackrest = func(ctx context.Context, _ []string, args ...string) (string, error) {
				sleep := sleeps[calls]
				calls++
				select {
				case <-time.After(sleep):
				case <-ctx.Done():
					return "", ctx.Err()
				}
				if slices.Contains(args, "--set") {
					return singleInfoJSON, nil
				}
				return fullInfoJSON, nil
			}
		}

		It("gives each info call its own time budget", func() {
			sleepy(200*time.Millisecond, 200*time.Millisecond)
			ctx := WithQueryTimeout(context.Background(), timeout)

			_, _, err := GetBackupByAnnotatedName(ctx, "backup-2", "main", cfg, nil)

			Expect(err).ToNot(HaveOccurred())
			Expect(calls).To(Equal(2))
		})

		It("fails when one info call takes longer than the timeout", func() {
			sleepy(200*time.Millisecond, 2*timeout)
			ctx := WithQueryTimeout(context.Background(), timeout)

			_, _, err := GetBackupByAnnotatedName(ctx, "backup-2", "main", cfg, nil)

			Expect(err).To(MatchError(context.DeadlineExceeded))
		})

		It("starts every pgbackrest call with a deadline of the configured timeout", func() {
			const queryTimeout = 5 * time.Minute
			var deadlines []time.Time
			runPgbackrest = func(ctx context.Context, _ []string, args ...string) (string, error) {
				deadline, ok := ctx.Deadline()
				Expect(ok).To(BeTrue())
				deadlines = append(deadlines, deadline)
				if slices.Contains(args, "--set") {
					return singleInfoJSON, nil
				}
				return fullInfoJSON, nil
			}

			_, _, err := GetBackupByAnnotatedName(
				WithQueryTimeout(context.Background(), queryTimeout), "backup-2", "main", cfg, nil)

			Expect(err).ToNot(HaveOccurred())
			Expect(deadlines).To(HaveLen(2))
			for _, deadline := range deadlines {
				Expect(time.Until(deadline)).To(BeNumerically("<=", queryTimeout))
				Expect(time.Until(deadline)).To(BeNumerically(">", queryTimeout-time.Minute))
			}
		})

		It("adds no deadline when the caller sets no timeout", func() {
			hasDeadline := false
			runPgbackrest = func(ctx context.Context, _ []string, _ ...string) (string, error) {
				_, hasDeadline = ctx.Deadline()
				return fullInfoJSON, nil
			}

			_, err := GetBackupList(context.Background(), cfg, "main", nil)

			Expect(err).ToNot(HaveOccurred())
			Expect(hasDeadline).To(BeFalse())
		})

		It("is carried by the context", func() {
			_, ok := QueryTimeout(context.Background())
			Expect(ok).To(BeFalse())

			got, ok := QueryTimeout(WithQueryTimeout(context.Background(), timeout))
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(timeout))
		})
	})

	It("returns soon after the deadline even when a child keeps the output open", func() {
		original := pgbackrestWaitDelay
		pgbackrestWaitDelay = 200 * time.Millisecond
		DeferCleanup(func() { pgbackrestWaitDelay = original })

		dir := GinkgoT().TempDir()
		script := "#!/bin/sh\nsleep 6 &\nsleep 6\n"
		Expect(os.WriteFile(filepath.Join(dir, "pgbackrest"), []byte(script), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		// The deadline leaves room for the first start of a fresh script, which macOS may scan.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		started := time.Now()
		_, err := runPgbackrest(ctx, os.Environ(), "info")

		Expect(err).To(HaveOccurred())
		Expect(time.Since(started)).To(BeNumerically("<", 3*time.Second))
	})

	It("does not start the default runner with an already cancelled context", func() {
		dir := GinkgoT().TempDir()
		marker := filepath.Join(dir, "started")
		script := "#!/bin/sh\ntouch " + marker + "\n"
		Expect(os.WriteFile(filepath.Join(dir, "pgbackrest"), []byte(script), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := runPgbackrest(ctx, os.Environ(), "info")
		Expect(err).To(MatchError(context.Canceled))
		Expect(marker).ToNot(BeAnExistingFile())
	})
})
