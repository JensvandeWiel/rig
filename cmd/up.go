package cmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
)

// host runs the steps of `up`.
type host struct {
	runner  Runner
	environ []string
	output  io.Writer
}

// Environ is for the processes, which outlive the shell and get nothing of it.
func (h host) Environ(env core.Resolved) []string {
	return envbuild.Merge(envbuild.Clean(h.environ), env)
}

func (h host) Run(ctx context.Context, dir string, args []string, env core.Resolved) error {
	// Composer and the package manager run scripts of dependencies, which get
	// no secrets of the shell but the two that installing needs.
	base := envbuild.Clean(h.environ)
	for _, entry := range h.environ {
		if strings.HasPrefix(entry, "SSH_AUTH_SOCK=") || strings.HasPrefix(entry, "COMPOSER_AUTH=") {
			base = append(base, entry)
		}
	}
	return h.runner.Run(ctx, dir, args, envbuild.Merge(base, env), h.output, h.output)
}

func (c *cli) upCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Set this checkout up and start its services and processes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			running, err := c.opts.App.Up(cmd.Context(), c.opts.Dir, c.upOptions())
			if err != nil {
				return err
			}
			text := running.Name + " is up.\n"
			if port := running.Ports["PORT_WEB"]; port != 0 {
				text += "http://127.0.0.1:" + strconv.Itoa(port) + "\n"
			}
			return c.print(running, text+"Next: `rig logs -f`, and `rig down` to stop.\n")
		},
	}
}

func (c *cli) downCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop the processes and services of this checkout",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stopped, err := c.opts.App.Down(cmd.Context(), c.opts.Dir, c.opts.Daemon)
			if err != nil {
				return err
			}
			text := "Stopped.\n"
			if !stopped {
				text = "Nothing of this checkout is running.\n"
			}
			return c.print(map[string]bool{"stopped": stopped}, text)
		},
	}
}

// upOptions is what starting and restarting works with.
func (c *cli) upOptions() core.UpOptions {
	return core.UpOptions{
		Supervision: c.opts.Daemon,
		// Standard output is for the result.
		Host:    host{runner: c.opts.Runner, environ: c.opts.Environ, output: c.opts.Stderr},
		Notify:  func(message string) { fmt.Fprintln(c.opts.Stderr, message) },
		Confirm: c.confirm,
	}
}

// confirm asks the human at the terminal; anyone else says no.
func (c *cli) confirm(question string) bool {
	if c.opts.Interactive == nil || !c.opts.Interactive() {
		return false
	}
	fmt.Fprint(c.opts.Stderr, question+" [y/N] ")
	answer, err := bufio.NewReader(c.opts.Stdin).ReadString('\n')
	return err == nil && strings.EqualFold(strings.TrimSpace(answer), "y")
}
