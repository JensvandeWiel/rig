package core

import (
	"context"
	"fmt"
	"io"
	"syscall"
	"time"
)

// ProcessKey names one long-running process of an instance.
type ProcessKey struct {
	Instance string `json:"instance"`
	Name     string `json:"name"`
}

// ProcessSpec says how to run a long-running process.
type ProcessSpec struct {
	Key ProcessKey
	// Args is the command. Shell is used instead when Args is empty.
	Args []string
	// Shell is a command line of rig.toml, run only after approval.
	Shell string
	Dir   string
	Env   []string
	// StopSignal asks the process to stop; SIGTERM when zero.
	StopSignal syscall.Signal
	// QuitSignal asks one that did not stop in time to give up at once, before
	// it is killed. Zero kills it right away.
	QuitSignal syscall.Signal
}

// ProcessState says what a supervised process is doing.
type ProcessState int

// The process states.
const (
	ProcessRunning ProcessState = iota + 1
	// ProcessBackoff waits before the next restart.
	ProcessBackoff
	// ProcessFailed was given up on after too many restarts.
	ProcessFailed
)

// String returns the state as shown to users.
func (s ProcessState) String() string {
	switch s {
	case ProcessRunning:
		return "running"
	case ProcessBackoff:
		return "restarting"
	case ProcessFailed:
		return "failed"
	}
	return "unknown"
}

// MarshalText writes the state by name.
func (s ProcessState) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// UnmarshalText reads what [ProcessState.MarshalText] writes.
func (s *ProcessState) UnmarshalText(text []byte) error {
	for _, state := range []ProcessState{ProcessRunning, ProcessBackoff, ProcessFailed} {
		if state.String() == string(text) {
			*s = state
			return nil
		}
	}
	return fmt.Errorf("%q is not a process state", text)
}

// ProcessStatus is one supervised process.
type ProcessStatus struct {
	Key      ProcessKey   `json:"key"`
	State    ProcessState `json:"state"`
	PID      int          `json:"pid"`
	Restarts int          `json:"restarts"`
}

// ProcessIdentity tells a process from a later one with the same ID.
type ProcessIdentity struct {
	// Boot identifies the run of the machine.
	Boot string
	// Start is when the process started, in any stable form.
	Start string
}

// ProcessRecord is a started process group, kept to be reaped when the daemon
// that started it is gone.
type ProcessRecord struct {
	Key      ProcessKey
	PGID     int
	Identity ProcessIdentity
	// Token is in the environment of the leader, and so of what it starts.
	Token string
}

// Process is a started process group.
type Process interface {
	// PID of the group leader, which is also the group's ID.
	PID() int
	// Wait waits for the leader and returns its exit code. Others of the group
	// may live on and write output.
	Wait() (int, error)
	// Alive reports whether any process of the group is left.
	Alive() bool
	// Drain waits for the rest of the output, and gives up on it soon when
	// something still holds it open. Call it once the group is done.
	Drain()
	// Signal signals the whole group. A group that is gone is no error.
	Signal(signal syscall.Signal) error
}

// Processes starts and inspects process groups.
type Processes interface {
	Start(ctx context.Context, spec ProcessSpec, stdout, stderr io.Writer) (Process, error)
	// Identity returns false when there is no process with that ID.
	Identity(pid int) (ProcessIdentity, bool, error)
	SignalGroup(pgid int, signal syscall.Signal) error
	// Members lists the processes of a group.
	Members(pgid int) ([]int, error)
	// HasEnv reports whether the environment a process was started with has
	// entry. It is false when the environment cannot be read.
	HasEnv(pid int, entry string) (bool, error)
}

// LogEntry is one line a process wrote.
type LogEntry struct {
	// Seq increases by one for each line of an instance, over all processes.
	Seq     uint64    `json:"seq"`
	Time    time.Time `json:"time"`
	Process string    `json:"process"`
	Stream  string    `json:"stream"`
	Text    string    `json:"text"`
}

// LogSource is a log file the application writes itself.
type LogSource struct {
	Name string
	Path string
}
