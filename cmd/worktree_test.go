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
	ran := s.up(t)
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
	s.dropped = nil
	s.options.Dir = main
	s.expect(t, 0, "", "wt", "rm", "one", "--force")
	if !slices.Contains(s.dropped, "shop__one") {
		t.Errorf("dropped %v", s.dropped)
	}
}
