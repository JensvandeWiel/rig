// Package api is the daemon's HTTP API on a unix socket, its client and its
// server.
package api

import (
	"errors"

	"github.com/JensvandeWiel/rig/internal/core"
)

// Protocol is the version of the API. It changes when a client and a daemon of
// different versions could no longer understand each other.
const Protocol = 4

// The files of the daemon in the state directory. The socket's name is short,
// because its whole path may not be long.
const (
	_socketName = "rig.sock"
	_lockName   = "daemon.lock"
	// LogName is the file the daemon's own messages go to.
	LogName = "daemon.log"
)

const (
	_pathHello     = "/v1/hello"
	_pathShutdown  = "/v1/shutdown"
	_pathApprovals = "/v1/approvals"
	_pathEnvrc     = "/v1/envrc"
	_pathRecords   = "/v1/records"
	_pathProcesses = "/v1/processes"
	_pathLogs      = "/v1/logs"
	_pathForget    = "/v1/forget"
	_pathStart     = "/v1/start"
	_pathFollow    = "/v1/follow"
	_pathStop      = "/v1/stop"
	_pathStopOne   = "/v1/stop-process"
)

// ErrRunning means that another daemon serves this state directory.
var ErrRunning = errors.New("the daemon is already running")

// LogReader reads the logs of an instance.
type LogReader interface {
	// Read returns the lines after a sequence number, with a limit only the
	// newest ones.
	Read(instance string, processes []string, after uint64, limit int) ([]core.LogEntry, error)
}

// level is what a client and a daemon have to agree on.
type level struct {
	Protocol int `json:"protocol"`
	// Schema is that of the registry: a daemon with an older one cannot write
	// what a newer client has read and upgraded.
	Schema int `json:"schema"`
}

func (l level) olderThan(other level) bool {
	if l.Protocol != other.Protocol {
		return l.Protocol < other.Protocol
	}
	return l.Schema < other.Schema
}

type hello struct {
	level

	Version string `json:"version"`
}

type follow struct {
	Instance string         `json:"instance"`
	Source   core.LogSource `json:"source"`
}

type instanceOnly struct {
	Instance string `json:"instance"`
}

type envrc struct {
	ProjectID string `json:"projectId"`
	Hash      string `json:"hash"`
}

// failure is how an error crosses the socket.
type failure struct {
	Code    core.Code `json:"code"`
	Message string    `json:"message"`
	Next    string    `json:"next"`
}
