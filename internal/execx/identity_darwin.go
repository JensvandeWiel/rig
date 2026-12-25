package execx

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/JensvandeWiel/rig/internal/core"
)

// Identity implements [core.Processes]. macOS has no /proc; sysctl needs no cgo.
func (Runner) Identity(pid int) (core.ProcessIdentity, bool, error) {
	// Not kern.boottime, which moves when the clock is set.
	boot, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return core.ProcessIdentity{}, false, fmt.Errorf("read the boot ID: %w", err)
	}
	identity := core.ProcessIdentity{Boot: boot}
	process, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	// An unknown ID gives an empty answer, which the wrapper reports as EIO.
	if errors.Is(err, syscall.EIO) || errors.Is(err, syscall.ESRCH) {
		return identity, false, nil
	}
	if err != nil {
		return identity, false, fmt.Errorf("read process %d: %w", pid, err)
	}
	started := process.Proc.P_starttime
	identity.Start = fmt.Sprintf("%d.%d", started.Sec, started.Usec)
	return identity, true, nil
}

// Members implements [core.Processes].
func (Runner) Members(pgid int) ([]int, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return nil, fmt.Errorf("list process group %d: %w", pgid, err)
	}
	out := make([]int, len(processes))
	for i, process := range processes {
		out[i] = int(process.Proc.P_pid)
	}
	return out, nil
}

// HasEnv implements [core.Processes]. macOS hides the environment of its own
// protected programs, such as /bin/sh, but not that of a toolchain's. A program
// that rewrites its title, as Valkey does, overwrites its own; it is then only
// found while the group's leader lives.
func (Runner) HasEnv(pid int, entry string) (bool, error) {
	// The arguments and the environment, each ended by a zero byte.
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	// One that is gone, or is another user's, is none of rig's.
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the environment of process %d: %w", pid, err)
	}
	return slices.Contains(strings.Split(string(data), "\x00"), entry), nil
}
