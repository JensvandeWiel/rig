package cmd_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

func (s *session) replaced(t *testing.T) core.Replaced {
	t.Helper()
	var out core.Replaced
	if err := json.Unmarshal(s.stdout.Bytes(), &out); err != nil {
		t.Fatalf("%v in %q", err, &s.stdout)
	}
	return out
}

func TestDatabaseCommands(t *testing.T) {
	t.Parallel()
	s := committed(t)
	// Nothing is set up yet.
	s.expect(t, 2, "", "db", "reset")
	s.up(t)

	s.expect(t, 0, "", "db", "snapshot")
	s.expect(t, 2, "", "db", "snapshot", "No Name")
	s.expect(t, 2, "", "db", "restore", "nope")
	s.expect(t, 2, "", "db", "restore", "../../etc/passwd")

	s.runner.ran = nil
	s.expect(t, 0, "", "db", "reset", "--json")
	backup := s.replaced(t).Backup
	if data, err := os.ReadFile(backup); err != nil || string(data) != "shop" {
		t.Errorf("backup %q: %q %v", backup, data, err)
	}
	if !slices.Contains(s.runner.ran, "php artisan migrate --seed") {
		t.Errorf("ran %q", s.runner.ran)
	}
	// The processes that ran are started again.
	if len(s.daemon.stopped) == 0 || len(s.daemon.env) == 0 {
		t.Errorf("stopped %v", s.daemon.stopped)
	}

	// The last backup, and then by name; each restore keeps what it replaces.
	s.expect(t, 0, "", "db", "restore", "--json")
	if got := s.replaced(t); got.From != backup || got.Backup == backup || got.Backup == "" {
		t.Errorf("restored %+v", got)
	}
	s.expect(t, 0, "", "db", "restore", strings.TrimSuffix(filepath.Base(backup), ".dump"), "--json")
	if got := s.replaced(t).From; got != backup {
		t.Errorf("restored %q", got)
	}
	// Only the newest five stay.
	for range 5 {
		s.expect(t, 0, "", "db", "reset")
	}
	entries, err := os.ReadDir(filepath.Dir(backup))
	if err != nil || len(entries) != 5 {
		t.Errorf("%d backups, %v", len(entries), err)
	}

	// Without a migration a reset would only empty the database.
	toml := filepath.Join(s.options.Dir, "rig.toml")
	data, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	s.write(t, "rig.toml", strings.Replace(string(data), `mode = "process"`, `mode = "off"`, 1))
	s.expect(t, 0, "", "lock")
	s.options.Interactive = func() bool { return true }
	s.expect(t, 0, "y\n", "approve")
	s.expect(t, 2, "", "db", "reset")
	if !strings.Contains(s.stderr.String(), "env.mode off") {
		t.Errorf("said %q", &s.stderr)
	}
	s.write(t, "rig.toml", string(data))
	s.expect(t, 0, "", "lock")
	s.expect(t, 0, "y\n", "approve")

	// A removed worktree's backup loads by its slug.
	s.expect(t, 0, "", "wt", "add", "one")
	s.expect(t, 0, "", "wt", "rm", "one")
	s.expect(t, 0, "", "db", "restore", "one", "--json")
	if got := s.replaced(t).From; filepath.Base(filepath.Dir(got)) != "one" {
		t.Errorf("restored %q", got)
	}
}
