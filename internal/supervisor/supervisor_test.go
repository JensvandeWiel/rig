package supervisor_test

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/registry"
	"github.com/JensvandeWiel/rig/internal/supervisor"
)

const _timeout = 10 * time.Second

type world struct {
	supervisor *supervisor.Supervisor
	store      *registry.Registry
	logs       *supervisor.Logs
	dir        string
}

// newWorld uses real processes: what matters here is what the system does.
func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	w := &world{
		store: registry.New(filepath.Join(dir, "registry.db")),
		logs:  supervisor.NewLogs(supervisor.LogsOptions{Dir: filepath.Join(dir, "logs")}),
		dir:   dir,
	}
	w.supervisor = w.another(t)
	return w
}

// another returns a supervisor on the same state, as a restarted daemon has.
func (w *world) another(t *testing.T) *supervisor.Supervisor {
	t.Helper()
	return w.stopping(t, 200*time.Millisecond)
}

// stopping returns a supervisor that gives processes this long to stop.
func (w *world) stopping(t *testing.T, timeout time.Duration) *supervisor.Supervisor {
	t.Helper()
	s := supervisor.New(supervisor.Options{
		Processes:    execx.Runner{},
		Store:        w.store,
		Logs:         w.logs,
		Logger:       slog.New(slog.DiscardHandler),
		StopTimeout:  timeout,
		Backoff:      time.Millisecond,
		TailInterval: 5 * time.Millisecond,
	})
	t.Cleanup(s.Close)
	return s
}

func (w *world) spec(name, shell string) core.ProcessSpec {
	return core.ProcessSpec{
		Key:   core.ProcessKey{Instance: "i", Name: name},
		Shell: shell,
		Dir:   w.dir,
		Env:   []string{"PATH=" + os.Getenv("PATH"), "GREETING=hello"},
	}
}

func (w *world) text(t *testing.T, name string) []string {
	t.Helper()
	entries, err := w.logs.Read("i", []string{name}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Stream + " " + e.Text
	}
	return out
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(_timeout)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// running reports whether a process exists and is not a zombie that only waits
// for its parent.
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(filepath.Join("/proc", itoa(pid), "stat"))
	return err != nil || !strings.Contains(string(stat), ") Z ")
}

func (w *world) pidFrom(t *testing.T, file string) int {
	t.Helper()
	var pid int
	eventually(t, file, func() bool {
		data, err := os.ReadFile(filepath.Join(w.dir, file))
		if err != nil || !strings.HasSuffix(string(data), "\n") {
			return false
		}
		pid = atoi(strings.TrimSpace(string(data)))
		return pid > 0
	})
	return pid
}

func TestOutputBecomesLogLines(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	spec := w.spec("web", `echo "$GREETING"; printf 'no newline' >&2; exec sleep 60`)
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	// Starting again changes nothing.
	first := w.supervisor.Status()
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(first, w.supervisor.Status()) || first[0].State != core.ProcessRunning {
		t.Errorf("status %+v", w.supervisor.Status())
	}
	eventually(t, "the first line", func() bool { return len(w.text(t, "web")) == 1 })
	w.supervisor.Stop(spec.Key)
	if got := w.text(t, "web"); !slices.Equal(got, []string{"stdout hello", "stderr no newline"}) {
		t.Errorf("log %q", got)
	}
	records, err := w.store.ProcessRecords(t.Context())
	if err != nil || len(records) != 0 || len(w.supervisor.Status()) != 0 {
		t.Errorf("left over: %v %v %v", records, w.supervisor.Status(), err)
	}
}

func TestStopKillsTheWholeGroup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// The child ignores SIGTERM, as a stuck worker would.
	spec := w.spec("queue", `sh -c 'trap "" TERM; echo $$ > child; exec sleep 60' & wait`)
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	child := w.pidFrom(t, "child")
	w.supervisor.Stop(spec.Key)
	eventually(t, "the child to end", func() bool { return !running(child) })
}

func TestACrashIsRestartedUntilGivenUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	spec := w.spec("web", "echo up; exit 7")
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	eventually(t, "giving up", func() bool {
		return w.supervisor.Status()[0].State == core.ProcessFailed
	})
	if got := w.supervisor.Status()[0].Restarts; got != 5 {
		t.Errorf("restarts %d", got)
	}
	log := w.text(t, "web")
	if !slices.Contains(log, "rig exited with code 7") ||
		log[len(log)-1] != "rig given up after 5 restarts within a minute" {
		t.Errorf("log %q", log)
	}
	// A failed process is tried again when asked to.
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if got := w.supervisor.Status()[0].Restarts; got > 4 {
		t.Errorf("not started anew: %d restarts", got)
	}
}

