package cmd

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
	"github.com/JensvandeWiel/rig/internal/execx"
)

func (c *cli) envCommand() *cobra.Command {
	var shell string
	var noToolchain bool
	command := &cobra.Command{
		Use:   "env",
		Short: "Show the environment, or export it for a shell",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if shell != "" && !slices.Contains([]string{"bash", "zsh"}, shell) {
				return &core.Error{Code: core.CodeUsage, Message: "--export takes bash or zsh"}
			}
			env, err := c.opts.App.Toolchain(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			if noToolchain {
				env = core.Environment{}
			}
			if shell != "" {
				return c.print(env, envbuild.Export(env))
			}
			var text strings.Builder
			for _, dir := range env.Path {
				text.WriteString("PATH  " + dir + "  (toolchain)\n")
			}
			return c.print(env, text.String())
		},
	}
	command.Flags().StringVar(&shell, "export", "", "print export lines for bash or zsh")
	command.Flags().BoolVar(&noToolchain, "no-toolchain", false, "leave out the toolchain, for your own flake")
	return command
}

// run runs args with the project's environment.
func (c *cli) run(cmd *cobra.Command, args []string) error {
	env, err := c.opts.App.Toolchain(cmd.Context(), c.opts.Dir)
	if err != nil {
		return err
	}
	code, err := c.opts.Runner.Run(cmd.Context(), execx.Command{
		Args:   args,
		Env:    envbuild.Merge(c.opts.Environ, env),
		Stdin:  c.opts.Stdin,
		Stdout: c.opts.Stdout,
		Stderr: c.opts.Stderr,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return exitError(code)
	}
	return nil
}

func (c *cli) execCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "exec -- command [args...]",
		Short: "Run a command with the project's toolchain",
		Args:  cobra.MinimumNArgs(1),
		RunE:  c.run,
	}
	// Flags after the command name belong to that command.
	command.Flags().SetInterspersed(false)
	return command
}

func (c *cli) shellCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "shell",
		Short: "Start a shell with the project's toolchain",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			shell := "/bin/sh"
			for _, entry := range c.opts.Environ {
				if value, ok := strings.CutPrefix(entry, "SHELL="); ok && value != "" {
					shell = value
				}
			}
			return c.run(cmd, []string{shell})
		},
	}
}

func (c *cli) direnvCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "direnv",
		Short: "Write .envrc for direnv",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			written, err := c.opts.App.Direnv(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			result := map[string]bool{"written": written}
			if !written {
				return c.print(result, ".envrc is up to date.\n")
			}
			return c.print(result, "Wrote .envrc.\nNext: run `direnv allow`.\n")
		},
	}
}
