// Package execx is the only package that starts subprocesses.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// Command is an interactive command, connected to the given streams.
type Command struct {
	Args   []string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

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

// Run runs a command in the foreground and returns its exit code. The command
// is looked up in the PATH of its own environment. Interrupts from the terminal
// reach the command directly, so rig catches them, does nothing and waits.
func (Runner) Run(ctx context.Context, command Command) (int, error) {
	if len(command.Args) == 0 {
		return 0, errors.New("no command")
	}
	path, err := lookPath(command.Args[0], command.Env)
	if err != nil {
		return 0, err
	}
	// Not signal.Ignore: the command would inherit that. Nobody reads the channel,
	// and what does not fit in it is dropped.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(interrupts)

	cmd := exec.CommandContext(ctx, path, command.Args[1:]...)
	cmd.Args[0] = command.Args[0]
	cmd.Env = command.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = command.Stdin, command.Stdout, command.Stderr
	err = cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if status, isUnix := exit.Sys().(syscall.WaitStatus); isUnix && status.Signaled() {
			// The shell convention for a command ended by a signal.
			const signalled = 128
			return signalled + int(status.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	if err != nil {
		return 0, fmt.Errorf("run %s: %w", command.Args[0], err)
	}
	return 0, nil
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
