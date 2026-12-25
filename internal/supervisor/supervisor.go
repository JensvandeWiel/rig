// Package supervisor runs long-running processes and keeps their logs.
package supervisor

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_stopTimeout  = 10 * time.Second
	_window       = time.Minute
	_maxRestarts  = 5
	_firstBackoff = time.Second
	_maxBackoff   = 16 * time.Second
	_tailInterval = 500 * time.Millisecond
	// _groupPoll is how often a stopping group is looked at.
	_groupPoll = 20 * time.Millisecond
	// _streamRig marks lines that rig itself adds to a process's log.
	_streamRig = "rig"
	// _markVariable marks the environment of what rig starts.
	_markVariable = "RIG_PROCESS_MARK="
	_tokenBytes   = 16
	// _reapShare makes a reaped group's time shorter than a stopped one's, so
	// that a client waiting for the daemon is not kept too long.
	_reapShare = 2
)

// Store remembers started processes, to reap them after a crash.
type Store interface {
	SaveProcess(ctx context.Context, record core.ProcessRecord) error
	DeleteProcess(ctx context.Context, key core.ProcessKey) error
	ProcessRecords(ctx context.Context) ([]core.ProcessRecord, error)
}

// Options configures a [Supervisor]. Zero durations get the defaults.
type Options struct {
	Processes core.Processes
	Store     Store
	Logs      *Logs
	Logger    *slog.Logger
	// StopTimeout is how long a process may take to stop before it is killed.
	StopTimeout time.Duration
	// Backoff is the first wait before a restart; it doubles each time.
	Backoff      time.Duration
	TailInterval time.Duration
}

// Supervisor starts processes, restarts them when they end and stops them.
type Supervisor struct {
	opts Options

	// lifecycle makes Start, Stop and Close take turns.
	lifecycle sync.Mutex
	mu        sync.Mutex
	workers   map[core.ProcessKey]*worker
	// followers are apart, so that a process and a file may share a name.
	followers map[core.ProcessKey]*worker
	// closed is guarded by lifecycle.
	closed bool
}

type worker struct {
	cancel context.CancelFunc
	done   chan struct{}
	status core.ProcessStatus
}

// New returns a supervisor without processes. Close it to stop them all.
func New(opts Options) *Supervisor {
	if opts.StopTimeout == 0 {
		opts.StopTimeout = _stopTimeout
	}
	if opts.Backoff == 0 {
		opts.Backoff = _firstBackoff
	}
	if opts.TailInterval == 0 {
		opts.TailInterval = _tailInterval
	}
	return &Supervisor{
		opts:      opts,
		workers:   map[core.ProcessKey]*worker{},
		followers: map[core.ProcessKey]*worker{},
	}
}

// Start starts a process and keeps it running until Stop. Starting one that
// runs already does nothing; one that was given up on is tried again. ctx
// covers the start, not the life of the process.
func (s *Supervisor) Start(ctx context.Context, spec core.ProcessSpec) error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()

	if s.closed {
		return errors.New("the supervisor is closed")
	}
	if existing, ok := s.worker(spec.Key); ok {
		if s.snapshot(existing).State != core.ProcessFailed {
			return nil
		}
		s.remove(spec.Key, existing)
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	w := &worker{cancel: cancel, done: make(chan struct{}), status: core.ProcessStatus{Key: spec.Key}}
	process, output, err := s.spawn(run, spec)
	if err != nil {
		cancel()
		return err
	}
	w.status.State, w.status.PID = core.ProcessRunning, process.PID()
	s.mu.Lock()
	s.workers[spec.Key] = w
	s.mu.Unlock()
	go s.supervise(run, w, spec, process, output)
	return nil
}

// Follow copies what an application appends to a file into the logs, from the
// moment it is called. After Close it does nothing.
func (s *Supervisor) Follow(ctx context.Context, instance string, source core.LogSource) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()

	key := core.ProcessKey{Instance: instance, Name: source.Name}
	if _, ok := s.followers[key]; ok || s.closed {
		return
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	w := &worker{cancel: cancel, done: make(chan struct{})}
	s.followers[key] = w
	// Looked at now, so that nothing written after this call is missed.
	from := endOf(source.Path)
	go func() {
		defer close(w.done)
		s.tail(run, key, source.Path, from)
	}()
}

