package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_dirPerm  = 0o700
	_filePerm = 0o600
	// _maxBody is far more than rig.toml and rig.lock need.
	_maxBody = 16 << 20
	// _maxSocketPath is what macOS allows; Linux allows a little more.
	_maxSocketPath = 103
	// _readTimeout, also the time to take an answer, is shorter than
	// _shutdownTimeout, so that a client that does
	// not finish its request, or read its answer, cannot make stopping fail.
	// Both cross a local socket at once.
	_readTimeout     = 3 * time.Second
	_shutdownTimeout = 5 * time.Second
	// _watch is how often the daemon looks whether it still has its lock.
	_watch = time.Second
)

// Supervisor is what the daemon does with processes.
type Supervisor interface {
	Status() []core.ProcessStatus
	// Reap kills what an earlier daemon left running.
	Reap(ctx context.Context) error
	// Close stops all processes and waits for them.
	Close()
	Start(ctx context.Context, spec core.ProcessSpec) error
	Follow(ctx context.Context, instance string, source core.LogSource)
	StopInstance(instance string)
	Stop(key core.ProcessKey)
}

// ServerOptions configures [Serve].
type ServerOptions struct {
	// Dir is the state directory.
	Dir        string
	Registry   core.Registry
	Supervisor Supervisor
	Logs       LogReader
	Logger     *slog.Logger
	// Version is the version of this rig.
	Version string
	// Protocol is [Protocol] when zero.
	Protocol int
	// Schema is the version of the registry this rig writes.
	Schema int
}

type server struct {
	opts     ServerOptions
	shutdown context.CancelFunc
}

// Serve runs the daemon until ctx ends or a client asks it to stop. It then
// stops the processes it supervises. It returns [ErrRunning] when there is a
// daemon already.
func Serve(ctx context.Context, opts ServerOptions) error {
	if opts.Protocol == 0 {
		opts.Protocol = Protocol
	}
	socket, err := socketPath(opts.Dir)
	if err != nil {
		return err
	}
	lock, err := acquire(opts.Dir)
	if err != nil {
		return err
	}
	// The lock ends with the file, after everything else has stopped.
	defer func() { _ = lock.Close() }()
	defer opts.Supervisor.Close()

	// With the lock held, a socket that is there belongs to nobody.
	if err = os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the old socket: %w", err)
	}
	if err = opts.Supervisor.Reap(ctx); err != nil {
		opts.Logger.WarnContext(ctx, "cannot clean up after an earlier daemon", "error", err)
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socket, err)
	}
	if err = os.Chmod(socket, _filePerm); err != nil {
		return errors.Join(fmt.Errorf("protect the socket: %w", err), listener.Close())
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s := &server{opts: opts, shutdown: stop}
	// Stopped and waited for before the supervisor closes.
	var watching sync.WaitGroup
	defer watching.Wait()
	defer stop()
	watching.Go(func() { watch(ctx, lock, stop) })
	web := &http.Server{Handler: s.routes(), ReadTimeout: _readTimeout}
	served := make(chan error, 1)
	go func() { served <- web.Serve(listener) }()
	opts.Logger.InfoContext(ctx, "the daemon is listening", "socket", socket, "version", opts.Version)

	select {
	case err = <-served:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), _shutdownTimeout)
	defer cancel()
	err = web.Shutdown(closing)
	if ended := <-served; !errors.Is(ended, http.ErrServerClosed) {
		err = errors.Join(err, ended)
	}
	if err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	return nil
}

func socketPath(dir string) (string, error) {
	path := filepath.Join(dir, _socketName)
	if len(path) > _maxSocketPath {
		return "", &core.Error{
			Code:    core.CodeConfig,
			Message: path + " is too long for a unix socket",
			Next:    "set XDG_STATE_HOME to a shorter path",
		}
	}
	return path, nil
}

