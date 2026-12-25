package execx

import (
	"errors"
	"fmt"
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
	identity.Session, err = unix.Getsid(pid)
	if errors.Is(err, syscall.ESRCH) {
		return identity, false, nil
	}
	if err != nil {
		return identity, false, fmt.Errorf("read the session of process %d: %w", pid, err)
	}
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
