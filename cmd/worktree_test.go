package cmd_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/execx"
)

func (s *session) git(t *testing.T, args ...string) {
	t.Helper()
	args = append([]string{"-c", "user.name=rig", "-c", "user.email=rig@localhost"}, args...)
	if _, err := (execx.Runner{}).Output(t.Context(), s.options.Dir, "git", args...); err != nil {
		t.Fatal(err)
	}
}

// committed is a session on a project whose rig.toml is committed.
func committed(t *testing.T) *session {
	t.Helper()
	s := newSession(t)
	s.write(t, ".env.example", "APP_KEY=\nDB_CONNECTION=pgsql\n")
	s.write(t, ".gitignore", ".env\n")
	s.expect(t, 0, "", "init")
	// As on a machine that has it set: a new checkout gets other line endings.
	s.git(t, "config", "core.autocrlf", "true")
	s.git(t, "add", "-A")
	s.git(t, "commit", "-q", "-m", "start")
	s.expect(t, 0, "y\n", "approve")
	return s
}

func TestWorktrees(t *testing.T) {
	t.Parallel()
	s := committed(t)
	s.write(t, ".env", "APP_KEY=set\nSECRET=1\n# rig:begin\nDB_PASSWORD=\"of-main\"\n# rig:end\n")
	main := s.options.Dir
	s.up(t)

	s.runner.ran = nil
	s.expect(t, 0, "", "wt", "add", "feature/billing")
	added := filepath.Join(filepath.Dir(main), "shop-billing")
	if !strings.Contains(s.stdout.String(), "feature/billing is up in ") {
		t.Errorf("output %q", &s.stdout)
	}
	// Its own database is new, so it is seeded.
	if ran := strings.Join(s.runner.ran, ";"); !strings.Contains(ran, "php artisan migrate --seed") {
		t.Errorf("ran %q", ran)
	}
	copied := filepath.Join(added, ".env")
	data, err := os.ReadFile(copied)
	if err != nil || !strings.Contains(string(data), "SECRET=1") {
		t.Fatalf(".env was not copied: %q %v", data, err)
	}
	// The other checkout's keys are not.
	if strings.Contains(string(data), "of-main") {
		t.Errorf("copied %q", data)
	}
	if info, statErr := os.Stat(copied); statErr != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the copied .env can be read by others: %v", statErr)
	}

	s.expect(t, 0, "", "wt", "ls")
	if got := s.stdout.String(); strings.Count(got, "port ") != 2 || !strings.Contains(got, "feature/billing") {
		t.Errorf("list %q", got)
	}
	for _, name := range []string{"billing", "feature/billing", "shop-billing"} {
		s.expect(t, 0, "", "wt", "cd", name)
		if got := strings.TrimSpace(s.stdout.String()); !strings.HasSuffix(got, "/shop-billing") {
			t.Errorf("cd %s: %q", name, got)
		}
	}
	s.expect(t, 2, "", "wt", "cd", "nope")

	// Its variables are its own.
	s.options.Dir = added
	s.expect(t, 0, "", "env")
	if got := s.stdout.String(); !strings.Contains(got, "shop__billing") {
		t.Errorf("environment %q", got)
	}
}

func TestWorktreeAddRefuses(t *testing.T) {
	t.Parallel()
	s := committed(t)
	for _, branch := range []string{"--detach", "a..b", "-f"} {
		s.expect(t, 2, "", "wt", "add", "--", branch)
	}
	// What a repository links to is not copied.
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.options.Dir, ".env")); err != nil {
		t.Fatal(err)
	}
	s.expect(t, 2, "", "wt", "add", "linked")
}

func TestHook(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 0, "", "hook", "zsh")
	if !strings.Contains(s.stdout.String(), "rig() {") {
		t.Errorf("hook %q", &s.stdout)
	}
	s.expect(t, 2, "", "hook", "fish")
}

