package cmd

import (
	"context"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
)

func (c *cli) databaseCommand() *cobra.Command {
	command := &cobra.Command{Use: "db", Short: "Work with the development database of this checkout"}
	command.AddCommand(c.databaseShellCommand(), c.databaseSnapshotCommand(), c.databaseResetCommand(),
		c.databaseRestoreCommand())
	return command
}

func (c *cli) databaseShellCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "shell [-- arguments]",
		Short: "Open the database in its own client",
		RunE: func(cmd *cobra.Command, args []string) error {
			shell, err := c.opts.App.Shell(cmd.Context(), c.opts.Dir, c.upOptions())
			if err != nil {
				return err
			}
			return c.runShell(cmd.Context(), shell, args)
		},
	}
}

// runShell replaces rig with the client. What the shell of the user says about
// PostgreSQL could send it elsewhere.
func (c *cli) runShell(ctx context.Context, shell core.DatabaseShell, args []string) error {
	environ := slices.DeleteFunc(envbuild.Merge(c.opts.Environ, shell.Resolved), func(entry string) bool {
		return strings.HasPrefix(entry, "PG")
	})
	return c.opts.Runner.Exec(ctx, slices.Concat(shell.Args, args), append(environ, shell.Env...))
}

func (c *cli) databaseSnapshotCommand() *cobra.Command {
	var force bool
	command := &cobra.Command{
		Use:   "snapshot [name]",
		Short: "Keep a copy of the database; new worktrees start from the one named default",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := core.DefaultSnapshot
			if len(args) > 0 {
				name = args[0]
			}
			saved, err := c.opts.App.Snapshot(cmd.Context(), c.opts.Dir, name, force, c.upOptions())
			if err != nil {
				return err
			}
			return c.print(saved, "Saved the snapshot "+saved.Name+".\n")
		},
	}
	command.Flags().BoolVar(&force, "force", false, "replace a snapshot of that name")
	return command
}

func (c *cli) databaseResetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "reset",
		Short: "Back the database up, empty it, and migrate and seed it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			replaced, err := c.opts.App.Reset(cmd.Context(), c.opts.Dir, c.upOptions())
			if err != nil {
				return err
			}
			return c.print(replaced, "Reset the database.\n"+describeBackup(replaced))
		},
	}
}

func (c *cli) databaseRestoreCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "restore [name]",
		Short: "Load a snapshot or a backup; the last backup without a name",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) > 0 {
				name = args[0]
			}
			replaced, err := c.opts.App.Restore(cmd.Context(), c.opts.Dir, name, c.upOptions())
			if err != nil {
				return err
			}
			return c.print(replaced, "Loaded "+replaced.From+".\n"+describeBackup(replaced))
		},
	}
}

func describeBackup(replaced core.Replaced) string {
	if replaced.Backup == "" {
		return ""
	}
	return "What was there is in " + replaced.Backup + "\n"
}
