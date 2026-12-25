package cmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/JensvandeWiel/rig/internal/api"
	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_logLines = 200
	_logPoll  = 250 * time.Millisecond
)

// Daemon is what the commands ask of the daemon.
type Daemon interface {
	core.Supervision
	Logs(
		ctx context.Context, instance string, processes []string, after uint64, limit int,
	) ([]core.LogEntry, error)
}

// instanceStatus is one instance as `status` shows it. It has no passwords.
type instanceStatus struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Root      string               `json:"root"`
	Ports     map[string]int       `json:"ports"`
	Processes []core.ProcessStatus `json:"processes"`
	project   string
}

func (c *cli) daemonCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Run the daemon; rig starts it itself when needed",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			err := c.opts.Serve(ctx)
			if errors.Is(err, api.ErrRunning) {
				return c.print(struct{}{}, "The daemon is already running.\n")
			}
			return err
		},
	}
}

func (c *cli) statusCommand() *cobra.Command {
	var all bool
	command := &cobra.Command{
		Use:   "status",
		Short: "Show this checkout's ports and processes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			instances, err := c.instances(cmd.Context(), all)
			if err != nil {
				return err
			}
			for i := range instances {
				if err = c.processesOf(cmd.Context(), &instances[i]); err != nil {
					return err
				}
			}
			return c.print(instances, describeStatus(instances))
		},
	}
	command.Flags().BoolVar(&all, "all", false, "show every instance on this machine")
	return command
}

// processesOf adds what runs for an instance, with the servers of its project.
func (c *cli) processesOf(ctx context.Context, instance *instanceStatus) error {
	for _, owner := range []string{instance.ID, instance.project} {
		if owner == "" {
			continue
		}
		processes, err := c.opts.Daemon.Processes(ctx, owner)
		if err != nil {
			return err
		}
		instance.Processes = append(instance.Processes, processes...)
	}
	return nil
}

func (c *cli) instances(ctx context.Context, all bool) ([]instanceStatus, error) {
	var found []core.Instance
	if all {
		var err error
		if found, err = c.opts.App.Instances(ctx); err != nil {
			return nil, err
		}
	} else {
		instance, ok, err := c.opts.App.Instance(ctx, c.opts.Dir)
		if err != nil {
			return nil, err
		}
		if ok {
			found = []core.Instance{instance}
		}
	}
	out := make([]instanceStatus, len(found))
	for i, instance := range found {
		out[i] = instanceStatus{
			ID: instance.ID, Name: instance.Name, Root: instance.Root, Ports: instance.Ports,
			project: instance.ProjectID,
		}
	}
	return out, nil
}

func describeStatus(instances []instanceStatus) string {
	if len(instances) == 0 {
		return "Nothing is set up here.\n"
	}
	var text strings.Builder
	for _, instance := range instances {
		text.WriteString(instance.Name + "  " + instance.Root + "\n")
		for _, name := range slices.Sorted(maps.Keys(instance.Ports)) {
			text.WriteString("  " + name + " " + strconv.Itoa(instance.Ports[name]) + "\n")
		}
		if len(instance.Processes) == 0 {
			text.WriteString("  nothing is running\n")
		}
		for _, p := range instance.Processes {
			fmt.Fprintf(&text, "  %-10s %-10s restarts %d\n", p.Key.Name, p.State, p.Restarts)
		}
	}
	return text.String()
}

func (c *cli) logsCommand() *cobra.Command {
	var follow bool
	var count int
	command := &cobra.Command{
		Use:   "logs [process...]",
		Short: "Show the logs of this checkout",
		RunE: func(cmd *cobra.Command, processes []string) error {
			if follow && c.json {
				return &core.Error{Code: core.CodeUsage, Message: "--json does not go with --follow"}
			}
			if count < 0 {
				return &core.Error{Code: core.CodeUsage, Message: "--lines may not be negative"}
			}
			instance, ok, err := c.opts.App.Instance(cmd.Context(), c.opts.Dir)
			if err != nil {
				return err
			}
			if !ok {
				return &core.Error{Code: core.CodeUsage, Message: "nothing is set up here, so there are no logs"}
			}
			return c.logs(cmd.Context(), instance.ID, processes, count, follow)
		},
	}
	command.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new lines")
	command.Flags().IntVarP(&count, "lines", "n", _logLines, "how many earlier lines to show")
	return command
}

// logs prints the last count lines and, with follow, what comes after, until
// ctx ends or an interrupt.
func (c *cli) logs(ctx context.Context, instance string, processes []string, count int, follow bool) error {
	// One line is needed to follow, even when none is to be shown.
	entries, err := c.opts.Daemon.Logs(ctx, instance, processes, 0, max(count, 1))
	if err != nil {
		return err
	}
	var last uint64
	if len(entries) > 0 {
		last = entries[len(entries)-1].Seq
	}
	entries = entries[max(0, len(entries)-count):]
	if err = c.print(entries, describeLogs(entries)); err != nil || !follow {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(_logPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		entries, err = c.opts.Daemon.Logs(ctx, instance, processes, last, 0)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			last = entries[len(entries)-1].Seq
			if err = c.print(entries, describeLogs(entries)); err != nil {
				return err
			}
		}
	}
}

func describeLogs(entries []core.LogEntry) string {
	var text strings.Builder
	for _, e := range entries {
		text.WriteString(e.Time.Local().Format(time.TimeOnly) + " " + e.Process + " | " + e.Text + "\n")
	}
	return text.String()
}
