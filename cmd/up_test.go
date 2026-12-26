package cmd_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (s *session) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(s.options.Dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *session) processNames() []string {
	names := make([]string, 0, len(s.daemon.processes))
	for _, p := range s.daemon.processes {
		names = append(names, p.Key.Name)
	}
	slices.Sort(names)
	return names
}

// up runs `rig up` and returns the commands it ran.
func (s *session) up(t *testing.T) []string {
	t.Helper()
	s.runner.ran = nil
	s.expect(t, 0, "", "up")
	return s.runner.ran
}

func TestUpAndDown(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.write(t, ".env.example", "APP_KEY=\nDB_CONNECTION=pgsql\n")
	s.expect(t, 0, "", "init")
	s.expect(t, 3, "", "up")
	s.expect(t, 0, "y\n", "approve")

	// The processes get nothing of the shell that ran `up`.
	s.options.Environ = append(s.options.Environ, "API_TOKEN=secret", "HOME=/home/dev")

	first := []string{
		"composer install --no-interaction", "php artisan key:generate --ansi",
		"php artisan migrate", "php artisan migrate --seed",
	}
	if ran := s.up(t); !slices.Equal(ran, first) {
		t.Errorf("the first up ran %q", ran)
	}
	if env, err := os.ReadFile(filepath.Join(s.options.Dir, ".env")); err != nil || len(env) == 0 {
		t.Errorf("no .env: %v", err)
	}
	if got := s.processNames(); !slices.Equal(got, []string{"postgres-18", "queue", "web"}) {
		t.Errorf("runs %q", got)
	}

	if !slices.Contains(s.daemon.env, "HOME=/home/dev") || slices.Contains(s.daemon.env, "API_TOKEN=secret") {
		t.Errorf("the processes got %q", s.daemon.env)
	}

	// What was done is not done again, and seeding least of all.
	s.write(t, "vendor/autoload.php", "")
	s.write(t, ".env", "APP_KEY=set\n")
	if ran := s.up(t); !slices.Equal(ran, []string{"php artisan migrate"}) {
		t.Errorf("the second up ran %q", ran)
	}
	s.write(t, "composer.lock", "{}")
	if ran := s.up(t); !slices.Contains(ran, "composer install --no-interaction") {
		t.Errorf("a new lock file was not installed: %q", ran)
	}
	s.expect(t, 0, "", "status")
	if !strings.Contains(s.stdout.String(), "postgres-18") {
		t.Errorf("status lacks the server: %q", &s.stdout)
	}

	// A checkout that was moved is still the one that runs.
	moved := s.options.Dir + "-moved"
	if err := os.Rename(s.options.Dir, moved); err != nil {
		t.Fatal(err)
	}
	s.options.Dir = moved
	s.expect(t, 0, "", "down")
	if got := s.processNames(); len(got) != 0 {
		t.Errorf("still runs %q", got)
	}
	s.expect(t, 0, "", "down")
	if !strings.Contains(s.stdout.String(), "Nothing of this checkout is running") {
		t.Errorf("output %q", &s.stdout)
	}
}

