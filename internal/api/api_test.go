package api_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JensvandeWiel/rig/internal/api"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/registry"
	"github.com/JensvandeWiel/rig/internal/supervisor"
)

const _timeout = 10 * time.Second

// world is one state directory and the daemons that serve it.
type world struct {
	dir      string
	registry *registry.Registry
	logs     *supervisor.Logs

	mu         sync.Mutex
	supervisor *supervisor.Supervisor
	spawned    int
	notices    []string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	return &world{
		dir:      dir,
		registry: registry.New(filepath.Join(dir, "registry.db")),
		logs:     supervisor.NewLogs(supervisor.LogsOptions{Dir: filepath.Join(dir, "logs")}),
	}
}

// serve starts a daemon of a protocol and waits for it at the end of the test.
func (w *world) serve(t *testing.T, protocol int) {
	t.Helper()
	processes := supervisor.New(supervisor.Options{
		Processes: execx.Runner{},
		Store:     w.registry,
		Logs:      w.logs,
		Logger:    slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)
	go func() {
		done <- api.Serve(ctx, api.ServerOptions{
			Dir:        w.dir,
			Registry:   w.registry,
			Supervisor: processes,
			Logs:       w.logs,
			Logger:     slog.New(slog.DiscardHandler),
			Version:    "1.0.0",
			Protocol:   protocol,
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, api.ErrRunning) {
			t.Error(err)
		}
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	w.supervisor = processes
}

func (w *world) current() *supervisor.Supervisor {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.supervisor
}

// listening waits until a daemon answers. Its socket is there a moment before.
func (w *world) listening(t *testing.T) {
	t.Helper()
	eventually(t, "the daemon", func() bool {
		var dialer net.Dialer
		connection, err := dialer.DialContext(t.Context(), "unix", filepath.Join(w.dir, "rig.sock"))
		if err != nil {
			return false
		}
		return connection.Close() == nil
	})
}

// client returns a client that starts daemons of the current protocol.
func (w *world) client(t *testing.T, protocol int) *api.Client {
	t.Helper()
	return api.NewClient(api.ClientOptions{
		Dir:      w.dir,
		Logs:     w.logs,
		Protocol: protocol,
		Notify:   func(message string) { w.notices = append(w.notices, message) },
		Spawn: func(context.Context) error {
			w.spawned++
			w.serve(t, protocol)
			return nil
		},
	})
}

func approval(project string) core.Approval {
	config, lock := []byte("config"), []byte("lock")
	return core.Approval{
		ProjectID: project, Hash: core.ApprovalHash(config, lock), Config: config, Lock: lock, At: time.Now(),
	}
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

// A change starts the daemon, which makes it. Reading needs none.
func TestChangesGoThroughTheDaemon(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	client := w.client(t, api.Protocol)
	changes := api.NewRegistry(w.registry, client)

	if got, err := client.Processes(t.Context(), ""); err != nil || len(got) != 0 || w.spawned != 0 {
		t.Fatalf("%v %v after %d starts", got, err, w.spawned)
	}
	first := approval("p")
	if err := changes.Approve(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := changes.RecordEnvrc(t.Context(), "p", "h"); err != nil {
		t.Fatal(err)
	}
	record := core.Record{ID: "i", Project: "p", Root: "/a", Ports: map[string]int{"PORT_WEB": 20000}}
	if err := changes.Save(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	if w.spawned != 1 {
		t.Errorf("%d daemons started", w.spawned)
	}
	ok, err := changes.Approved(t.Context(), "p", first.Hash)
	if err != nil || !ok {
		t.Errorf("approved=%t %v", ok, err)
	}
	if got, found, readErr := changes.Record(t.Context(), "i"); readErr != nil || !found || got.Root != "/a" {
		t.Errorf("%+v %v", got, readErr)
	}
	// An error keeps its text on the way back.
	taken := core.Record{ID: "j", Project: "p", Ports: map[string]int{"PORT_WEB": 20000}}
	if err = changes.Save(t.Context(), taken); err == nil || !strings.Contains(err.Error(), "save j") {
		t.Errorf("got %v", err)
	}
	wrong := approval("p")
	wrong.Lock = []byte("other")
	if err = changes.Approve(t.Context(), wrong); err == nil {
		t.Error("an approval of other files was stored")
	}
}

func TestProcessesAndLogs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	client := w.client(t, api.Protocol)
	if err := api.NewRegistry(w.registry, client).RecordEnvrc(t.Context(), "p", "h"); err != nil {
		t.Fatal(err)
	}
	spec := core.ProcessSpec{
		Key:   core.ProcessKey{Instance: "i", Name: "web"},
		Shell: "echo one; echo two; exec sleep 60",
		Dir:   w.dir,
		Env:   []string{"PATH=" + os.Getenv("PATH")},
	}
	if err := w.current().Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	got, err := client.Processes(t.Context(), "i")
	if err != nil || len(got) != 1 || got[0].State != core.ProcessRunning || got[0].Key != spec.Key {
		t.Errorf("%+v %v", got, err)
	}
	if other, otherErr := client.Processes(t.Context(), "another"); otherErr != nil || len(other) != 0 {
		t.Errorf("%+v %v", other, otherErr)
	}
	texts := func(after uint64) []string {
		entries, logErr := client.Logs(t.Context(), "i", []string{"web"}, after, 0)
		if logErr != nil {
			t.Fatal(logErr)
		}
		out := make([]string, len(entries))
		for i, e := range entries {
			out[i] = e.Text
		}
		return out
	}
	eventually(t, "both lines", func() bool { return slices.Equal(texts(0), []string{"one", "two"}) })
	if rest := texts(1); !slices.Equal(rest, []string{"two"}) {
		t.Errorf("after the first: %q", rest)
	}
	if _, err = client.Logs(t.Context(), "../i", nil, 0, 0); err == nil {
		t.Error("a path was accepted as an instance")
	}
}

func TestOnlyOneDaemonServes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	client := w.client(t, api.Protocol)
	if err := api.NewRegistry(w.registry, client).RecordEnvrc(t.Context(), "p", "h"); err != nil {
		t.Fatal(err)
	}
	err := api.Serve(t.Context(), api.ServerOptions{
		Dir: w.dir, Supervisor: w.current(), Logger: slog.New(slog.DiscardHandler),
	})
	if !errors.Is(err, api.ErrRunning) {
		t.Errorf("got %v", err)
	}
}

// A newer client replaces the daemon, and an older one leaves it alone.
func TestProtocolVersions(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.serve(t, 1)
	older := w.current()
	w.listening(t)
	spec := core.ProcessSpec{Key: core.ProcessKey{Instance: "i", Name: "web"}, Shell: "exec sleep 60", Dir: w.dir}
	if err := older.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}

	newer := api.NewRegistry(w.registry, w.client(t, 2))
	if err := newer.RecordEnvrc(t.Context(), "p", "h"); err != nil {
		t.Fatal(err)
	}
	if len(w.notices) != 1 || !strings.Contains(w.notices[0], "i/web") || len(older.Status()) != 0 {
		t.Errorf("notices %q, still running %v", w.notices, older.Status())
	}

	err := api.NewRegistry(w.registry, w.client(t, 1)).RecordEnvrc(t.Context(), "p", "h")
	if core.CodeOf(err) != core.CodeConfig {
		t.Errorf("an older client: got %v", err)
	}
}

// A client that looked at an older daemon may ask it to stop after another
// client has replaced it.
func TestOnlyANewerClientStopsTheDaemon(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.serve(t, 2)
	w.listening(t)
	web := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", filepath.Join(w.dir, "rig.sock"))
		},
	}}
	for _, caller := range []string{`{"protocol":1}`, `{"protocol":2}`} {
		request, err := http.NewRequestWithContext(
			t.Context(), http.MethodPost, "http://rig/v1/shutdown", strings.NewReader(caller))
		if err != nil {
			t.Fatal(err)
		}
		response, err := web.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err = response.Body.Close(); err != nil {
			t.Error(err)
		}
	}
	err := api.NewRegistry(w.registry, w.client(t, 2)).RecordEnvrc(t.Context(), "p", "h")
	if err != nil || w.spawned != 0 {
		t.Errorf("the daemon was stopped: %d started, %v", w.spawned, err)
	}
}