// The worktrees of a project share a database server, so the main checkout
// decides its settings.
func TestWorktreeWithOtherDatabaseSettings(t *testing.T) {
	t.Parallel()
	s := committed(t)
	main := s.options.Dir
	s.up(t)
	s.expect(t, 0, "", "db", "snapshot")
	s.expect(t, 0, "", "wt", "add", "one")
	one := filepath.Join(filepath.Dir(main), "shop-one")
	s.options.Dir = one
	port := func() string {
		s.expect(t, 0, "", "env")
		_, rest, _ := strings.Cut(s.stdout.String(), "DB_PORT=")
		line, _, _ := strings.Cut(rest, "\n")
		return line
	}
	shared := port()

	toml := filepath.Join(one, "rig.toml")
	before, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	change := func(content string) {
		s.write(t, "rig.toml", content)
		s.expect(t, 0, "", "lock")
		s.expect(t, 0, "y\n", "approve")
	}
	s.options.Interactive = func() bool { return true }
	change(string(before) + "\n[services.postgres.settings]\nmax_connections = 5\n")

	s.dropped = nil
	ready := filepath.Join(filepath.Dir(main), "state", "instances", "*", "postgres-18.ready")
	// The shared copy goes only once the move is noted: a repeat must not load
	// over what the worktree has by then.
	s.dropping = func() {
		if found, _ := filepath.Glob(ready); len(found) != 1 {
			t.Error("dropped before the move was noted")
		}
	}
	ran := s.up(t)
	s.dropping = nil
	if !strings.Contains(s.stderr.String(), "settings differ from the main checkout's") {
		t.Errorf("up said %q", &s.stderr)
	}
	// Its data moved along, off the shared server.
	if !slices.Contains(s.dropped, "shop__one") || slices.Contains(ran, "php artisan migrate --seed") {
		t.Errorf("dropped %v, ran %v", s.dropped, ran)
	}
	own := port()
	if own == shared || own == "" {
		t.Errorf("port %q, shared %q", own, shared)
	}
	// Once, and it stays there.
	for _, content := range []string{"", string(before)} {
		if content != "" {
			change(content)
		}
		s.up(t)
		if strings.Contains(s.stderr.String(), "server of its own") || port() != own {
			t.Errorf("up moved it again: %q on %s", &s.stderr, port())
		}
	}

	s.expect(t, 0, "", "db", "reset")
	// The snapshot of the main checkout can still be loaded.
	s.expect(t, 0, "", "db", "restore", "default")
	s.expect(t, 2, "", "db", "restore", "nope")
	s.expect(t, 0, "", "db", "snapshot", "mine")
	if !strings.Contains(s.stderr.String(), "only it sees the snapshot") {
		t.Errorf("snapshot said %q", &s.stderr)
	}
	for _, name := range s.processNames() {
		if name == "postgres-18" {
			t.Errorf("the shared server runs on: %v", s.processNames())
		}
	}
	removeKeepingOtherVersions(t, s, main, ready)
}

// removeKeepingOtherVersions removes the worktree, which also has data of
// another major version that no backup has.
func removeKeepingOtherVersions(t *testing.T, s *session, main, ready string) {
	t.Helper()
	found, err := filepath.Glob(ready)
	if err != nil || len(found) != 1 {
		t.Fatalf("own servers %v: %v", found, err)
	}
	other := filepath.Join(filepath.Dir(found[0]), "postgres-17")
	if err = os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}

	s.dropped = nil
	s.options.Dir = main
	s.expect(t, 0, "", "wt", "rm", "one", "--force")
	if !slices.Contains(s.dropped, "shop__one") {
		t.Errorf("dropped %v", s.dropped)
	}
	kept, err := filepath.Glob(filepath.Join(filepath.Dir(main), "state", "backups", "*", "one", "postgres-17-*"))
	if err != nil || len(kept) != 1 {
		t.Errorf("the data of the other version: %v %v", kept, err)
	}
}

func TestPruneFromAWorktreeWithAnotherVersion(t *testing.T) {
	t.Parallel()
	s := committed(t)
	main := s.options.Dir
	s.up(t)
	s.expect(t, 0, "", "wt", "add", "gone")
	s.expect(t, 0, "", "wt", "add", "newer")
	gone := filepath.Join(filepath.Dir(main), "shop-gone")

	s.options.Dir = filepath.Join(filepath.Dir(main), "shop-newer")
	data, err := os.ReadFile(filepath.Join(s.options.Dir, "rig.toml"))
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "18", "17", 1)
	if changed == string(data) {
		t.Fatalf("no version to change in %s", data)
	}
	s.write(t, "rig.toml", changed)
	s.options.Interactive = func() bool { return true }
	s.expect(t, 0, "", "lock")
	s.expect(t, 0, "y\n", "approve")
	s.up(t)

	s.daemon.processes = nil
	if err = os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	s.dropped = nil
	s.expect(t, 0, "", "wt", "prune", "--json")
	// Backed up from the main checkout's server, where it is.
	if got := s.stdout.String(); !strings.Contains(got, `.dump"`) || !slices.Contains(s.dropped, "shop__gone") {
		t.Errorf("pruned %q, dropped %v", got, s.dropped)
	}
}

// The server the project shares runs as the main checkout says, also while a
// worktree keeps it running.
func TestMainCheckoutRestartsTheSharedServer(t *testing.T) {
	t.Parallel()
	s := committed(t)
	main := s.options.Dir
	s.up(t)
	s.expect(t, 0, "", "wt", "add", "one")
	restarted := func() bool {
		s.daemon.stopped = nil
		s.up(t)
		return slices.Contains(s.daemon.stopped, "postgres-18")
	}
	if restarted() {
		t.Error("restarted without a change")
	}

	toml, err := os.ReadFile(filepath.Join(main, "rig.toml"))
	if err != nil {
		t.Fatal(err)
	}
	s.options.Interactive = func() bool { return true }
	s.write(t, "rig.toml", string(toml)+"\n[services.postgres.settings]\nmax_connections = 5\n")
	s.expect(t, 0, "", "lock")
	s.expect(t, 0, "y\n", "approve")
	if !restarted() {
		t.Errorf("not restarted after a change: stopped %q", s.daemon.stopped)
	}
	if !slices.Contains(s.processNames(), "postgres-18") || restarted() {
		t.Errorf("after the restart, runs %v and stopped %q", s.processNames(), s.daemon.stopped)
	}
}
