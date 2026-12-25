package core_test

import (
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

func valid() core.Config {
	return core.Config{
		Schema:    core.SchemaVersion,
		Name:      "shop",
		Framework: "web",
		Env:       core.Env{Mode: core.EnvProcess},
		Test:      core.TestService,
	}
}

func services(kind core.ServiceKind, service core.Service) map[core.ServiceKind]core.Service {
	out := make(map[core.ServiceKind]core.Service)
	out[kind] = service
	return out
}

func TestValidateConfig(t *testing.T) {
	t.Parallel()
	vars := func(name string) func(*core.Config) {
		return func(c *core.Config) { c.Env.Vars = map[string]string{name: "x"} }
	}
	tests := map[string]func(*core.Config){
		"schema":            func(c *core.Config) { c.Schema = 2 },
		"name":              func(c *core.Config) { c.Name = "Shop" },
		"framework":         func(c *core.Config) { c.Framework = "other" },
		"env mode":          func(c *core.Config) { c.Env.Mode = "both" },
		"test database":     func(c *core.Config) { c.Test = "memory" },
		"PATH":              vars("PATH"),
		"LD":                vars("LD_PRELOAD"),
		"DYLD":              vars("DYLD_INSERT_LIBRARIES"),
		"runtime protected": vars("LISP_HOME"),
		"not a name":        vars("A B"),
		"unknown section":   func(c *core.Config) { c.Sections = map[string]core.Section{"php": {}} },
		"unknown tool":      func(c *core.Config) { c.Toolchain = map[string]string{"php": "8.4"} },
		"tool version":      func(c *core.Config) { c.Toolchain = map[string]string{"sbcl": `2"; abort`} },
		"copy outside":      func(c *core.Config) { c.Worktree.Copy = []string{"../secrets"} },
		"two databases": func(c *core.Config) {
			c.Services = services(core.ServicePostgres, core.Service{Version: "18"})
			c.Services[core.ServiceMySQL] = core.Service{Version: "8.4"}
		},
		"extension name": func(c *core.Config) {
			c.Services = services(core.ServicePostgres, core.Service{Version: "18", Extensions: []string{"${abort}"}})
		},
	}
	runtimes := []core.Runtime{fakeRuntime{}}
	if err := core.ValidateConfig(valid(), fakeFramework{}, runtimes); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := valid()
			breakIt(&cfg)
			if err := core.ValidateConfig(cfg, fakeFramework{}, runtimes); core.CodeOf(err) != core.CodeConfig {
				t.Errorf("got %v, want a config error", err)
			}
		})
	}
}

func TestSettingsHashIgnoresOrder(t *testing.T) {
	t.Parallel()
	a, errA := core.SettingsHash([]core.Tool{{Name: "a", Extensions: []string{"x", "y"}}, {Name: "b"}})
	b, errB := core.SettingsHash([]core.Tool{{Name: "b"}, {Name: "a", Extensions: []string{"y", "x", "x"}}})
	if errA != nil || errB != nil || a != b {
		t.Errorf("%q %q %v %v", a, b, errA, errB)
	}
}

func TestApprovalHashKeepsFilesApart(t *testing.T) {
	t.Parallel()
	if core.ApprovalHash([]byte("ab"), []byte("c")) == core.ApprovalHash([]byte("a"), []byte("bc")) {
		t.Error("content moved between the files without changing the hash")
	}
}

func TestDiff(t *testing.T) {
	t.Parallel()
	got := core.Diff("f", "1\n2\n3\n4\n5\n6\n", "1\n2\n3\n4\nfive\n6\n")
	const want = "--- f\n...\n 3\n 4\n-5\n+five\n 6\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if same := core.Diff("f", "a", "a"); same != "" {
		t.Errorf("equal files differ: %q", same)
	}
}
