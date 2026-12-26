package cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
)

// _hook makes `rig wt cd` change the directory of the shell, which only the
// shell itself can.
const _hook = `rig() {
  if [ "$1" = wt ] && [ "$2" = cd ]; then
    local rig_dir
    rig_dir="$(command rig "$@")" || return
    if [ -d "$rig_dir" ]; then cd -- "$rig_dir"; else printf '%s\\n' "$rig_dir"; fi
  else
    command rig "$@"
  fi
}
`

func (c *cli) worktreeCommand() *cobra.Command {
	command := &cobra.Command{Use: "wt", Short: "Work on branches side by side, each with its own data"}
	command.AddCommand(c.worktreeAddCommand(), c.worktreeListCommand(), c.worktreeCdCommand())
	return command
}

func (c *cli) worktreeAddCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "add branch",
		Short: "Make a worktree for a branch and set it up",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			added, err := c.opts.App.AddWorktree(cmd.Context(), c.opts.Dir, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(c.opts.Stderr, "Added "+added.Root)
			running, err := c.opts.App.Up(cmd.Context(), added.Root, c.upOptions())
			if err != nil {
				// The worktree stays: `up` there goes on where this stopped.
				fmt.Fprintln(c.opts.Stderr, "The worktree is in "+added.Root+": fix this and run `rig up` there.")
				return err
			}
			added.Slug, added.WebPort = running.Instance.Slug, running.Ports["PORT_WEB"]
			return c.print(added, fmt.Sprintf("%s is up in %s\nhttp://127.0.0.1:%d\n",
				args[0], added.Root, added.WebPort))
		},
	}
}

func (c *cli) worktreeListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List the worktrees of this project",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			trees, err := c.opts.App.Worktrees(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			return c.print(trees, describeTrees(trees))
		},
	}
}

func describeTrees(trees []core.Listed) string {
	var text strings.Builder
	for _, tree := range trees {
		name := tree.Branch
		if name == "" {
			name = "(detached)"
		}
		port := "not set up"
		if tree.WebPort != 0 {
			port = "port " + strconv.Itoa(tree.WebPort)
		}
		fmt.Fprintf(&text, "%-24s %-12s %s\n", name, port, tree.Root)
	}
	return text.String()
}

func (c *cli) worktreeCdCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "cd name",
		Short: "Go to a worktree; needs `rig hook`",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tree, err := c.opts.App.Worktree(cmd.Context(), c.opts.Dir, args[0])
			if err != nil {
				return err
			}
			return c.print(tree, tree.Root+"\n")
		},
	}
}

func (c *cli) hookCommand() *cobra.Command {
	return &cobra.Command{
		Use:       "hook bash|zsh",
		Short:     "Print the shell function for `rig wt cd`; add eval \"$(rig hook zsh)\" to your shell",
		ValidArgs: []string{"bash", "zsh"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(_ *cobra.Command, args []string) error {
			return c.print(map[string]string{"shell": args[0], "hook": _hook}, _hook)
		},
	}
}