// Unfollow stops following a file and waits for it. An unknown one is no error.
func (s *Supervisor) Unfollow(key core.ProcessKey) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if w, ok := s.followers[key]; ok {
		w.cancel()
		<-w.done
		delete(s.followers, key)
	}
}

// Stop stops a process and waits for it. An unknown one is no error.
func (s *Supervisor) Stop(key core.ProcessKey) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if w, ok := s.worker(key); ok {
		s.remove(key, w)
	}
}

// StopInstance stops the processes of an instance and stops following its
// files.
func (s *Supervisor) StopInstance(instance string) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()

	s.mu.Lock()
	var stopping []*worker
	for _, workers := range []map[core.ProcessKey]*worker{s.workers, s.followers} {
		for key, w := range workers {
			if key.Instance == instance {
				stopping = append(stopping, w)
				delete(workers, key)
			}
		}
	}
	s.mu.Unlock()
	// Cancel all first, so that they stop at the same time.
	for _, w := range stopping {
		w.cancel()
	}
	for _, w := range stopping {
		<-w.done
	}
}

// Close stops all processes and waits for them. Nothing starts afterwards.
func (s *Supervisor) Close() {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.closed = true

	s.mu.Lock()
	workers := slices.AppendSeq(slices.Collect(maps.Values(s.workers)), maps.Values(s.followers))
	clear(s.workers)
	clear(s.followers)
	s.mu.Unlock()
	// Cancel all first, so that they stop at the same time.
	for _, w := range workers {
		w.cancel()
	}
	for _, w := range workers {
		<-w.done
	}
}

// Status lists the supervised processes in a fixed order.
func (s *Supervisor) Status() []core.ProcessStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.ProcessStatus, 0, len(s.workers))
	for _, w := range s.workers {
		out = append(out, w.status)
	}
	slices.SortFunc(out, func(a, b core.ProcessStatus) int {
		return strings.Compare(a.Key.Instance+"/"+a.Key.Name, b.Key.Instance+"/"+b.Key.Name)
	})
	return out
}

// Reap ends what an earlier daemon left running. Each group is asked to stop
// first: a server that is killed may leave children behind that hold its data.
func (s *Supervisor) Reap(ctx context.Context) error {
	records, err := s.opts.Store.ProcessRecords(ctx)
	if err != nil {
		return fmt.Errorf("read the recorded processes: %w", err)
	}
	var failures []error
	var left []core.ProcessRecord
	for _, record := range records {
		ours, lookErr := s.leftover(record)
		switch {
		case lookErr != nil:
			failures = append(failures, fmt.Errorf("reap %s: %w", record.Key.Name, lookErr))
		case ours:
			left = append(left, record)
		default:
			failures = append(failures, s.opts.Store.DeleteProcess(ctx, record.Key))
		}
	}
	failures = append(failures, s.end(left))
	for _, record := range left {
		failures = append(failures, s.opts.Store.DeleteProcess(ctx, record.Key))
	}
	return errors.Join(failures...)
}

// leftover reports whether the group of a record is still there and rig's.
func (s *Supervisor) leftover(record core.ProcessRecord) (bool, error) {
	now, alive, err := s.opts.Processes.Identity(record.PGID)
	if err != nil {
		return false, err
	}
	return s.ours(record, now, alive)
}

// end signals all groups at once, ever more firmly, until they are gone.
func (s *Supervisor) end(records []core.ProcessRecord) error {
	var failures []error
	for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGQUIT, syscall.SIGKILL} {
		if len(records) == 0 {
			break
		}
		for _, record := range records {
			failures = append(failures, s.opts.Processes.SignalGroup(record.PGID, signal))
		}
		deadline := time.After(s.opts.StopTimeout / _reapShare)
		records = s.awaitGroups(records, deadline)
	}
	return errors.Join(failures...)
}

