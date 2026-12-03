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

// Package command contains the utilities to interact with pgbackrest.
//
// This package is able to download the backup catalog, given an object store,
// and to find the required backup to recreate a cluster, given a certain point
// in time. It can also delete backups according to pgbackrest object store configuration and retention policies,
// and find the latest successful backup. This is useful to recovery from the last consistent state.
//
// A backup catalog is represented by the Catalog structure, and can be
// created using the NewCatalog function or by downloading it from an
// object store via GetBackupList. A backup catalog is just a sorted
// list of BackupInfo objects.
//
// We also have features to gather all the environment variables required
// for the pgbackrest utilities to work correctly.
//
// The functions which call the pgbackrest utilities (such as GetBackupList)
// require the environment variables to be passed, and the calling code is
// supposed gather them (i.e. via the EnvSetCloudCredentials) before calling
// them.
// A Kubernetes client is required to get the environment variables, as we
// need to download the content from the required secrets, but is not required
// to call pgbackrest.
package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
)

type queryTimeoutKey struct{}

// WithQueryTimeout returns a context that bounds every single `pgbackrest info` call made with it by d.
func WithQueryTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, queryTimeoutKey{}, d)
}

// QueryTimeout returns the timeout set by WithQueryTimeout, if any.
func QueryTimeout(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(queryTimeoutKey{}).(time.Duration)
	return d, ok
}

func executeQueryCommand(
	ctx context.Context,
	pgbackrestConfiguration *pgbackrestApi.PgbackrestConfiguration,
	stanza string,
	additionalOptions []string,
	env []string,
) (string, error) {
	//nolint:prealloc
	options := []string{"info", "--output", "json"}

	options, err := AppendCloudProviderOptionsFromConfiguration(ctx, options, pgbackrestConfiguration)
	if err != nil {
		return "", err
	}

	options, err = AppendLogOptionsFromConfiguration(ctx, options, pgbackrestConfiguration)
	if err != nil {
		return "", err
	}

	options = append(options, "--stanza", stanza)
	options = append(options, additionalOptions...)

	if timeout, ok := QueryTimeout(ctx); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	return runPgbackrest(ctx, env, options...)
}

// ErrBackupNotFound is returned when the requested backup is absent from the pgbackrest catalog.
var ErrBackupNotFound = errors.New("backup not found in the pgbackrest catalog")

// pgbackrestWaitDelay is a variable so that tests can shorten it.
var pgbackrestWaitDelay = 5 * time.Second

// runPgbackrest is a variable so that tests can replace the process start.
var runPgbackrest = func(ctx context.Context, env []string, args ...string) (string, error) {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest")

	var stdoutBuffer bytes.Buffer
	var stderrBuffer bytes.Buffer
	cmd := exec.CommandContext(ctx, "pgbackrest", args...) // #nosec G204
	cmd.Env = env
	cmd.Stdout = &stdoutBuffer
	cmd.Stderr = &stderrBuffer
	// A child that inherited stdout or stderr must not keep Run alive past the deadline.
	cmd.WaitDelay = pgbackrestWaitDelay
	if err := cmd.Run(); err != nil {
		contextLogger.Error(err,
			"Can't extract backup list",
			"command", "pgbackrest",
			"options", args,
			"stdout", stdoutBuffer.String(),
			"stderr", stderrBuffer.String())
		return "", err
	}

	return stdoutBuffer.String(), nil
}

// GetBackupList returns the catalog reading it from the object store
func GetBackupList(
	ctx context.Context,
	pgbackrestConfiguration *pgbackrestApi.PgbackrestConfiguration,
	stanza string,
	env []string,
) (*catalog.Catalog, error) {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest")

	rawJSON, err := executeQueryCommand(
		ctx,
		pgbackrestConfiguration,
		stanza,
		[]string{},
		env,
	)
	if err != nil {
		return nil, err
	}
	backupList, err := catalog.NewCatalogFromPgbackrestInfo(rawJSON)
	if err != nil {
		contextLogger.Error(err, "Can't parse pgbackrest output",
			"command", "pgbackrest info",
			"output", rawJSON)
		return nil, err
	}

	return backupList, nil
}

// GetBackupByAnnotatedName uses a name stored in an annotation to retrieve the backup.
// That's not something supported natively so all backups must be retrieved first.
// It returns the single-backup catalog (info --set) and the full catalog read before it.
func GetBackupByAnnotatedName(
	ctx context.Context,
	backupName string,
	stanza string,
	pgbackrestConfiguration *pgbackrestApi.PgbackrestConfiguration,
	env []string,
) (single, full *catalog.Catalog, err error) {
	contextLogger := log.FromContext(ctx)
	fullCatalog, err := GetBackupList(ctx, pgbackrestConfiguration, stanza, env)
	if err != nil {
		return nil, nil, err
	}
	backupID := fullCatalog.GetBackupIDFromAnnotatedName(backupName)
	if backupID == "" {
		contextLogger.Error(ErrBackupNotFound, "Can't find backup with name",
			"name", backupName)
		return nil, nil, fmt.Errorf("%w: %s", ErrBackupNotFound, backupName)
	}

	rawJSON, err := executeQueryCommand(
		ctx,
		pgbackrestConfiguration,
		stanza,
		[]string{"--set", backupID},
		env,
	)
	if err != nil {
		return nil, nil, err
	}

	contextLogger.Debug("raw backup pgbackrest object", "rawPgbackrestObject", rawJSON)

	singleCatalog, err := catalog.NewSingleBackupCatalogFromPgbackrestInfo(rawJSON)
	if err != nil {
		return nil, nil, err
	}
	// The backup can disappear between the two info calls.
	if len(singleCatalog.Backups) == 0 {
		return nil, nil, fmt.Errorf("%w: %s", ErrBackupNotFound, backupName)
	}

	return singleCatalog, fullCatalog, nil
}

// GetLatestBackup returns the latest executed backup
func GetLatestBackup(
	ctx context.Context,
	stanza string,
	pgbackrestConfiguration *pgbackrestApi.PgbackrestConfiguration,
	env []string,
) (*catalog.PgbackrestBackup, error) {
	contextLogger := log.FromContext(ctx)
	// Extracting the latest backup using pgbackrest info
	backupList, err := GetBackupList(ctx, pgbackrestConfiguration, stanza, env)
	if err != nil {
		// Proper logging already happened inside GetBackupList
		return nil, err
	}

	contextLogger.Debug("raw backup list object", "backupList", backupList)

	// We have just made a new backup, if the backup list is empty
	// something is going wrong in the cloud storage
	if len(backupList.Backups) == 0 {
		return nil, fmt.Errorf("no backup found on the remote object storage")
	}

	return backupList.LatestBackupInfo(), nil
}