// acquire locks the state directory for one daemon.
func acquire(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, _dirPerm); err != nil {
		return nil, fmt.Errorf("create the state directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(dir, _lockName), os.O_CREATE|os.O_RDWR, _filePerm)
	if err != nil {
		return nil, fmt.Errorf("open the daemon's lock: %w", err)
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrRunning
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

// watch ends the daemon when its state directory is removed: another daemon
// could then start beside it, on the same data.
func watch(ctx context.Context, lock *os.File, stop func()) {
	ticker := time.NewTicker(_watch)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		held, heldErr := lock.Stat()
		there, thereErr := os.Stat(lock.Name())
		if errors.Is(thereErr, fs.ErrNotExist) || heldErr == nil && thereErr == nil && !os.SameFile(held, there) {
			stop()
			return
		}
	}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+_pathHello, s.handle(func(*http.Request) (any, error) {
		return hello{level: s.level(), Version: s.opts.Version}, nil
	}))
	mux.HandleFunc("POST "+_pathShutdown, s.handle(s.stop))
	mux.HandleFunc("POST "+_pathApprovals, s.handle(s.approve))
	mux.HandleFunc("POST "+_pathEnvrc, s.handle(s.recordEnvrc))
	mux.HandleFunc("POST "+_pathRecords, s.handle(s.save))
	mux.HandleFunc("POST "+_pathForget, s.handle(s.forget))
	mux.HandleFunc("POST "+_pathStart, s.handle(s.start))
	mux.HandleFunc("POST "+_pathFollow, s.handle(s.follow))
	mux.HandleFunc("POST "+_pathStop, s.handle(s.stopInstance))
	mux.HandleFunc("POST "+_pathStopOne, s.handle(s.stopProcess))
	mux.HandleFunc("GET "+_pathProcesses, s.handle(s.processes))
	mux.HandleFunc("GET "+_pathLogs, s.handle(s.logs))
	return mux
}

func (s *server) level() level { return level{Protocol: s.opts.Protocol, Schema: s.opts.Schema} }

// stop ends the daemon for a newer rig, and only for one: the client may have
// looked at an older daemon that was replaced since.
func (s *server) stop(r *http.Request) (any, error) {
	caller, err := body[level](r)
	if err != nil {
		return nil, err
	}
	if s.level().olderThan(caller) {
		s.shutdown()
	}
	return struct{}{}, nil
}

// handle writes what use returns, or its error, as JSON.
func (s *server) handle(use func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, _maxBody)
		result, err := use(r)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			out := failure{Code: core.CodeOf(err), Message: err.Error()}
			if coded, ok := errors.AsType[*core.Error](err); ok {
				out.Next = coded.Next
			}
			w.WriteHeader(http.StatusInternalServerError)
			result = out
		}
		// A client that does not read its answer must not keep the daemon
		// from ending. The deadline starts here, so that the work may be long.
		if err = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(_readTimeout)); err != nil {
			s.opts.Logger.WarnContext(r.Context(), "cannot limit the answer", "path", r.URL.Path, "error", err)
		}
		if err = json.NewEncoder(w).Encode(result); err != nil {
			s.opts.Logger.WarnContext(r.Context(), "cannot answer", "path", r.URL.Path, "error", err)
		}
	}
}

func body[T any](r *http.Request) (T, error) {
	var out T
	if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("read the request: %w", err)
	}
	return out, nil
}

func (s *server) approve(r *http.Request) (any, error) {
	approval, err := body[core.Approval](r)
	if err != nil {
		return nil, err
	}
	if approval.ProjectID == "" || approval.Hash != core.ApprovalHash(approval.Config, approval.Lock) {
		return nil, errors.New("the approval does not match its files")
	}
	return struct{}{}, s.opts.Registry.Approve(r.Context(), approval)
}

func (s *server) recordEnvrc(r *http.Request) (any, error) {
	record, err := body[envrc](r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.opts.Registry.RecordEnvrc(r.Context(), record.ProjectID, record.Hash)
}

func (s *server) save(r *http.Request) (any, error) {
	records, err := body[[]core.Record](r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.opts.Registry.Save(r.Context(), records...)
}

func (s *server) forget(r *http.Request) (any, error) {
	ids, err := body[[]string](r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.opts.Registry.Delete(r.Context(), ids...)
}

// processes lists those of one instance, or all.
func (s *server) start(r *http.Request) (any, error) {
	spec, err := body[core.ProcessSpec](r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.opts.Supervisor.Start(r.Context(), spec)
}

func (s *server) follow(r *http.Request) (any, error) {
	in, err := body[follow](r)
	if err != nil {
		return nil, err
	}
	s.opts.Supervisor.Follow(r.Context(), in.Instance, in.Source)
	return struct{}{}, nil
}

func (s *server) stopInstance(r *http.Request) (any, error) {
	in, err := body[instanceOnly](r)
	if err != nil {
		return nil, err
	}
	s.opts.Supervisor.StopInstance(in.Instance)
	return struct{}{}, nil
}

func (s *server) stopProcess(r *http.Request) (any, error) {
	key, err := body[core.ProcessKey](r)
	if err != nil {
		return nil, err
	}
	s.opts.Supervisor.Stop(key)
	return struct{}{}, nil
}

func (s *server) processes(r *http.Request) (any, error) {
	instance := r.URL.Query().Get("instance")
	out := s.opts.Supervisor.Status()
	if instance != "" {
		out = slices.DeleteFunc(out, func(p core.ProcessStatus) bool { return p.Key.Instance != instance })
	}
	return out, nil
}

func (s *server) logs(r *http.Request) (any, error) {
	query := r.URL.Query()
	after, err := strconv.ParseUint(query.Get("after"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read the request: %w", err)
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil {
		return nil, fmt.Errorf("read the request: %w", err)
	}
	instance := query.Get("instance")
	// The instance becomes a part of a path.
	if instance == "" || instance != filepath.Base(instance) {
		return nil, fmt.Errorf("%q is not an instance", instance)
	}
	return s.opts.Logs.Read(instance, query["process"], after, limit)
}