// awaitGroups returns the groups that are still there at the deadline.
func (s *Supervisor) awaitGroups(records []core.ProcessRecord, deadline <-chan time.Time) []core.ProcessRecord {
	ticker := time.NewTicker(_groupPoll)
	defer ticker.Stop()
	for {
		records = slices.DeleteFunc(slices.Clone(records), func(record core.ProcessRecord) bool {
			members, err := s.opts.Processes.Members(record.PGID)
			return err == nil && len(members) == 0
		})
		if len(records) == 0 {
			return nil
		}
		select {
		case <-deadline:
			return records
		case <-ticker.C:
		}
	}
}

// ours reports whether the recorded group is still the one rig started, going by
// what now has its leader's ID.
func (s *Supervisor) ours(record core.ProcessRecord, now core.ProcessIdentity, alive bool) (bool, error) {
	// After a reboot the ID means something else.
	if now.Boot != record.Identity.Boot {
		return false, nil
	}
	if alive && now.Start == record.Identity.Start {
		return true, nil
	}
	// The leader is gone, and its ID may have gone to another program since. A
	// member with rig's token shows that the group is still the same.
	members, err := s.opts.Processes.Members(record.PGID)
	if err != nil {
		return false, err
	}
	for _, pid := range members {
		found, envErr := s.opts.Processes.HasEnv(pid, _markVariable+record.Token)
		if envErr != nil || found {
			return found, envErr
		}
	}
	return false, nil
}

func (s *Supervisor) worker(key core.ProcessKey) (*worker, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workers[key]; ok && w != nil {
		return w, true
	}
	return nil, false
}

func (s *Supervisor) remove(key core.ProcessKey, w *worker) {
	w.cancel()
	<-w.done
	s.mu.Lock()
	delete(s.workers, key)
	s.mu.Unlock()
}

func (s *Supervisor) snapshot(w *worker) core.ProcessStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return w.status
}

func (s *Supervisor) update(w *worker, change func(*core.ProcessStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&w.status)
}

// emit returns a function that adds a line to a process's log.
func (s *Supervisor) emit(ctx context.Context, key core.ProcessKey, stream string) func(string) {
	return func(text string) {
		if err := s.opts.Logs.Append(key, stream, text); err != nil {
			s.opts.Logger.WarnContext(ctx, "cannot write a log", "process", key.Name, "error", err)
		}
	}
}

// spawn starts the process and records it.
func (s *Supervisor) spawn(ctx context.Context, spec core.ProcessSpec) (core.Process, []*lines, error) {
	output := []*lines{
		{emit: s.emit(ctx, spec.Key, "stdout")},
		{emit: s.emit(ctx, spec.Key, "stderr")},
	}
	raw := make([]byte, _tokenBytes)
	// Read never fails, see the documentation of crypto/rand.
	_, _ = rand.Read(raw)
	token := hex.EncodeToString(raw)
	spec.Env = append(slices.Clip(spec.Env), _markVariable+token)
	// Canceling ctx stops the process gently, so it must not kill it at once.
	process, err := s.opts.Processes.Start(context.WithoutCancel(ctx), spec, output[0], output[1])
	if err != nil {
		return nil, nil, err
	}
	identity, alive, err := s.opts.Processes.Identity(process.PID())
	if err == nil && alive {
		err = s.opts.Store.SaveProcess(ctx, core.ProcessRecord{
			Key: spec.Key, PGID: process.PID(), Identity: identity, Token: token,
		})
	}
	if err != nil {
		// A process that cannot be reaped later must not run.
		killErr := process.Signal(syscall.SIGKILL)
		_, waitErr := process.Wait()
		process.Drain()
		return nil, nil, fmt.Errorf("record %s: %w", spec.Key.Name, errors.Join(err, killErr, waitErr))
	}
	return process, output, nil
}

