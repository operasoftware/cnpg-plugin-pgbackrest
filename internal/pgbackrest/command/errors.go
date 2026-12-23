/*
Copyright The CloudNativePG Contributors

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
	"slices"
)

// pgBackRest exit codes, see src/build/error/error.yaml in pgBackRest.
const (
	errorCodeOptionInvalid       = 31
	errorCodeOptionInvalidValue  = 32
	errorCodeOptionRequired      = 37
	errorCodePgRunning           = 38
	errorCodeProtocol            = 39
	errorCodePathNotEmpty        = 40
	errorCodeFileOpen            = 41
	errorCodeFileRead            = 42
	errorCodeParamRequired       = 43
	errorCodeArchiveMismatch     = 44
	errorCodeVersionNotSupported = 46
	errorCodeCommandInvalid      = 48
	errorCodeHostConnect         = 49
	errorCodeLockAcquire         = 50
	errorCodeBackupMismatch      = 51
	errorCodeDbMismatch          = 58
	errorCodeStop                = 62
	errorCodeTerm                = 63
	errorCodeFileWrite           = 64
	errorCodeFeatureNotSupported = 67
	errorCodeBackupSetInvalid    = 75
	errorCodeTablespaceMap       = 76
	errorCodeLinkMap             = 78
	errorCodeArchiveTimeout      = 82
	errorCodeCrypto              = 95
	errorCodeParamInvalid        = 96
	errorCodeRepoInvalid         = 103
)

// errorDescriptions are the human descriptions of the error codes
var errorDescriptions = map[int]string{
	errorCodeOptionInvalid:       "Invalid option",
	errorCodeOptionInvalidValue:  "Invalid option value",
	errorCodeOptionRequired:      "Missing required option",
	errorCodePgRunning:           "PostgreSQL is running",
	errorCodeProtocol:            "Protocol error",
	errorCodePathNotEmpty:        "Destination path is not empty",
	errorCodeFileOpen:            "Unable to open file",
	errorCodeFileRead:            "Unable to read file",
	errorCodeParamRequired:       "Missing required parameter",
	errorCodeArchiveMismatch:     "Archive does not match the database",
	errorCodeVersionNotSupported: "PostgreSQL version not supported",
	errorCodeCommandInvalid:      "Invalid command",
	errorCodeHostConnect:         "Unable to connect to host",
	errorCodeLockAcquire:         "Unable to acquire lock",
	errorCodeBackupMismatch:      "Backup does not match the database",
	errorCodeDbMismatch:          "Database mismatch",
	errorCodeStop:                "Stop requested",
	errorCodeTerm:                "Terminated",
	errorCodeFileWrite:           "Unable to write file",
	errorCodeFeatureNotSupported: "Feature not supported",
	errorCodeBackupSetInvalid:    "Invalid backup set",
	errorCodeTablespaceMap:       "Invalid tablespace mapping",
	errorCodeLinkMap:             "Invalid link mapping",
	errorCodeArchiveTimeout:      "Archive timeout",
	errorCodeCrypto:              "Encryption error",
	errorCodeParamInvalid:        "Invalid parameter",
	errorCodeRepoInvalid:         "Invalid repository",
}

// argumentErrorCodes are returned when the command line itself is wrong
var argumentErrorCodes = []int{
	errorCodeOptionInvalid,
	errorCodeOptionInvalidValue,
	errorCodeOptionRequired,
	errorCodeParamRequired,
	errorCodeCommandInvalid,
	errorCodeParamInvalid,
}

// permanentErrorCodes are failures that running the same command again cannot fix
var permanentErrorCodes = []int{
	errorCodePgRunning,
	errorCodePathNotEmpty,
	errorCodeArchiveMismatch,
	errorCodeVersionNotSupported,
	errorCodeBackupMismatch,
	errorCodeDbMismatch,
	errorCodeStop,
	errorCodeTerm,
	errorCodeFeatureNotSupported,
	errorCodeBackupSetInvalid,
	errorCodeTablespaceMap,
	errorCodeLinkMap,
	errorCodeRepoInvalid,
}

// IsInvalidArgumentExitCode returns true when pgbackrest rejected its command line
func IsInvalidArgumentExitCode(exitCode int) bool {
	return slices.Contains(argumentErrorCodes, exitCode)
}

// CloudRestoreError is raised when pgbackrest restore fails
type CloudRestoreError struct {
	// The exit code returned by pgbackrest
	ExitCode int
}

// Error implements the error interface
func (err *CloudRestoreError) Error() string {
	msg, ok := errorDescriptions[err.ExitCode]
	if !ok {
		msg = "Generic failure"
	}

	return fmt.Sprintf("%s (exit code %v)", msg, err.ExitCode)
}

// IsRetriable returns true whether the error may be temporary, and
// it could be a good idea to retry the restore
func (err *CloudRestoreError) IsRetriable() bool {
	return !IsInvalidArgumentExitCode(err.ExitCode) && !slices.Contains(permanentErrorCodes, err.ExitCode)
}

// UnmarshalPgbackrestRestoreExitCode returns the correct error
// for a certain pgbackrest exit code
func UnmarshalPgbackrestRestoreExitCode(_ context.Context, exitCode int) error {
	if exitCode == 0 {
		return nil
	}

	return &CloudRestoreError{ExitCode: exitCode}
}
