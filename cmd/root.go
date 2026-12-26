// Package cmd holds rig's cobra commands.
package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
)

// The exit codes.
const (
	_exitFailure  = 1
	_exitUsage    = 2
	_exitApproval = 3
)

// Runner replaces rig with a command. It returns only when that fails.
type Runner interface {
	Exec(ctx context.Context, args, env []string) error
	// Run runs a command in dir and waits for it.
	Run(ctx context.Context, dir string, args, env []string, stdout, stderr io.Writer) error
}

// Options is what the commands work with.
type Options struct {
	App    *core.App
	Runner Runner
	Daemon Daemon
	// Serve runs the daemon until ctx ends.
	Serve func(ctx context.Context) error
	// Dir is the working directory.
	Dir string
	// Environ is the environment of the caller.
	Environ []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	// Interactive reports whether a human is at the terminal.
	Interactive func() bool
}

type cli struct {
	opts Options
	json bool
}

// Run runs rig with args and returns the exit code.
func Run(ctx context.Context, opts Options, args []string) int {
	c := &cli{opts: opts}
	ran := false
	root := c.root(ctx, &ran)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	// What fails before a command runs is a mistake in how it was called.
	if !ran && core.CodeOf(err) == "" {
		err = &core.Error{Code: core.CodeUsage, Message: err.Error(), Next: "see `rig --help`"}
	}
	// Cobra may fail before it has read the flag.
	c.json = c.json || !ran && asksForJSON(args)
	c.report(err)
	switch core.CodeOf(err) {
	case core.CodeUsage, core.CodeConfig, core.CodeNotProject, core.CodeLockStale:
		return _exitUsage
	case core.CodeApprovalNeeded:
		return _exitApproval
	case core.CodeProvider:
		return _exitFailure
	default:
		return _exitFailure
	}
}

// asksForJSON reports whether --json is among rig's own arguments.
func asksForJSON(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--json":
			return true
		case "--":
			return false
		}
	}
	return false
}

// report prints an error for a human, or as JSON.
func (c *cli) report(err error) {
	next := ""
	if coded, ok := errors.AsType[*core.Error](err); ok {
		next = coded.Next
	}
	if c.json {
		// Nothing is left to do when writing the error itself fails.
		_ = json.NewEncoder(c.opts.Stdout).Encode(map[string]any{
			"error": map[string]string{"code": string(core.CodeOf(err)), "message": err.Error(), "next": next},
		})
		return
	}
	fmt.Fprintf(c.opts.Stderr, "rig: %v\n", err)
	if next != "" {
		fmt.Fprintf(c.opts.Stderr, "Next: %s.\n", next)
	}
}

func (c *cli) root(ctx context.Context, ran *bool) *cobra.Command {
	root := &cobra.Command{
		Use:           "rig",
		Short:         "Reproducible local environments for Laravel projects",
		Version:       Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(*cobra.Command, []string) {
			*ran = true
		},
	}
	root.SetIn(c.opts.Stdin)
	root.SetOut(c.opts.Stdout)
	root.SetErr(c.opts.Stderr)
	root.PersistentFlags().BoolVar(&c.json, "json", false, "print JSON")
	root.AddCommand(
		c.initCommand(),
		c.lockCommand(),
		c.updateCommand(),
		c.approveCommand(),
		c.envCommand(),
		c.shellCommand(),
		c.execCommand(),
		c.direnvCommand(),
		c.upCommand(),
		c.downCommand(),
		c.worktreeCommand(), c.databaseCommand(),
		c.hookCommand(),
		c.statusCommand(),
		c.logsCommand(),
		c.daemonCommand(),
	)
	root.AddCommand(c.runtimeCommands(ctx)...)
	return root
}

// print writes value as JSON with --json, and text otherwise.
func (c *cli) print(value any, text string) error {
	if !c.json {
		_, err := io.WriteString(c.opts.Stdout, text)
		if err != nil {
			return fmt.Errorf("write the output: %w", err)
		}
		return nil
	}
	if err := json.NewEncoder(c.opts.Stdout).Encode(value); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}
