package execx

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/JensvandeWiel/rig/internal/core"
)

// The fields of /proc/<pid>/stat that rig reads, counted from the one after the
// command name, which may itself hold spaces.
const (
	_groupField = 2
	_startField = 19
)

// Identity implements [core.Processes].
func (Runner) Identity(pid int) (core.ProcessIdentity, bool, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return core.ProcessIdentity{}, false, fmt.Errorf("read the boot ID: %w", err)
	}
	identity := core.ProcessIdentity{Boot: strings.TrimSpace(string(boot))}
	fields, found, err := stat(pid)
	if err != nil || !found {
		return identity, false, err
	}
	identity.Start = fields[_startField]
	return identity, true, nil
}

// Members implements [core.Processes].
func (Runner) Members(pgid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	var out []int
	for _, entry := range entries {
		pid, notAPID := strconv.Atoi(entry.Name())
		if notAPID != nil {
			continue
		}
		// One that ended meanwhile, or that may not be read, is none of rig's.
		fields, found, statErr := stat(pid)
		if statErr == nil && found && fields[_groupField] == strconv.Itoa(pgid) {
			out = append(out, pid)
		}
	}
	return out, nil
}

// HasEnv implements [core.Processes].
func (Runner) HasEnv(pid int, entry string) (bool, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	// One that is gone, or is another user's, is none of rig's.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the environment of process %d: %w", pid, err)
	}
	return slices.Contains(strings.Split(string(data), "\x00"), entry), nil
}

// stat returns the fields of a process after its name; false when there is no
// such process.
func stat(pid int) ([]string, bool, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return []string{}, false, nil
	}
	if err != nil {
		return []string{}, false, fmt.Errorf("read process %d: %w", pid, err)
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(fields) <= _startField {
		return []string{}, false, fmt.Errorf("unexpected content of /proc/%d/stat", pid)
	}
	return fields, true, nil
}
