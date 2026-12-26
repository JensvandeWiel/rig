package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/cmd"
	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/git"
	"github.com/JensvandeWiel/rig/internal/lang"
	"github.com/JensvandeWiel/rig/internal/registry"
	"github.com/JensvandeWiel/rig/internal/service"
)

type fakeProvider struct{}

func (fakeProvider) Name() string { return "nix" }

func (fakeProvider) Lock(_ context.Context, tools []core.Tool, _ map[string]core.Input) (core.ProviderLock, error) {
	return core.ProviderLock{Tools: tools}, nil
}

func (fakeProvider) Environment(context.Context, core.ProviderLock) (core.Environment, error) {
	return core.Environment{Path: []string{"/toolchain"}}, nil
}

type fakeRunner struct {
	args, env []string
	ran       []string
	// fail is a command that fails.
	fail string
}

func (r *fakeRunner) Run(_ context.Context, _ string, args, env []string, _, _ io.Writer) error {
	r.env = env
	r.ran = append(r.ran, strings.Join(args, " "))
	if strings.Join(args, " ") == r.fail {
		return errors.New("exit status 1")
	}
	return nil
}

func (r *fakeRunner) Exec(_ context.Context, args, env []string) error {
	r.args, r.env = args, env
	return nil
}

// fakeDaemon stands for the daemon, with what a test says runs.
type fakeDaemon struct {
	// env is what the last started process got.
	env       []string
	processes []core.ProcessStatus
	lines     []core.LogEntry
	// stopped are the processes that were stopped one by one.
	stopped []string
}

func (d *fakeDaemon) Processes(context.Context, string) ([]core.ProcessStatus, error) {
	return slices.Clone(d.processes), nil
}

func (d *fakeDaemon) Start(_ context.Context, spec core.ProcessSpec) error {
	if spec.Shell != "" {
		d.env = spec.Env
	}
	d.processes = append(d.processes, core.ProcessStatus{Key: spec.Key, State: core.ProcessRunning})
	return nil
}

func (d *fakeDaemon) Follow(context.Context, string, core.LogSource) error { return nil }

func (d *fakeDaemon) Stop(_ context.Context, instance string) error {
	d.processes = slices.DeleteFunc(d.processes, func(p core.ProcessStatus) bool { return p.Key.Instance == instance })
	return nil
}

func (d *fakeDaemon) StopProcess(_ context.Context, key core.ProcessKey) error {
	d.stopped = append(d.stopped, key.Name)
	d.processes = slices.DeleteFunc(d.processes, func(p core.ProcessStatus) bool { return p.Key == key })
	return nil
}

func (d *fakeDaemon) Logs(
	_ context.Context, _ string, _ []string, after uint64, limit int,
) ([]core.LogEntry, error) {
	out := slices.DeleteFunc(slices.Clone(d.lines), func(e core.LogEntry) bool { return e.Seq <= after })
	if limit > 0 {
		out = out[max(0, len(out)-limit):]
	}
	return out, nil
}

// fakeDriver stands for a PostgreSQL server.
type fakeDriver struct {
	// held is what the servers have, as "port/name".
	held map[string]bool
	// dropped collects the databases that were dropped.
	dropped *[]string
	// backedUp is told when a backup is made.
	backedUp func(core.Instance)
	// dropping is told when data is about to be dropped.
	dropping func()
}

func held(instance core.Instance, name string) string {
	return strconv.Itoa(instance.Ports["postgres"]) + "/" + name
}

func (fakeDriver) Kind() core.ServiceKind             { return core.ServicePostgres }
func (fakeDriver) CheckSettings(map[string]any) error { return nil }

func (fakeDriver) Prepare(
	_ context.Context, server core.ServiceInstance, _ core.Instance,
) (core.ProcessSpec, error) {
	return core.ProcessSpec{Args: []string{"postgres"}}, os.MkdirAll(server.Dir, 0o700)
}

func (d fakeDriver) Provision(_ context.Context, _ core.ServiceInstance, instance core.Instance) error {
	d.held[held(instance, instance.Database())] = true
	return nil
}

func (d fakeDriver) Backup(_ context.Context, _ core.ServiceInstance, instance core.Instance, file string) error {
	if !d.held[held(instance, instance.Database())] {
		return errors.New("no database to back up")
	}
	if d.backedUp != nil {
		d.backedUp(instance)
	}
	return os.WriteFile(file, []byte(instance.Database()), 0o600)
}

