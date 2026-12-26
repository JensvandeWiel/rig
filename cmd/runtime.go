package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/core"
)

// runtimeCommands are the commands of the runtimes, under their names. Help
// lists those of the project's runtimes only; the others say what is wrong.
func (c *cli) runtimeCommands(ctx context.Context) []*cobra.Command {
	var out []*cobra.Command
	groups := map[string]*cobra.Command{}
	for _, command := range c.opts.App.Commands() {
		group := groups[command.Runtime]
		if group == nil {
			group = &cobra.Command{
				Use:    command.Runtime,
				Short:  "Commands of the " + command.Runtime + " runtime",
				Hidden: !c.opts.App.Uses(ctx, c.opts.Dir, command.Runtime),
			}
			groups[command.Runtime] = group
			out = append(out, group)
		}
		group.AddCommand(c.runtimeCommand(command))
	}
	return out
}

func (c *cli) runtimeCommand(command core.RuntimeCommand) *cobra.Command {
	return &cobra.Command{
		Use:       command.Name + " " + strings.Join(command.Choices, "|"),
		Short:     command.Short,
		ValidArgs: command.Choices,
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			changed, err := c.opts.App.RunCommand(
				cmd.Context(), c.opts.Dir, command.Runtime, command.Name, args[0], c.upOptions(),
			)
			if err != nil {
				return err
			}
			text := fmt.Sprintf("%s is %s.\n", command.Name, args[0])
			if changed.Restarted {
				text += "Restarted the processes.\n"
			}
			return c.print(changed, text)
		},
	}
}