// File mode writes into .env, and leaving it takes that back.
func TestUpAndTheEnvFile(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.write(t, ".env.example", "APP_KEY=\nDB_CONNECTION=pgsql\n")
	s.expect(t, 0, "", "init")
	config, err := os.ReadFile(filepath.Join(s.options.Dir, "rig.toml"))
	if err != nil {
		t.Fatal(err)
	}
	mode := func(name string) []string {
		s.write(t, "rig.toml", strings.Replace(string(config), `mode = "process"`, `mode = "`+name+`"`, 1))
		s.expect(t, 0, "y\n", "approve")
		return s.up(t)
	}
	env := func() string {
		data, readErr := os.ReadFile(filepath.Join(s.options.Dir, ".env"))
		if readErr != nil {
			return ""
		}
		info, statErr := os.Stat(filepath.Join(s.options.Dir, ".env"))
		if statErr != nil || info.Mode().Perm() != 0o600 {
			t.Errorf(".env can be read by others: %v %v", info, statErr)
		}
		return string(data)
	}

	if ran := mode("off"); slices.ContainsFunc(ran, func(c string) bool { return strings.Contains(c, "artisan") }) {
		t.Errorf("off mode ran %q", ran)
	}
	if got := env(); got != "" {
		t.Errorf("off mode made .env: %q", got)
	}
	// The terminal is asked before the user's own line is commented out.
	s.write(t, ".env", "APP_KEY=set\nDB_CONNECTION=pgsql\n")
	if err = os.Chmod(filepath.Join(s.options.Dir, ".env"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.write(t, "rig.toml", strings.Replace(string(config), `mode = "process"`, `mode = "file"`, 1))
	s.expect(t, 0, "y\n", "approve")
	s.expect(t, 2, "n\n", "up")
	s.expect(t, 0, "y\n", "up")
	if got := env(); !strings.Contains(got, "# rig:begin") || !strings.Contains(got, "# rig:was DB_CONNECTION") {
		t.Errorf("file mode wrote %q", got)
	}
	mode("process")
	if got := env(); got != "APP_KEY=set\nDB_CONNECTION=pgsql\n" {
		t.Errorf("left behind %q", got)
	}
}

// A SQLite file goes where the checkout goes, so a copy is not seeded again.
func TestUpSeedsASQLiteFileOnce(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 0, "", "init")
	s.expect(t, 0, "y\n", "approve")
	seeds := func() bool { return slices.Contains(s.up(t), "php artisan migrate --seed") }
	if !seeds() {
		t.Error("a new file was not seeded")
	}
	s.write(t, "database/database.sqlite", "data")
	copied := s.options.Dir + "-copy"
	if err := os.CopyFS(copied, os.DirFS(s.options.Dir)); err != nil {
		t.Fatal(err)
	}
	original := s.options.Dir
	s.options.Dir = copied
	s.expect(t, 0, "y\n", "approve")
	if seeds() {
		t.Error("the copy was seeded again")
	}
	s.options.Dir = original
	if err := os.Remove(filepath.Join(original, "database", "database.sqlite")); err != nil {
		t.Fatal(err)
	}
	if !seeds() {
		t.Error("a file made anew was not seeded")
	}
}

// A seeder that stopped halfway may fail on what it left, forever.
func TestUpGivesSeedingUpTheSecondTime(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.write(t, ".env.example", "APP_KEY=\nDB_CONNECTION=pgsql\n")
	s.expect(t, 0, "", "init")
	s.expect(t, 0, "y\n", "approve")
	s.runner.fail = "php artisan migrate --seed"
	for range 2 {
		s.expect(t, 1, "", "up")
	}
	if !strings.Contains(s.stderr.String(), "rig exec php artisan migrate:fresh --seed") {
		t.Errorf("does not say how to start over: %q", &s.stderr)
	}
	if ran := s.up(t); slices.Contains(ran, s.runner.fail) {
		t.Errorf("seeded a third time: %q", ran)
	}
}

// A project that rig is new to keeps the data it has.
func TestUpDoesNotSeedData(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.write(t, "database/database.sqlite", "data")
	s.write(t, ".env", "APP_KEY=set\n")
	if err := os.Chmod(filepath.Join(s.options.Dir, ".env"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.expect(t, 0, "", "init")
	s.expect(t, 0, "y\n", "approve")
	s.options.Environ = append(s.options.Environ, "API_TOKEN=secret", "SSH_AUTH_SOCK=/agent")
	if ran := s.up(t); !slices.Contains(ran, "php artisan migrate") {
		t.Errorf("ran %q", ran)
	}
	// Steps run scripts of dependencies, which need no secrets of the shell.
	if !slices.Contains(s.runner.env, "SSH_AUTH_SOCK=/agent") || slices.Contains(s.runner.env, "API_TOKEN=secret") {
		t.Errorf("the steps got %q", s.runner.env)
	}
	info, err := os.Stat(filepath.Join(s.options.Dir, ".env"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf(".env can be read by others: %v %v", info, err)
	}
}
