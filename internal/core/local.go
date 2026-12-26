package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Command is something a runtime adds to rig, under the runtime's name. It
// changes what rig.local.toml says about that runtime.
type Command struct {
	Name, Short string
	// Choices are the arguments it takes, one at a time.
	Choices []string
	// Local is what a choice sets in the runtime's section of rig.local.toml.
	Local func(choice string) Section
}

// Commander is a runtime with commands of its own.
type Commander interface {
	Commands() []Command
}

// RuntimeCommand is a [Command] and the runtime it belongs to.
type RuntimeCommand struct {
	Command

	Runtime string
}

// Commands lists the commands of every runtime rig knows.
func (a *App) Commands() []RuntimeCommand {
	var out []RuntimeCommand
	for _, runtime := range a.deps.Runtimes {
		if commander, ok := runtime.(Commander); ok {
			for _, command := range commander.Commands() {
				out = append(out, RuntimeCommand{Runtime: runtime.Name(), Command: command})
			}
		}
	}
	return out
}

// Uses reports whether the project around dir has a runtime. It needs no
// approval, since it only decides what help lists.
func (a *App) Uses(ctx context.Context, dir, runtime string) bool {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return false
	}
	data, err := readProject(checkout.Root, ConfigFile)
	if err != nil || data == nil {
		return false
	}
	cfg, err := a.deps.Codec.DecodeConfig(data)
	if err != nil {
		return false
	}
	framework, _, err := a.adapters(cfg.Framework)
	if err != nil {
		return false
	}
	return slices.Contains(framework.Runtimes(), runtime)
}

// local reads rig.local.toml and checks that it has only what the project's
// runtimes allow. It is outside the lock and the approval.
func (a *App) local(p *Project) (map[string]Section, error) {
	data, err := readProject(p.Checkout.Root, LocalFile)
	if err != nil || data == nil {
		return map[string]Section{}, err
	}
	local, err := a.deps.Codec.DecodeLocal(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", LocalFile, err)
	}
	for name, section := range local {
		i := slices.IndexFunc(p.Runtimes, func(r Runtime) bool { return r.Schema().Section == name })
		if i < 0 || p.Runtimes[i].Schema().ValidateLocal == nil {
			return nil, ConfigErrorf("%s: [%s] is not allowed", LocalFile, name)
		}
		if err = p.Runtimes[i].Schema().ValidateLocal(section); err != nil {
			return nil, fmt.Errorf("%s: %w", LocalFile, err)
		}
	}
	return local, nil
}

// command finds the command of a runtime that takes choice.
func (a *App) command(runtime, name, choice string) (RuntimeCommand, bool) {
	for _, command := range a.Commands() {
		if command.Runtime == runtime && command.Name == name && slices.Contains(command.Choices, choice) {
			return command, true
		}
	}
	return RuntimeCommand{}, false
}

// Changed is what [App.RunCommand] did.
type Changed struct {
	// Restarted says that what ran for the checkout runs again.
	Restarted bool `json:"restarted"`
}

// RunCommand runs a command of a runtime for the checkout around dir: it writes
// rig.local.toml and restarts what runs.
func (a *App) RunCommand(
	ctx context.Context, dir, runtime, name, choice string, opts UpOptions,
) (Changed, error) {
	command, ok := a.command(runtime, name, choice)
	if !ok {
		return Changed{}, &Error{Code: CodeUsage, Message: "unknown command " + runtime + " " + name + " " + choice}
	}
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Changed{}, err
	}
	j := slices.IndexFunc(project.Runtimes, func(r Runtime) bool { return r.Name() == runtime })
	if j < 0 {
		return Changed{}, &Error{Code: CodeUsage, Message: "not a " + strings.ToUpper(runtime) + " project"}
	}
	// Nothing is written for a configuration nobody approved.
	if _, err = a.Environment(ctx, dir); err != nil {
		return Changed{}, err
	}
	data, err := readProject(project.Checkout.Root, LocalFile)
	if err != nil {
		return Changed{}, err
	}
	data, err = a.deps.Codec.SetLocal(data, project.Runtimes[j].Schema().Section, command.Local(choice))
	if err != nil {
		return Changed{}, fmt.Errorf("%s: %w", LocalFile, err)
	}
	if err = writeFile(project.Checkout.Root, LocalFile, data); err != nil {
		return Changed{}, err
	}
	restarted, err := a.restart(ctx, dir, opts)
	return Changed{Restarted: restarted}, err
}