func (d fakeDriver) Has(_ context.Context, _ core.ServiceInstance, instance core.Instance) (bool, error) {
	return d.held[held(instance, instance.Database())], nil
}

func (fakeDriver) Seal(context.Context, core.ServiceInstance, core.Instance) error { return nil }

func (fakeDriver) Idle(context.Context, core.ServiceInstance, core.Instance) error { return nil }

func (d fakeDriver) Empty(_ context.Context, _ core.ServiceInstance, instance core.Instance) error {
	delete(d.held, held(instance, instance.Database()))
	return nil
}

func (fakeDriver) Load(_ context.Context, _ core.ServiceInstance, _ core.Instance, file string) error {
	_, err := os.Stat(file)
	return err
}

func (d fakeDriver) Snapshot(
	_ context.Context, _ core.ServiceInstance, instance core.Instance, name string, _ bool,
) error {
	d.held[held(instance, "snapshot "+name)] = true
	return nil
}

func (d fakeDriver) HasSnapshot(
	_ context.Context, _ core.ServiceInstance, instance core.Instance, name string,
) (bool, error) {
	return d.held[held(instance, "snapshot "+name)], nil
}

func (d fakeDriver) Clone(
	_ context.Context, _ core.ServiceInstance, instance core.Instance, name string,
) (bool, error) {
	database := held(instance, instance.Database())
	if !d.held[held(instance, "snapshot "+name)] || d.held[database] {
		return false, nil
	}
	d.held[database] = true
	return true, nil
}

func (fakeDriver) Shell(core.ServiceInstance, core.Instance) ([]string, []string, error) {
	return []string{"psql"}, []string{"PGHOST=127.0.0.1"}, nil
}

func (d fakeDriver) Drop(_ context.Context, _ core.ServiceInstance, instance core.Instance) error {
	if d.dropping != nil {
		d.dropping()
	}
	delete(d.held, held(instance, instance.Database()))
	if d.dropped != nil {
		*d.dropped = append(*d.dropped, instance.Database())
	}
	return nil
}

type session struct {
	daemon  *fakeDaemon
	options cmd.Options
	runner  *fakeRunner
	stdout  bytes.Buffer
	stderr  bytes.Buffer
	dropped []string
	// writing are the processes that still ran while a backup was made.
	writing []string
	// dropping is what a test looks at when data is about to be dropped.
	dropping func()
}

func (s *session) backedUp(instance core.Instance) {
	for _, process := range s.daemon.processes {
		if process.Key.Instance == instance.ID {
			s.writing = append(s.writing, process.Key.Name)
		}
	}
}

// newSession sets up a Laravel project, with only Nix and the command faked.
func newSession(t *testing.T) *session {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "shop")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"artisan":       "",
		"composer.json": `{"require":{"laravel/framework":"^12"}}`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (execx.Runner{}).Output(t.Context(), root, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	s := &session{runner: &fakeRunner{}, daemon: &fakeDaemon{}}
	s.options = cmd.Options{
		App: core.New(core.Deps{
			Repository: git.New(execx.Runner{}),
			Registry:   registry.New(filepath.Join(dir, "registry.db")),
			Codec:      config.Codec{},
			Provider:   fakeProvider{},
			Frameworks: []core.Framework{framework.Laravel{}},
			Runtimes:   []core.Runtime{lang.PHP{}, lang.JavaScript{}},
			Services: []core.ServiceDriver{
				fakeDriver{
					held: map[string]bool{}, dropped: &s.dropped, backedUp: s.backedUp,
					dropping: func() {
						if s.dropping != nil {
							s.dropping()
						}
					},
				},
			},
			Version:  cmd.Version,
			StateDir: filepath.Join(dir, "state"),

			CreateSQLite:  service.CreateSQLite,
			BackupSQLite:  service.BackupSQLite,
			RestoreSQLite: service.RestoreSQLite,
			PortFree:      func(int) bool { return true },
			Listening:     func(int) bool { return true },
		}),
		Runner:      s.runner,
		Daemon:      s.daemon,
		Dir:         root,
		Environ:     []string{"PATH=/usr/bin"},
		Interactive: func() bool { return true },
	}
	return s
}

// run runs rig with what the user types on standard input.
func (s *session) run(t *testing.T, input string, args ...string) int {
	t.Helper()
	s.stdout.Reset()
	s.stderr.Reset()
	options := s.options
	options.Stdin = strings.NewReader(input)
	options.Stdout, options.Stderr = &s.stdout, &s.stderr
	return cmd.Run(t.Context(), options, args)
}

