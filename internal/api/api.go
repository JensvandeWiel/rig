// Package api is the daemon's HTTP API on a unix socket, its client and its
// server.
package api

import (
	"errors"

	"github.com/JensvandeWiel/rig/internal/core"
)

// Protocol is the version of the API. It changes when a client and a daemon of
// different versions could no longer understand each other.
const Protocol = 1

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
)

// ErrRunning means that another daemon serves this state directory.
var ErrRunning = errors.New("the daemon is already running")

// LogReader reads the logs of an instance.
type LogReader interface {
	Read(instance string, processes []string, after uint64) ([]core.LogEntry, error)
}

type hello struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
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
