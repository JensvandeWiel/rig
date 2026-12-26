package core_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

// What SQLite kept beside a database counts as part of its backup.
func TestKeepNewestCountsBackupsNotFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, stamp := range []string{"1", "2", "3", "4", "5", "6"} {
		for _, suffix := range []string{"", "-wal"} {
			if err := os.WriteFile(filepath.Join(dir, stamp+".sqlite"+suffix), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := core.KeepNewest(dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 10 || entries[0].Name() != "2.sqlite" {
		t.Errorf("%v %v", entries, err)
	}
}
