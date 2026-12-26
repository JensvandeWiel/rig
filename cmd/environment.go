package cmd

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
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
			env, err := c.opts.App.Environment(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			if noToolchain {
				env.Toolchain = guardOnly(env)
			}
			if shell != "" {
				return c.print(env, envbuild.Export(c.opts.Environ, env))
			}
			return c.print(env, describe(env))
		},
	}
	command.Flags().StringVar(&shell, "export", "", "print export lines for bash or zsh")
	command.Flags().BoolVar(&noToolchain, "no-toolchain", false, "leave out the toolchain, for your own flake")
	return command
}

// guardOnly is what is left of the toolchain for a project with its own flake:
// without the guard a test run there would empty the development database.
func guardOnly(env core.Resolved) core.Environment {
	vars := map[string]string{}
	for _, name := range env.Guard {
		vars[name] = env.Toolchain.Vars[name]
	}
	return core.Environment{Vars: vars}
}

// describe lists an environment with the source of each variable.
func describe(env core.Resolved) string {
	var text strings.Builder
	for _, dir := range env.Toolchain.Path {
		text.WriteString("PATH  " + dir + "  (toolchain)\n")
	}
	for _, v := range env.Variables {
		text.WriteString(v.Name + "=" + v.Value + "  (" + v.Source + ")\n")
	}
	if env.Mode != core.EnvProcess && len(env.Variables) > 0 {
		text.WriteString("env.mode is " + string(env.Mode) + ": rig does not inject these variables.\n")
	}
	return text.String()
}

// run runs args with the project's environment.
func (c *cli) run(cmd *cobra.Command, args []string) error {
	env, err := c.opts.App.Environment(cmd.Context(), c.opts.Dir)
	if err != nil {
		return err
	}
	return c.opts.Runner.Exec(cmd.Context(), args, envbuild.Merge(c.opts.Environ, env))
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
