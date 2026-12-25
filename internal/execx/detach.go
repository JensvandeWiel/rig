package execx

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

const _logPerm = 0o600

// Detach starts a command that outlives rig: in a session of its own, with env
// as its whole environment and its output appended to logPath.
func (Runner) Detach(ctx context.Context, logPath string, env []string, name string, args ...string) error {
	log, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, _logPerm)
	if err != nil {
		return fmt.Errorf("open %s: %w", logPath, err)
	}
	defer func() { _ = log.Close() }()
	cmd := exec.CommandContext(context.WithoutCancel(ctx), name, args...)
	cmd.Env, cmd.Dir = env, "/"
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	// Nothing waits for it: it lives on when rig ends.
	if err = cmd.Process.Release(); err != nil {
		return fmt.Errorf("release %s: %w", name, err)
	}
	return nil
}
