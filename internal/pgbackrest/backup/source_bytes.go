// Copyright The CloudNativePG Contributors
// SPDX-License-Identifier: Apache-2.0

package backup

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/command"
)

// SourceByteCounts describes the logical files contributed by each role.
type SourceByteCounts struct {
	Primary uint64
	Standby uint64
}

// SourceBytes accounts for newly backed up files using pgBackRest's finalized manifest.
// Monitoring failure does not invalidate a completed backup.
func (b *Command) SourceBytes(
	ctx context.Context,
	stanza string,
	completed catalog.PgbackrestBackup,
	env []string,
) (SourceByteCounts, error) {
	if completed.Info.Delta == nil {
		return SourceByteCounts{}, errors.New("pgBackRest catalog does not report logical delta bytes")
	}

	// pgBackRest uses the primary for all data when no standby was configured.
	if b.standbyPrimaryHost == "" {
		return SourceByteCounts{Primary: *completed.Info.Delta}, nil
	}

	if completed.Database.RepoKey < 1 || completed.ID == "" {
		return SourceByteCounts{}, errors.New("pgBackRest catalog did not identify the backup repository")
	}
	options, err := command.AppendCloudProviderOptionsFromConfiguration(
		ctx, []string{
			"repo-get", "--log-level-console=off", "--log-level-file=off",
			"--repo=" + strconv.Itoa(completed.Database.RepoKey), "--stanza=" + stanza,
		}, b.configuration,
	)
	if err != nil {
		return SourceByteCounts{}, err
	}
	options = append(options, path.Join("backup", stanza, completed.ID, "backup.manifest"))

	readCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(readCtx, "pgbackrest", options...) // #nosec G204
	cmd.Env = env
	manifest, err := cmd.StdoutPipe()
	if err != nil {
		return SourceByteCounts{}, err
	}
	if err := cmd.Start(); err != nil {
		return SourceByteCounts{}, err
	}
	counts, err := countManifestBytes(manifest)
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return SourceByteCounts{}, err
	}
	if waitErr != nil {
		return SourceByteCounts{}, fmt.Errorf("read completed pgBackRest backup manifest: %w", waitErr)
	}
	if counts.Primary+counts.Standby != *completed.Info.Delta {
		return SourceByteCounts{}, errors.New("backup manifest does not match catalog logical delta bytes")
	}
	return counts, nil
}

func countManifestBytes(manifest io.Reader) (SourceByteCounts, error) {
	var counts SourceByteCounts
	var section string
	var foundFiles, standby bool
	scanner := bufio.NewScanner(manifest)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		if line == "" {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if section == "[backup:option]" && key == "option-backup-standby" {
			standby = value == "true"
		}
		if section != "[target:file]" {
			continue
		}
		foundFiles = true
		var file struct {
			Size      *uint64 `json:"size"`
			Reference string  `json:"reference"`
		}
		if !found || json.Unmarshal([]byte(value), &file) != nil || file.Size == nil {
			return SourceByteCounts{}, errors.New("invalid target file in pgBackRest backup manifest")
		}
		if file.Reference != "" {
			continue
		}
		if isStandbySourceFile(key) {
			counts.Standby += *file.Size
		} else {
			counts.Primary += *file.Size
		}
	}
	if err := scanner.Err(); err != nil {
		return SourceByteCounts{}, err
	}
	if !standby || !foundFiles {
		return SourceByteCounts{}, errors.New("manifest does not describe a backup from standby")
	}
	return counts, nil
}

// Mirrors pgBackRest's backupProcessFilePrimary storage rule. The primary
// contributes pg_control and files outside the replicated data directories.
func isStandbySourceFile(name string) bool {
	if name == "pg_data/global/pg_control" {
		return false
	}
	for _, prefix := range []string{
		"pg_data/base/", "pg_data/global/", "pg_data/pg_xact/",
		"pg_data/pg_multixact/", "pg_tblspc/",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
