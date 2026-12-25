package cmd

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
)

const _approveNext = "Next: read rig.toml and run `rig approve`.\n"

func (c *cli) initCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Adopt the project in this folder",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result, err := c.opts.App.Init(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			if len(result.Written) == 0 {
				return c.unchanged(cmd, result, "Nothing to do")
			}
			return c.print(result, "Wrote "+strings.Join(result.Written, ", ")+".\n"+_approveNext)
		},
	}
}

func (c *cli) lockCommand() *cobra.Command {
	return c.pinCommand("lock", "Lock the toolchain, keeping the pinned versions", false)
}

func (c *cli) updateCommand() *cobra.Command {
	return c.pinCommand("update", "Pin the latest versions", true)
}

func (c *cli) pinCommand(name, short string, update bool) *cobra.Command {
	return &cobra.Command{
		Use:   name,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result, err := c.opts.App.Lock(cmd.Context(), c.opts.Dir, update)
			if err != nil {
				return err
			}
			if !result.Changed {
				return c.unchanged(cmd, result, "rig.lock is up to date")
			}
			return c.print(result, "Wrote rig.lock.\n"+_approveNext)
		},
	}
}

// unchanged reports that nothing was written, and what a person still has to do.
func (c *cli) unchanged(cmd *cobra.Command, result any, said string) error {
	review, err := c.opts.App.Review(cmd.Context(), c.opts.Dir)
	if err != nil {
		return err
	}
	if review.Approved {
		return c.print(result, said+".\n")
	}
	return c.print(result, said+", and not approved yet.\n"+_approveNext)
}

func (c *cli) approveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "approve",
		Short: "Approve rig.toml and rig.lock",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			review, err := c.opts.App.Review(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			if review.Approved {
				return c.print(review, "Already approved.\n")
			}
			if !c.opts.Interactive() {
				return &core.Error{
					Code:    core.CodeApprovalNeeded,
					Message: "approving needs a person at a terminal",
					Next:    "run `rig approve` yourself",
				}
			}
			// The question goes to standard error, so --json output stays clean.
			fmt.Fprintf(c.opts.Stderr, "%s\nThese settings decide what runs on this machine. Composer and package\n"+
				"manager scripts of the repository also run, and are not shown here.\nApprove? [y/N] ", review.Diff)
			answer, err := bufio.NewReader(c.opts.Stdin).ReadString('\n')
			if err != nil {
				return fmt.Errorf("read the answer: %w", err)
			}
			if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
				return &core.Error{Code: core.CodeApprovalNeeded, Message: "not approved"}
			}
			if err = c.opts.App.Approve(cmd.Context(), review); err != nil {
				return err
			}
			review.Approved = true
			return c.print(review, "Approved.\n")
		},
	}
}