func TestReapAfterACrashOfTheDaemon(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	spec := w.spec("web", "echo $$ > leader; exec sleep 60")
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	leader := w.pidFrom(t, "leader")
	// The first supervisor still waits for the process, so keep it from
	// restarting what the second one kills.
	records, err := w.store.ProcessRecords(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}

	// A record that is not of this run of the machine is left alone.
	stale := records[0]
	stale.Identity.Boot = "before the reboot"
	if err = w.store.SaveProcess(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	if err = w.another(t).Reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !running(leader) {
		t.Fatal("a process of another boot was killed")
	}

	if err = w.store.SaveProcess(t.Context(), records[0]); err != nil {
		t.Fatal(err)
	}
	if err = w.another(t).Reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the process to end", func() bool { return !running(leader) })
}

func TestFollowAFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	path := filepath.Join(w.dir, "laravel.log")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("old\n")
	w.supervisor.Follow(t.Context(), "i", core.LogSource{Name: "laravel", Path: path})
	// Appended, as an application does: rewriting would empty it for a moment.
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString("new\n"); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new line", func() bool { return len(w.text(t, "laravel")) == 1 })
	// A shorter file was cut or replaced, so it is read from the start.
	write("x\n")
	eventually(t, "the line of the new file", func() bool { return len(w.text(t, "laravel")) == 2 })
	if got := w.text(t, "laravel"); !slices.Equal(got, []string{"file new", "file x"}) {
		t.Errorf("log %q", got)
	}
	if len(w.supervisor.Status()) != 0 {
		t.Error("a followed file is listed as a process")
	}
}

// The leader is a shell that ends at once. What it started still has work to
// finish, and something to say about it.
func TestStopGivesTheWholeGroupItsTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	patient := w.stopping(t, _timeout)
	spec := w.spec("queue", `sh -c 'trap "sleep 0.5; echo finished; echo > finished; exit" TERM; `+
		`echo $$ > child; while :; do sleep 0.05; done' & wait`)
	if err := patient.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	w.pidFrom(t, "child")
	start := time.Now()
	patient.Stop(spec.Key)
	if _, err := os.Stat(filepath.Join(w.dir, "finished")); err != nil {
		t.Error("the child was not given time to finish")
	}
	if !slices.Contains(w.text(t, "queue"), "stdout finished") {
		t.Errorf("its last words are lost: %q", w.text(t, "queue"))
	}
	if took := time.Since(start); took >= _timeout {
		t.Errorf("waited %v for a group that was gone", took)
	}
}

func TestNothingStartsAfterClose(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.supervisor.Close()
	if err := w.supervisor.Start(t.Context(), w.spec("web", "exec sleep 60")); err == nil {
		t.Error("a process was started")
	}
	// goleak would find a follower.
	w.supervisor.Follow(t.Context(), "i", core.LogSource{Name: "laravel", Path: filepath.Join(w.dir, "x")})
	if len(w.supervisor.Status()) != 0 {
		t.Error(w.supervisor.Status())
	}
}

func TestAProcessMayShareItsNameWithAFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	source := core.LogSource{Name: "laravel", Path: filepath.Join(w.dir, "laravel.log")}
	w.supervisor.Follow(t.Context(), "i", source)
	spec := w.spec("laravel", "exec sleep 60")
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if got := w.supervisor.Status(); len(got) != 1 || got[0].State != core.ProcessRunning {
		t.Errorf("status %+v", got)
	}
	// Written right after the call, the first line still counts.
	if err := os.WriteFile(source.Path, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the line", func() bool { return slices.Contains(w.text(t, "laravel"), "file first") })
	w.supervisor.Unfollow(core.ProcessKey{Instance: "i", Name: "laravel"})
}

func TestUnfollowKeepsTheLastLines(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// The interval is too long for a tick to read anything.
	slow := supervisor.New(supervisor.Options{
		Processes: execx.Runner{}, Store: w.store, Logs: w.logs,
		Logger: slog.New(slog.DiscardHandler), TailInterval: time.Hour,
	})
	t.Cleanup(slow.Close)
	path := filepath.Join(w.dir, "laravel.log")
	slow.Follow(t.Context(), "i", core.LogSource{Name: "laravel", Path: path})
	if err := os.WriteFile(path, []byte("last\nunfinished"), 0o600); err != nil {
		t.Fatal(err)
	}
	slow.Unfollow(core.ProcessKey{Instance: "i", Name: "laravel"})
	if got := w.text(t, "laravel"); !slices.Equal(got, []string{"file last", "file unfinished"}) {
		t.Errorf("log %q", got)
	}
}

// What Reap may kill when the leader is gone, or is not the one rig started.
func TestReapKillsOnlyWhatRigStarted(t *testing.T) {
	t.Parallel()
	// The test binary stands for a tool of the toolchain: macOS hides the
	// environment of its own programs.
	const orphan = `"$SLEEPER" & echo $! > child; sleep 0.3`
	const leader = `echo $$ > child; exec "$SLEEPER"`
	tests := map[string]struct {
		shell  string
		change func(*core.ProcessRecord)
		killed bool
	}{
		"orphans of rig":    {shell: orphan, change: func(*core.ProcessRecord) {}, killed: true},
		"a reused group ID": {shell: orphan, change: func(r *core.ProcessRecord) { r.Token = "another" }},
		"a reused leader ID": {shell: leader, change: func(r *core.ProcessRecord) {
			r.Identity.Start += "0"
			r.Token = "another"
		}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkReap(t, test.shell, test.change, test.killed)
		})
	}
}

