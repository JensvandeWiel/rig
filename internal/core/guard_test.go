package core_test

import (
	"context"
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
)

// guarding is a runtime that keeps what it was asked to guard.
type guarding struct {
	fakeRuntime

	requests chan core.GuardRequest
}

func (g guarding) Guard(_ context.Context, request core.GuardRequest) (map[string]string, error) {
	g.requests <- request
	return map[string]string{"LISP_GUARD": "on"}, nil
}

func TestEnvironmentGuardsTheCheckout(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.replace(t, "rig.toml", w.read(t, "rig.toml")+"[env.vars]\nFEATURE = \"on\"\n")
	runtime := guarding{requests: make(chan core.GuardRequest, 1)}
	w.app = core.New(core.Deps{
		Repository: w.repository, Registry: w.registry, Codec: config.Codec{}, Provider: w.provider,
		Frameworks: []core.Framework{fakeFramework{}}, Runtimes: []core.Runtime{runtime},
		PortFree: func(int) bool { return true }, Version: "0.2.0",
	})
	w.approve(t)

	resolved, err := w.app.Environment(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Toolchain.Vars["LISP_GUARD"] != "on" {
		t.Errorf("the guard's variables are missing: %v", resolved.Toolchain.Vars)
	}
	// env.vars are the user's: the guard leaves them as they are.
	request := <-runtime.requests
	if request.Provisioned || len(request.Variables) != 0 || request.Root != w.root {
		t.Errorf("before provisioning: %+v", request)
	}

	if _, err = w.app.Provision(t.Context(), w.root); err != nil {
		t.Fatal(err)
	}
	if _, err = w.app.Environment(t.Context(), w.root); err != nil {
		t.Fatal(err)
	}
	request = <-runtime.requests
	if !request.Provisioned || len(request.Variables) == 0 {
		t.Errorf("after provisioning: %+v", request)
	}
	for _, v := range request.Variables {
		if v.Source == core.SourceVars {
			t.Errorf("%s from env.vars is guarded", v.Name)
		}
	}
}
