package core_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/service"
)

// Replacing a snapshot that fails leaves the old one.
func TestAFailedSnapshotKeepsTheOldOne(t *testing.T) {
	t.Parallel()
	app := core.New(core.Deps{BackupSQLite: service.BackupSQLite})
	root, file := t.TempDir(), filepath.Join(t.TempDir(), "snapshots", "default.sqlite")
	database := filepath.Join(root, "database", "database.sqlite")
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(database, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := core.SaveSQLite(app, root, file); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(database); err != nil {
		t.Fatal(err)
	}
	if err := core.SaveSQLite(app, root, file); err == nil {
		t.Fatal("saved a database that is not there")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "data" {
		t.Errorf("snapshot %q %v", got, err)
	}
}