// supervise owns one process from its first start until it is canceled or
// given up on.
func (s *Supervisor) supervise(
	ctx context.Context, w *worker, spec core.ProcessSpec, process core.Process, output []*lines,
) {
	defer close(w.done)
	note := s.emit(ctx, spec.Key, _streamRig)
	var restarts []time.Time
	for {
		code, err := s.wait(ctx, process, spec)
		for _, stream := range output {
			stream.flush()
		}
		if err = errors.Join(err, s.opts.Store.DeleteProcess(context.WithoutCancel(ctx), spec.Key)); err != nil {
			s.opts.Logger.WarnContext(ctx, "cannot clean up a process", "process", spec.Key.Name, "error", err)
		}
		if ctx.Err() != nil {
			return
		}
		note(fmt.Sprintf("exited with code %d", code))

		now := time.Now()
		restarts = slices.DeleteFunc(restarts, func(at time.Time) bool { return now.Sub(at) > _window })
		process, output = s.restart(ctx, w, spec, &restarts, note)
		if process == nil {
			return
		}
	}
}

// restart tries until a process runs again. It returns nil when canceled or
// when there were too many tries.
func (s *Supervisor) restart(
	ctx context.Context, w *worker, spec core.ProcessSpec, restarts *[]time.Time, note func(string),
) (core.Process, []*lines) {
	for len(*restarts) < _maxRestarts {
		delay := min(s.opts.Backoff<<len(*restarts), _maxBackoff)
		s.update(w, func(st *core.ProcessStatus) { st.State, st.PID = core.ProcessBackoff, 0 })
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(delay):
		}
		*restarts = append(*restarts, time.Now())
		process, output, err := s.spawn(ctx, spec)
		if err != nil {
			note("cannot restart: " + err.Error())
			continue
		}
		s.update(w, func(st *core.ProcessStatus) {
			st.State, st.PID, st.Restarts = core.ProcessRunning, process.PID(), st.Restarts+1
		})
		return process, output
	}
	note(fmt.Sprintf("given up after %d restarts within a minute", _maxRestarts))
	s.update(w, func(st *core.ProcessStatus) { st.State, st.PID = core.ProcessFailed, 0 })
	return nil, nil
}

type exit struct {
	code int
	err  error
}

// wait waits for the process. When ctx is canceled it stops the group first:
// the stop signal, then the quit signal if it has one, then SIGKILL for what is
// left when the time is up. Afterwards nothing of the group is left.
func (s *Supervisor) wait(ctx context.Context, process core.Process, spec core.ProcessSpec) (int, error) {
	exited := make(chan exit, 1)
	go func() {
		code, err := process.Wait()
		exited <- exit{code: code, err: err}
	}()
	var got exit
	var failures []error
	select {
	case got = <-exited:
	case <-ctx.Done():
		var err error
		got, err = s.halt(process, spec, exited)
		failures = append(failures, err)
	}
	// A child that outlived the leader would keep its port.
	failures = append(failures, got.err, process.Signal(syscall.SIGKILL))
	process.Drain()
	return got.code, errors.Join(failures...)
}

// halt stops a running group and returns how its leader ended.
func (s *Supervisor) halt(process core.Process, spec core.ProcessSpec, exited <-chan exit) (exit, error) {
	signals := []syscall.Signal{cmp.Or(spec.StopSignal, syscall.SIGTERM)}
	if spec.QuitSignal != 0 {
		signals = append(signals, spec.QuitSignal)
	}
	var failures []error
	for _, signal := range signals {
		failures = append(failures, process.Signal(signal))
		deadline := time.After(s.opts.StopTimeout)
		select {
		case got := <-exited:
			// The leader is often a shell that ends at once. What it started
			// gets the same time to finish.
			awaitGroup(process, deadline)
			return got, errors.Join(failures...)
		case <-deadline:
		}
	}
	failures = append(failures, process.Signal(syscall.SIGKILL))
	return <-exited, errors.Join(failures...)
}

// awaitGroup returns when the group is gone, or at the deadline.
func awaitGroup(process core.Process, deadline <-chan time.Time) {
	ticker := time.NewTicker(_groupPoll)
	defer ticker.Stop()
	for process.Alive() {
		select {
		case <-deadline:
			return
		case <-ticker.C:
		}
	}
}