// A daemon that cannot write an upgraded registry is replaced.
func TestANewerRegistryReplacesTheDaemon(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.serve(t, api.Protocol)
	upgraded := api.NewClient(api.ClientOptions{
		Dir: w.dir, Logs: w.logs, Schema: 1,
		Spawn: func(context.Context) error {
			w.spawned++
			return errors.New("asked for a new daemon")
		},
	})
	w.listening(t)
	err := api.NewRegistry(w.registry, upgraded).RecordEnvrc(t.Context(), "p", "h")
	if err == nil || w.spawned != 1 {
		t.Errorf("%d started, %v", w.spawned, err)
	}
}

// Reading while daemons come and go never fails.
func TestReadingWhileTheDaemonIsReplaced(t *testing.T) {
	t.Parallel()
	const replacements, readers = 20, 4
	w := newWorld(t)
	w.serve(t, 1)
	reader := w.client(t, replacements+1)
	stop := make(chan struct{})
	var group sync.WaitGroup
	for range readers {
		group.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := reader.Processes(t.Context(), ""); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for protocol := 2; protocol <= replacements; protocol++ {
		client := w.client(t, protocol)
		if err := api.NewRegistry(w.registry, client).RecordEnvrc(t.Context(), "p", "h"); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	group.Wait()
}

// A daemon that stops while being asked is like none.
func TestADaemonThatHangsUpIsDown(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "unix", filepath.Join(w.dir, "rig.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	group.Go(func() {
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			if closeErr := connection.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		}
	})
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		group.Wait()
	})
	client := w.client(t, api.Protocol)
	for range 50 {
		if got, listErr := client.Processes(t.Context(), ""); listErr != nil || len(got) != 0 {
			t.Fatal(got, listErr)
		}
	}
}

