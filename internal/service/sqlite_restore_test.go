package service_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JensvandeWiel/rig/internal/service"
)

func TestRestoreSQLite(t *testing.T) {
	t.Parallel()
	root, store := t.TempDir(), t.TempDir()
	database := filepath.Join(root, "database", "database.sqlite")
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(database, "old")
	write(database+"-wal", "old log")
	backup := filepath.Join(store, "one.sqlite")
	// Without the backup, what is there stays.
	if err := service.RestoreSQLite(root, backup); err == nil {
		t.Fatal("restored what is not there")
	}
	write(backup, "new")
	if err := service.RestoreSQLite(root, backup); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(database); err != nil || string(got) != "new" {
		t.Errorf("database %q %v", got, err)
	}
	if _, err := os.Stat(database + "-wal"); err == nil {
		t.Error("the old log is still there")
	}
	// A link of the repository is not written through.
	outside := filepath.Join(store, "outside")
	write(outside, "mine")
	if err := os.Remove(database); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, database); err != nil {
		t.Fatal(err)
	}
	if err := service.RestoreSQLite(root, backup); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "mine" {
		t.Errorf("outside %q %v", got, err)
	}
}
