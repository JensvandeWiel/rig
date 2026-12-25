package execx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Processes = Runner{}

// _outputDelay is how long output is still read after the group is done, when
// something that left it keeps a pipe open.
const _outputDelay = time.Second

// Process is a started process group.
type Process struct {
	cmd *exec.Cmd
	// pipes are the ends rig reads. They are its own, not those of cmd: cmd
	// would close its own soon after the leader exits, while others of the group
	// may still be writing.
	pipes   []*os.File
	copying sync.WaitGroup
}

// Start starts a long-running process in a process group of its own. Canceling
// ctx kills the group.
func (Runner) Start(ctx context.Context, spec core.ProcessSpec, stdout, stderr io.Writer) (core.Process, error) {
	args := spec.Args
	if len(args) == 0 {
		args = []string{"/bin/sh", "-c", spec.Shell}
	}
	path, err := lookPath(args[0], spec.Env)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, args[1:]...)
	cmd.Args[0] = args[0]
	cmd.Dir, cmd.Env = spec.Dir, spec.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd.Process.Pid, syscall.SIGKILL) }

	process := &Process{cmd: cmd}
	outRead, outWrite, outErr := os.Pipe()
	errRead, errWrite, errErr := os.Pipe()
	process.pipes = []*os.File{outRead, errRead}
	cmd.Stdout, cmd.Stderr = outWrite, errWrite
	if err = errors.Join(outErr, errErr); err == nil {
		err = cmd.Start()
	}
	// The process has its own copies of the ends it writes to.
	closeAll(outWrite, errWrite)
	if err != nil {
		closeAll(process.pipes...)
		return nil, fmt.Errorf("start %s: %w", spec.Key.Name, err)
	}
	process.copy(stdout, outRead)
	process.copy(stderr, errRead)
	return process, nil
}

// Drain implements [core.Process].
func (p *Process) Drain() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.copying.Wait()
	}()
	select {
	case <-done:
	case <-time.After(_outputDelay):
		closeAll(p.pipes...)
		<-done
	}
	closeAll(p.pipes...)
}

// closeAll closes files whose errors say nothing: nil, or closed before.
func closeAll(files ...*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}

// Alive implements [core.Process].
func (p *Process) Alive() bool { return syscall.Kill(-p.PID(), 0) == nil }

// PID implements [core.Process].
func (p *Process) PID() int { return p.cmd.Process.Pid }

// Wait implements [core.Process].
func (p *Process) Wait() (int, error) {
	err := p.cmd.Wait()
	if _, exited := errors.AsType[*exec.ExitError](err); exited {
		err = nil
	}
	if err != nil {
		return 0, fmt.Errorf("wait for %s: %w", p.cmd.Args[0], err)
	}
	return p.cmd.ProcessState.ExitCode(), nil
}

// Signal implements [core.Process].
func (p *Process) Signal(signal syscall.Signal) error { return signalGroup(p.PID(), signal) }

func (p *Process) copy(to io.Writer, from *os.File) {
	// It ends when every writer is gone, or when Drain closes the pipe. Either
	// way there is nobody to tell.
	p.copying.Go(func() { _, _ = io.Copy(to, from) })
}

// SignalGroup implements [core.Processes].
func (Runner) SignalGroup(pgid int, signal syscall.Signal) error { return signalGroup(pgid, signal) }

func signalGroup(pgid int, signal syscall.Signal) error {
	// 0 and 1 would reach far more than one group.
	if pgid <= 1 {
		return fmt.Errorf("%d is not a process group of rig", pgid)
	}
	err := syscall.Kill(-pgid, signal)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal process group %d: %w", pgid, err)
	}
	return nil
}