// A client that never finishes its request does not make stopping fail.
func TestStoppingHangsUpOnASlowClient(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	processes := supervisor.New(supervisor.Options{
		Processes: execx.Runner{}, Store: w.registry, Logs: w.logs, Logger: slog.New(slog.DiscardHandler),
	})
	go func() {
		done <- api.Serve(ctx, api.ServerOptions{
			Dir: w.dir, Registry: w.registry, Supervisor: processes, Logs: w.logs,
			Logger: slog.New(slog.DiscardHandler),
		})
	}()
	w.listening(t)
	var dialer net.Dialer
	connection, err := dialer.DialContext(t.Context(), "unix", filepath.Join(w.dir, "rig.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, err = connection.Write([]byte("POST /v1/records HTTP/1.1\r\nHost: rig\r\nContent-Length: 100\r\n\r\n["))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err = <-done; err != nil {
		t.Error(err)
	}
}

// Nor does one that asks for much and never reads it.
func TestStoppingHangsUpOnASlowReader(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var connection net.Conn
	// Closed only after the daemon has stopped: cleanups run last first.
	t.Cleanup(func() {
		if connection != nil {
			_ = connection.Close()
		}
	})
	w.serve(t, api.Protocol)
	w.listening(t)
	spec := core.ProcessSpec{
		Key:   core.ProcessKey{Instance: "i", Name: "web"},
		Shell: "head -c 4000000 /dev/zero | tr '\\0' a | fold -w 1000; echo; echo end; exec sleep 60",
		Dir:   w.dir,
		Env:   []string{"PATH=" + os.Getenv("PATH")},
	}
	if err := w.current().Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the log", func() bool {
		entries, err := w.logs.Read("i", nil, 0, 1)
		return err == nil && len(entries) == 1 && entries[0].Text == "end"
	})
	var dialer net.Dialer
	connection, err := dialer.DialContext(t.Context(), "unix", filepath.Join(w.dir, "rig.sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = connection.Write([]byte("GET /v1/logs?instance=i&after=0&limit=0 HTTP/1.1\r\nHost: rig\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
}

func TestADaemonEndsWhenItsStateIsRemoved(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	done := make(chan error, 1)
	processes := supervisor.New(supervisor.Options{
		Processes: execx.Runner{}, Store: w.registry, Logs: w.logs, Logger: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		done <- api.Serve(ctx, api.ServerOptions{
			Dir: w.dir, Registry: w.registry, Supervisor: processes, Logs: w.logs,
			Logger: slog.New(slog.DiscardHandler),
		})
	}()
	w.listening(t)
	if err := os.Remove(filepath.Join(w.dir, "daemon.lock")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the daemon did not end")
		cancel()
		<-done
	}
}

func TestASocketPathThatIsTooLong(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 100))
	err := api.Serve(t.Context(), api.ServerOptions{Dir: dir})
	if core.CodeOf(err) != core.CodeConfig {
		t.Errorf("got %v", err)
	}
}
