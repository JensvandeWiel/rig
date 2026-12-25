// Package execx is the only package that starts subprocesses.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Runner starts subprocesses.
type Runner struct{}

// Output runs a command in dir and returns what it prints. The error carries
// what it wrote to standard error.
func (Runner) Output(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// Exec replaces rig with a command, so that signals and the exit code are the
// command's own. It returns only when that fails. The command is looked up in
// the PATH of its own environment.
func (Runner) Exec(ctx context.Context, args, env []string) error {
	if len(args) == 0 {
		return errors.New("no command")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("run %s: %w", args[0], err)
	}
	path, err := lookPath(args[0], env)
	if err != nil {
		return err
	}
	return fmt.Errorf("run %s: %w", args[0], syscall.Exec(path, args, env))
}

func lookPath(name string, env []string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		return name, nil
	}
	var path string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = value
		}
	}
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s: %w", name, fs.ErrNotExist)
}
