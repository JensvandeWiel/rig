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

func (s *session) removed(t *testing.T) core.Removed {
	t.Helper()
	var out core.Removed
	if err := json.Unmarshal(s.stdout.Bytes(), &out); err != nil {
		t.Fatalf("%v in %q", err, &s.stdout)
	}
	return out
}

func TestWorktreeRemove(t *testing.T) {
	t.Parallel()
	s := committed(t)
	s.up(t)
	s.expect(t, 0, "", "wt", "add", "feature/billing")
	main := s.options.Dir
	added := filepath.Join(filepath.Dir(main), "shop-billing")

	s.expect(t, 2, "", "wt", "rm", "main")
	s.expect(t, 2, "", "wt", "rm", "nope")
	s.options.Dir = added
	s.expect(t, 2, "", "wt", "rm", "billing")
	s.options.Dir = main

	// Work that is in no commit stays.
	unsaved := filepath.Join(added, "notes.txt")
	if err := os.WriteFile(unsaved, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.expect(t, 2, "", "wt", "rm", "billing")
	if !strings.Contains(s.stderr.String(), "notes.txt") || len(s.dropped) != 0 {
		t.Errorf("said %q, dropped %v", &s.stderr, s.dropped)
	}
	if err := os.Remove(unsaved); err != nil {
		t.Fatal(err)
	}
	s.expect(t, 0, "", "wt", "rm", "billing", "--json")
	backup := s.removed(t).Backup
	if data, err := os.ReadFile(backup); err != nil || string(data) != "shop__billing" {
		t.Errorf("backup %q: %q %v", backup, data, err)
	}
	if !slices.Equal(s.dropped, []string{"shop__billing"}) {
		t.Errorf("dropped %v", s.dropped)
	}
	if _, err := os.Stat(added); err == nil {
		t.Error("the folder is still there")
	}
	// The branch stays, and its slug is free again.
	s.expect(t, 0, "", "wt", "add", "feature/billing")
	s.expect(t, 0, "", "wt", "ls")
	if !strings.Contains(s.stdout.String(), "shop-billing") {
		t.Errorf("list %q", &s.stdout)
	}
}

// A worktree that git made again at the same path is another one: the data of
// the first stays its own until it is pruned.
func TestAPathThatIsTakenAgain(t *testing.T) {
	t.Parallel()
	s := committed(t)
	s.up(t)
	main := s.options.Dir
	s.expect(t, 0, "", "wt", "add", "stale")
	path := filepath.Join(filepath.Dir(main), "shop-stale")
	s.git(t, "worktree", "remove", "--force", path)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	s.git(t, "worktree", "add", path, "stale")
	s.options.Dir = path
	s.up(t)
	s.options.Dir = main
	s.expect(t, 0, "", "wt", "prune")
	if !slices.Equal(s.dropped, []string{"shop__stale"}) {
		t.Errorf("dropped %v", s.dropped)
	}
}

func TestWorktreePrune(t *testing.T) {
	t.Parallel()
	s := committed(t)
	s.up(t)
	s.expect(t, 0, "", "wt", "add", "one")
	s.expect(t, 0, "", "wt", "add", "two")
	parent := filepath.Dir(s.options.Dir)
	s.expect(t, 0, "", "wt", "prune")
	if len(s.dropped) != 0 {
		t.Fatalf("dropped %v", s.dropped)
	}
	// One is moved by git, and one removed behind rig's back.
	s.git(t, "worktree", "move", filepath.Join(parent, "shop-one"), filepath.Join(parent, "elsewhere"))
	if err := os.RemoveAll(filepath.Join(parent, "shop-two")); err != nil {
		t.Fatal(err)
	}
	s.expect(t, 0, "", "wt", "prune")
	if !slices.Equal(s.dropped, []string{"shop__two"}) || !strings.Contains(s.stdout.String(), "Its database is in ") {
		t.Errorf("dropped %v, said %q", s.dropped, &s.stdout)
	}
	if len(s.writing) != 0 {
		t.Errorf("backed up while %v ran", s.writing)
	}
}
