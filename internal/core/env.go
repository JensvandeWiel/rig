package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// The sources of a variable that are not an adapter's name.
const (
	SourceVars = "env.vars"
	SourceRig  = "rig"
)

// EnvVar is one variable and where it comes from.
type EnvVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source"`
}

// Resolved is the environment of a checkout.
type Resolved struct {
	// Toolchain is what the provider adds to every mode.
	Toolchain Environment `json:"toolchain"`
	// Guard are the names in Toolchain.Vars that keep tests apart. They go also
	// where the toolchain itself does not, to a project's own flake.
	Guard []string `json:"guard,omitempty"`
	Mode  EnvMode  `json:"mode"`
	// Variables are injected into processes in process mode only. In file mode
	// they go into .env, and in off mode they are only shown.
	Variables []EnvVar `json:"variables,omitempty"`
	// Managed are the names rig owns. A trailing "*" matches any rest. Values
	// inherited under these names may belong to another checkout.
	Managed []string `json:"managed,omitempty"`
	// Stamp is a file that `up` touches, for direnv to watch.
	Stamp string `json:"stamp,omitempty"`
}

// MatchesManaged reports whether name is one of the managed names.
func MatchesManaged(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
			return strings.HasPrefix(name, prefix)
		}
		return pattern == name
	})
}

// managedNames lists what rig and the adapters own.
func managedNames(cfg Config, framework Framework, runtimes []Runtime) []string {
	names := append([]string{"PORT_*"}, framework.ManagedEnv(cfg)...)
	for _, runtime := range runtimes {
		names = append(names, runtime.ManagedEnv()...)
	}
	return names
}

// Environment returns the environment of the checkout around dir. Nothing of
// an unapproved configuration is built or returned.
func (a *App) Environment(ctx context.Context, dir string) (Resolved, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Resolved{}, err
	}
	lock, err := a.currentLock(project)
	if err != nil {
		return Resolved{}, err
	}
	if err = a.requireApproval(ctx, project); err != nil {
		return Resolved{}, err
	}
	toolchain, err := a.deps.Provider.Environment(ctx, lock)
	if err != nil {
		return Resolved{}, fmt.Errorf("prepare the toolchain: %w", err)
	}
	variables, err := a.variables(ctx, project)
	if err != nil {
		return Resolved{}, err
	}
	resolved := Resolved{Toolchain: toolchain, Mode: project.Config.Env.Mode, Variables: variables}
	resolved.Stamp = stateFile(project.Checkout, _stampFile)
	// Also in off mode: what a shell inherited under these names may belong to
	// another checkout, and would win over .env.
	resolved.Managed = managedNames(project.Config, project.Framework, project.Runtimes)
	// What rig.toml sets wins over the shell, also where .env is what says it.
	if resolved.Mode != EnvOff {
		resolved.Managed = append(resolved.Managed, slices.Sorted(maps.Keys(project.Config.Env.Vars))...)
	}
	if err = a.guard(ctx, project, &resolved); err != nil {
		return Resolved{}, err
	}
	return resolved, nil
}

// variables lists env.vars and, once the instance is provisioned, what rig
// manages for it.
func (a *App) variables(ctx context.Context, p *Project) ([]EnvVar, error) {
	var out []EnvVar
	for _, name := range slices.Sorted(maps.Keys(p.Config.Env.Vars)) {
		out = append(out, EnvVar{Name: name, Value: p.Config.Env.Vars[name], Source: SourceVars})
	}
	instance, ok, err := a.instance(ctx, p)
	if err != nil || !ok {
		return out, err
	}
	if lacks := lacking(p.Config, instance); len(lacks) > 0 {
		return nil, &Error{
			Code:    CodeUsage,
			Message: "this checkout has no " + strings.Join(lacks, ", ") + " yet, which " + ConfigFile + " now needs",
			Next:    _runUp,
		}
	}
	for _, name := range portNames(p.Config) {
		out = append(out, EnvVar{Name: name, Value: strconv.Itoa(instance.Ports[name]), Source: SourceRig})
	}
	out = append(out, p.Framework.Env(p.Config, instance)...)
	for _, runtime := range p.Runtimes {
		out = append(out, runtime.Env(p.Config, instance)...)
	}
	return out, nil
}

// lacking lists what the configuration needs and the instance was not given,
// because the configuration changed after it was provisioned.
func lacking(cfg Config, instance Instance) []string {
	ports := portNames(cfg)
	var secrets, out []string
	if kind, ok := databaseServer(cfg); ok {
		ports = append(ports, kind.String())
		secrets = append(secrets, RoleAdmin, RoleDev, RoleTest, RoleRead)
	}
	if _, ok := cfg.Services[ServiceValkey]; ok {
		ports = append(ports, ServiceValkey.String())
		secrets = append(secrets, SecretValkey)
	}
	for _, name := range ports {
		if instance.Ports[name] == 0 {
			out = append(out, "port for "+name)
		}
	}
	for _, name := range secrets {
		if instance.Secrets[name] == "" {
			out = append(out, "password for "+name)
		}
	}
	return out
}

// instance reads the provisioned instance of the checkout; false when there is
// none.
func (a *App) instance(ctx context.Context, p *Project) (Instance, bool, error) {
	projectID, err := a.deps.Repository.ProjectID(ctx, p.Checkout)
	if err != nil {
		return Instance{}, false, fmt.Errorf("read the project ID: %w", err)
	}
	instanceID, err := a.deps.Repository.InstanceID(ctx, p.Checkout)
	if err != nil {
		return Instance{}, false, fmt.Errorf("read the instance ID: %w", err)
	}
	if projectID == "" || instanceID == "" {
		return Instance{}, false, nil
	}
	// A copy where the original was has its IDs and its path, and no claim to
	// its data.
	copied, err := a.deps.Repository.Copied(ctx, p.Checkout)
	if err != nil {
		return Instance{}, false, fmt.Errorf("tell a copy from its original: %w", err)
	}
	if copied {
		return Instance{}, false, nil
	}
	project, _, err := a.deps.Registry.Record(ctx, projectID)
	if err != nil {
		return Instance{}, false, fmt.Errorf("read the registry: %w", err)
	}
	instance, found, err := a.deps.Registry.Record(ctx, instanceID)
	if err != nil {
		return Instance{}, false, fmt.Errorf("read the registry: %w", err)
	}
	if !found {
		return Instance{}, false, nil
	}
	// It was found by its IDs and is no copy, so it was moved if the path is
	// another one.
	instance.Root = p.Checkout.Root
	project.ID, instance.ID = projectID, instanceID
	return instanceOf(p.Config, project, instance), true, nil
}
