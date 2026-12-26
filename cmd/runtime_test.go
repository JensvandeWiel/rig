package cmd_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

func (s *session) local(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.options.Dir, "rig.local.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPHPXdebug(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 2, "", "php", "xdebug", "on")
	s.expect(t, 0, "", "init")
	s.expect(t, 3, "", "php", "xdebug", "on")
	if _, err := os.Stat(filepath.Join(s.options.Dir, "rig.local.toml")); err == nil {
		t.Error("written before approval")
	}
	s.expect(t, 0, "y\n", "approve")
	s.expect(t, 2, "", "php", "xdebug", "maybe")
	s.expect(t, 2, "", "php", "xdebug")
	s.expect(t, 0, "", "--help")
	if !strings.Contains(s.stdout.String(), "Commands of the php runtime") {
		t.Errorf("help of a PHP project: %q", &s.stdout)
	}

	// Without `up` there is nothing to restart.
	s.expect(t, 0, "", "php", "xdebug", "on")
	if got := s.local(t); got != "[php]\nxdebug = true\n" {
		t.Errorf("rig.local.toml %q", got)
	}
	if got := s.processNames(); len(got) != 0 {
		t.Errorf("started %q", got)
	}

	s.up(t)
	before := s.processNames()
	// What a change of branch took out of rig.toml runs still, and a newer rig
	// ends the servers with the daemon it replaces.
	for i := range s.daemon.processes {
		if s.daemon.processes[i].Key.Name == "web" {
			old := s.daemon.processes[i]
			old.Key.Name = "old-worker"
			s.daemon.processes = append(s.daemon.processes, old)
		}
	}
	s.daemon.processes = slices.DeleteFunc(s.daemon.processes, func(p core.ProcessStatus) bool {
		return strings.HasPrefix(p.Key.Name, "postgres")
	})
	s.runner.ran = nil
	s.expect(t, 0, "", "php", "xdebug", "off", "--json")
	if got := s.stdout.String(); got != `{"restarted":true}`+"\n" {
		t.Errorf("output %q", got)
	}
	if got := s.local(t); got != "[php]\nxdebug = false\n" {
		t.Errorf("rig.local.toml %q", got)
	}
	// The server keeps running: others may be using it.
	if slices.Sort(s.daemon.stopped); !slices.Equal(s.daemon.stopped, []string{"old-worker", "queue", "web"}) {
		t.Errorf("stopped %q", s.daemon.stopped)
	}
	// A restart sets nothing up again.
	if got := s.processNames(); !slices.Equal(got, before) || len(s.runner.ran) != 0 {
		t.Errorf("runs %q after %q, and ran %q", got, before, s.runner.ran)
	}
}

func TestLocalFileIsAnAllowlist(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 0, "", "init")
	s.expect(t, 0, "y\n", "approve")
	for _, content := range []string{
		"xdebug = true\n",
		"[php]\nxdebug = 1\n",
		"[php]\nserver = \"frankenphp\"\n",
		"[php.ini]\nextension = \"evil\"\n",
		"[env]\nmode = \"off\"\n",
		"[js]\nx = 1\n",
		"[php\n",
	} {
		s.write(t, "rig.local.toml", content)
		s.expect(t, 2, "", "exec", "php")
	}
}