// checkReap starts a group as an earlier daemon would have, changes what was
// recorded of it, and reaps.
func checkReap(t *testing.T, shell string, change func(*core.ProcessRecord), killed bool) *world {
	t.Helper()
	w := newWorld(t)
	runner := execx.Runner{}
	spec := w.spec("web", shell)
	spec.Env = append(spec.Env, "SLEEPER="+os.Args[0], _sleeper+"=1", "RIG_PROCESS_MARK=recorded")
	process, err := runner.Start(t.Context(), spec, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	t.Cleanup(func() {
		if killErr := process.Signal(syscall.SIGKILL); killErr != nil {
			t.Error(killErr)
		}
		<-waited
		process.Drain()
	})
	identity, alive, err := runner.Identity(process.PID())
	// Waiting beside the test lets a leader that ends be gone for Reap.
	go func() {
		defer close(waited)
		if _, waitErr := process.Wait(); waitErr != nil {
			t.Error(waitErr)
		}
	}()
	if err != nil || !alive {
		t.Fatal(alive, err)
	}
	child := w.pidFrom(t, "child")
	if child != process.PID() {
		eventually(t, "the leader to end", func() bool { return !running(process.PID()) })
	}
	record := core.ProcessRecord{Key: spec.Key, PGID: process.PID(), Identity: identity, Token: "recorded"}
	change(&record)
	if err = w.store.SaveProcess(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	if err = w.supervisor.Reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	if killed {
		eventually(t, "the child to end", func() bool { return !running(child) })
		return w
	}
	// A kill takes effect at once, but give it the chance to.
	time.Sleep(100 * time.Millisecond)
	if !running(child) {
		t.Error("a process of someone else was killed")
	}
	return w
}

// What a supervisor starts is found again by the token it was given.
func TestStartedProcessesCarryTheirToken(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	spec := w.spec("web", `"$SLEEPER" & echo $! > child; wait`)
	spec.Env = append(spec.Env, "SLEEPER="+os.Args[0], _sleeper+"=1")
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	child := w.pidFrom(t, "child")
	records, err := w.store.ProcessRecords(t.Context())
	if err != nil || len(records) != 1 || records[0].Token == "" {
		t.Fatal(records, err)
	}
	// Once the child runs the binary, its environment can be read.
	eventually(t, "the token", func() bool {
		found, envErr := execx.Runner{}.HasEnv(child, "RIG_PROCESS_MARK="+records[0].Token)
		return envErr == nil && found
	})
}

// One that does not stop is asked to quit before it is killed.
func TestAProcessMayBeAskedToQuit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// Time enough to quit, also on a busy machine.
	w.supervisor = w.stopping(t, time.Second)
	spec := w.spec("db", `trap "" INT; trap "echo quitting; exit" QUIT; echo $$ > child; while :; do sleep 0.05; done`)
	spec.StopSignal, spec.QuitSignal = syscall.SIGINT, syscall.SIGQUIT
	if err := w.supervisor.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	w.pidFrom(t, "child")
	w.supervisor.Stop(spec.Key)
	if !slices.Contains(w.text(t, "db"), "stdout quitting") {
		t.Errorf("log %q", w.text(t, "db"))
	}
}

// Reap asks before it kills: a server may have to take its children along.
func TestReapAsksFirst(t *testing.T) {
	t.Parallel()
	w := checkReap(t, `trap "echo > asked; exit" INT; echo $$ > child; while :; do sleep 0.05; done`,
		func(*core.ProcessRecord) {}, true)
	if _, err := os.Stat(filepath.Join(w.dir, "asked")); err != nil {
		t.Errorf("it was not asked to stop: %v", err)
	}
}

// A project may put a device or a pipe where a log is expected.
func TestFollowingWhatIsNotAFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	pipe := filepath.Join(w.dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	w.supervisor.Follow(t.Context(), "i", core.LogSource{Name: "zero", Path: "/dev/zero"})
	w.supervisor.Follow(t.Context(), "i", core.LogSource{Name: "pipe", Path: pipe})
	time.Sleep(50 * time.Millisecond)
	// This returns, and nothing was read.
	w.supervisor.Close()
	if lines := w.text(t, "zero"); len(lines) != 0 {
		t.Errorf("%d lines of a device", len(lines))
	}
}

func TestAProcessChoosesItsStopSignal(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	patient := w.stopping(t, _timeout)
	spec := w.spec("db", `trap "" TERM; trap "echo fast; exit" INT; echo $$ > child; while :; do sleep 0.05; done`)
	spec.StopSignal = syscall.SIGINT
	if err := patient.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	w.pidFrom(t, "child")
	patient.Stop(spec.Key)
	if !slices.Contains(w.text(t, "db"), "stdout fast") {
		t.Errorf("log %q", w.text(t, "db"))
	}
}
