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

	first := []string{
		"composer install --no-interaction", "php artisan key:generate --ansi", "php artisan migrate --seed",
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

	s.expect(t, 0, "", "down")
	if got := s.processNames(); len(got) != 0 {
		t.Errorf("still runs %q", got)
	}
	s.expect(t, 0, "", "down")
	if !strings.Contains(s.stdout.String(), "Nothing was running") {
		t.Errorf("output %q", &s.stdout)
	}
}