func (s *session) expect(t *testing.T, want int, input string, args ...string) {
	t.Helper()
	if got := s.run(t, input, args...); got != want {
		t.Fatalf("rig %v exited with %d, want %d\n%s%s", args, got, want, &s.stdout, &s.stderr)
	}
}

func TestFromInitToExec(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 2, "", "exec", "--", "php")
	s.expect(t, 0, "", "init")
	for _, command := range []string{"init", "lock"} {
		s.expect(t, 0, "", command)
		if !strings.Contains(s.stdout.String(), "rig approve") {
			t.Errorf("%s does not say what is left: %q", command, &s.stdout)
		}
	}
	s.expect(t, 3, "", "exec", "--", "php")
	s.expect(t, 3, "n\n", "approve")
	s.expect(t, 3, "", "env", "--export", "bash")
	if s.stdout.Len() != 0 {
		t.Errorf("exported before approval: %q", &s.stdout)
	}
	s.expect(t, 0, "y\n", "approve")
	s.expect(t, 0, "", "exec", "php", "-v", "--json")
	if got := strings.Join(s.runner.args, " "); got != "php -v --json" {
		t.Errorf("ran %q", got)
	}
	if got := strings.Join(s.runner.env, " "); got != "PATH=/toolchain:/usr/bin" {
		t.Errorf("environment %q", got)
	}
	s.expect(t, 0, "", "env", "--export", "zsh")
	if !strings.Contains(s.stdout.String(), "export PATH='/toolchain'") {
		t.Errorf("export %q", &s.stdout)
	}
	s.expect(t, 0, "", "env", "--export", "bash", "--no-toolchain")
	if strings.Contains(s.stdout.String(), "export ") {
		t.Errorf("--no-toolchain exported %q", &s.stdout)
	}
	s.expect(t, 0, "", "direnv")
}

func TestApprovalNeedsATerminal(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 0, "", "init")
	s.options.Interactive = func() bool { return false }
	s.expect(t, 3, "y\n", "approve")
	s.expect(t, 3, "", "exec", "php")
}

func TestUsageAndJSONErrors(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 2, "", "nope")
	s.expect(t, 2, "", "init", "extra")
	s.expect(t, 2, "", "env", "--export", "fish")
	s.expect(t, 2, "", "env", "--json")
	if !strings.Contains(s.stdout.String(), `"code":"not_a_project"`) {
		t.Errorf("output %q", &s.stdout)
	}
}

func TestStatusAndLogs(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	s.expect(t, 0, "", "init")
	s.expect(t, 0, "", "status")
	if s.stdout.String() != "Nothing is set up here.\n" {
		t.Errorf("status %q", &s.stdout)
	}
	s.expect(t, 2, "", "logs")
	s.expect(t, 0, "y\n", "approve")
	if _, err := s.options.App.Provision(t.Context(), s.options.Dir); err != nil {
		t.Fatal(err)
	}
	web := core.ProcessKey{Instance: "i", Name: "web"}
	s.daemon.processes = []core.ProcessStatus{{Key: web, State: core.ProcessRunning}}
	s.daemon.lines = []core.LogEntry{{Seq: 1, Process: "web", Text: "one"}, {Seq: 2, Process: "web", Text: "two"}}

	s.expect(t, 0, "", "status")
	for _, want := range []string{"shop", "PORT_WEB", "web", "running"} {
		if !strings.Contains(s.stdout.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, &s.stdout)
		}
	}
	s.expect(t, 0, "", "status", "--all", "--json")
	if !strings.Contains(s.stdout.String(), `"state":"running"`) || strings.Contains(s.stdout.String(), "rig_dev") {
		t.Errorf("status %q", &s.stdout)
	}
	s.expect(t, 0, "", "logs", "-n", "1")
	if got := s.stdout.String(); !strings.HasSuffix(got, "web | two\n") || strings.Contains(got, "one") {
		t.Errorf("logs %q", got)
	}
	s.expect(t, 2, "", "logs", "--json", "--follow")
	s.expect(t, 2, "", "logs", "-n", "-1")
}

// An error is JSON when asked for, also one about how rig was called.
func TestJSONForAWrongCall(t *testing.T) {
	t.Parallel()
	s := newSession(t)
	for _, args := range [][]string{{"nope", "--json"}, {"--badflag", "--json"}, {"--json", "nope"}} {
		s.expect(t, 2, "", args...)
		if !strings.HasPrefix(s.stdout.String(), `{"error":`) {
			t.Errorf("%v printed %q", args, &s.stdout)
		}
	}
}
