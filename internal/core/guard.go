package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// TestPlan is what a framework says about its test runs: how to tell one, and
// what keeps it away from development data.
type TestPlan struct {
	// Env is what a test run gets on top of the instance's variables.
	Env []EnvVar
	// Refusal is why tests must not run at all, or empty.
	Refusal string
	// NoCache are variables to point at a file that does not exist, so that
	// nothing cached is read.
	NoCache []string
	// Scripts are programs that only run tests, by name without extension.
	Scripts []string
	// Commands are the commands of a program with which it runs tests.
	Commands map[string][]string
	// Refused are commands of a program that may not run at all.
	Refused map[string][]string
	// ConfigFiles configure the test runner, the first that exists wins.
	ConfigFiles []string
	// Unforced are the names that file may not force on the tests. A trailing
	// "*" matches any rest.
	Unforced []string
}

// GuardRequest is what a runtime needs to guard a checkout.
type GuardRequest struct {
	Root string
	// GitDir is the git directory of the checkout, which tells it from a later
	// one at the same path.
	GitDir    string
	Mode      EnvMode
	Toolchain Environment
	// Provisioned is false before the instance has its ports and databases.
	Provisioned bool
	// Managed are the names rig owns, see [Resolved].
	Managed []string
	// Variables are what rig manages for the instance.
	Variables []EnvVar
	Tests     TestPlan
	// Local is what rig.local.toml says, by section.
	Local map[string]Section
}

// Guarder is a runtime that makes its programs use the data of the checkout
// they run in, whatever their environment says, and keeps tests apart.
type Guarder interface {
	// Guard stores what the checkout's programs need and returns the variables
	// that make them load it.
	Guard(ctx context.Context, request GuardRequest) (map[string]string, error)
}

// guard lets the runtimes guard the checkout, and adds what that takes to the
// toolchain's variables.
func (a *App) guard(ctx context.Context, p *Project, resolved *Resolved) error {
	instance, provisioned, err := a.instance(ctx, p)
	if err != nil {
		return err
	}
	local, err := a.local(p)
	if err != nil {
		return err
	}
	request := GuardRequest{
		Local:       local,
		Root:        p.Checkout.Root,
		GitDir:      p.Checkout.GitDir,
		Mode:        resolved.Mode,
		Toolchain:   resolved.Toolchain,
		Provisioned: provisioned,
	}
	// The guard does not set env.vars, so it may not remove them either.
	if resolved.Mode != EnvOff {
		request.Managed = managedNames(p.Config, p.Framework, p.Runtimes)
	}
	for _, v := range resolved.Variables {
		if v.Source != SourceVars {
			request.Variables = append(request.Variables, v)
		}
	}
	if provisioned {
		request.Tests = p.Framework.Tests(p.Config, instance)
	} else {
		request.Tests = p.Framework.Tests(p.Config, Instance{Root: p.Checkout.Root})
	}
	vars := map[string]string{}
	maps.Copy(vars, resolved.Toolchain.Vars)
	for _, runtime := range p.Runtimes {
		guarder, ok := runtime.(Guarder)
		if !ok {
			continue
		}
		added, guardErr := guarder.Guard(ctx, request)
		if guardErr != nil {
			return fmt.Errorf("guard %s: %w", runtime.Name(), guardErr)
		}
		maps.Copy(vars, added)
		resolved.Guard = append(resolved.Guard, slices.Sorted(maps.Keys(added))...)
	}
	if len(vars) > 0 {
		resolved.Toolchain.Vars = vars
	}
	return nil
}
