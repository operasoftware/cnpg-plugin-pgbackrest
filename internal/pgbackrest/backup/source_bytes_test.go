// Copyright The CloudNativePG Contributors
// SPDX-License-Identifier: Apache-2.0

package backup

import (
	"strings"
	"testing"
)

func TestCountManifestBytes(t *testing.T) {
	manifest := `[backup:option]
option-backup-standby=true

[target:file]
pg_data/base/1/100={"size":1000,"repo-size":200}
pg_data/base/1/101={"size":2000,"reference":"20261226-222958F"}
pg_data/global/42={"size":12}
pg_data/global/pg_control={"size":8192}
pg_data/pg_xact/0000={"size":16}
pg_data/pg_multixact/offsets/0000={"size":8}
pg_data/backup_label={"size":42}
pg_data/PG_VERSION={"size":3}
pg_tblspc/16384/PG_18_202506291/1/16384={"size":64}
[target:file:default]
group="postgres"
`
	got, err := countManifestBytes(strings.NewReader(manifest))
	want := SourceByteCounts{Primary: 8237, Standby: 1100}
	if err != nil || got != want {
		t.Fatalf("accounting = %+v, %v, want %+v", got, err, want)
	}
	invalidManifests := []string{
		strings.Replace(manifest, "option-backup-standby=true", "option-backup-standby=false", 1),
		strings.Replace(manifest, `{"size":3}`, `{"repo-size":1}`, 1),
		"[backup:option]\noption-backup-standby=true\n",
	}
	for _, invalid := range invalidManifests {
		if _, err := countManifestBytes(strings.NewReader(invalid)); err == nil {
			t.Fatal("expected an accounting error for an incomplete or non-standby manifest")
		}
	}
}
