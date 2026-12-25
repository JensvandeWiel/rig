// Package core holds rig's use cases, domain types and ports. It imports no
// other internal package: adapters implement its interfaces.
package core

import (
	"errors"
	"fmt"
)

// Code is the stable identifier of an error, shared by the CLI and MCP.
type Code string

// The error codes.
const (
	CodeConfig         Code = "config"
	CodeUsage          Code = "usage"
	CodeApprovalNeeded Code = "approval_needed"
	CodeNotProject     Code = "not_a_project"
	CodeLockStale      Code = "lock_stale"
	CodeProvider       Code = "provider"
)

// Error is a failure with a code and a suggested next step.
type Error struct {
	Code    Code
	Message string
	Next    string
	Err     error
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}
	return e.Message
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// ConfigErrorf reports a mistake in rig.toml.
func ConfigErrorf(format string, args ...any) *Error {
	return &Error{Code: CodeConfig, Message: fmt.Sprintf(format, args...)}
}

// CodeOf returns the code of err, or an empty code when it has none.
func CodeOf(err error) Code {
	if coded, ok := errors.AsType[*Error](err); ok {
		return coded.Code
	}
	return ""
}
