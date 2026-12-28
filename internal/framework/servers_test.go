package framework_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/lang"
)

func configure(t *testing.T, files map[string]string) core.Config {
	t.Helper()
	cfg := core.Config{
		Services:  make(map[core.ServiceKind]core.Service),
		Sections:  map[string]core.Section{"php": {"server": "artisan"}},
		Processes: map[string]string{},
		Commands:  map[string]string{},
	}
	if err := (framework.Laravel{}).Configure(t.Context(), project(t, files), &cfg, lang.JavaScript{}); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestOctaneAndReverbAreDetected(t *testing.T) {
	t.Parallel()
	const composer = `{"require":{"laravel/octane":"^2","laravel/reverb":"^1"}}`
	cfg := configure(t, map[string]string{"composer.json": composer, ".env": "OCTANE_SERVER=frankenphp\n"})
	if cfg.Sections["php"]["server"] != "frankenphp" || !strings.Contains(cfg.Processes["web"], "octane:start") {
		t.Errorf("web: %v %q", cfg.Sections["php"]["server"], cfg.Processes["web"])
	}
	if !strings.Contains(cfg.Processes["reverb"], "reverb:start") {
		t.Errorf("reverb: %q", cfg.Processes["reverb"])
	}
	// Octane with another server is not rig's to run.
	cfg = configure(t, map[string]string{"composer.json": composer, ".env": "OCTANE_SERVER=swoole\n"})
	if cfg.Sections["php"]["server"] != "artisan" || !strings.Contains(cfg.Processes["web"], "artisan serve") {
		t.Errorf("web: %v %q", cfg.Sections["php"]["server"], cfg.Processes["web"])
	}
}

func TestReverbEnv(t *testing.T) {
	t.Parallel()
	cfg := configure(t, map[string]string{"composer.json": `{"require":{"laravel/reverb":"^1"}}`})
	instance := core.Instance{Name: "shop", Ports: map[string]int{"PORT_WEB": 20000, "PORT_REVERB": 20003}}
	got := map[string]string{}
	for _, v := range (framework.Laravel{}).Env(cfg, instance) {
		if !core.MatchesManaged(framework.Laravel{}.ManagedEnv(cfg), v.Name) {
			t.Errorf("%s is set but not managed", v.Name)
		}
		got[v.Name] = v.Value
	}
	for name, want := range map[string]string{
		"REVERB_HOST": "127.0.0.1", "REVERB_PORT": "20003", "REVERB_SCHEME": "http",
		"REVERB_SERVER_PORT": "20003", "VITE_REVERB_PORT": "20003",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	// Without Reverb, what the project has of its own is left alone.
	if core.MatchesManaged(framework.Laravel{}.ManagedEnv(core.Config{}), "REVERB_HOST") {
		t.Error("REVERB_HOST is managed without Reverb")
	}
}

// octaneRequest is a checkout with Octane installed and a toolchain with
// FrankenPHP, about to start command.
func octaneRequest(t *testing.T, command string) core.ProcessRequest {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	stubs := filepath.Join(root, "vendor", "laravel", "octane", "src", "Commands", "stubs")
	if err := os.MkdirAll(stubs, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(stubs, "Caddyfile"): "{\n\t{$CADDY_GLOBAL_OPTIONS}\n}\n",
		filepath.Join(bin, "frankenphp"):  "",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return core.ProcessRequest{
		Config:  core.Config{Sections: map[string]core.Section{"php": {"server": "frankenphp"}}},
		Command: command, Root: root, StateDir: t.TempDir(),
		Toolchain: core.Environment{Path: []string{bin}},
	}
}

func TestFrankenPHPListensOnLoopbackOnly(t *testing.T) {
	t.Parallel()
	request := octaneRequest(t, `php artisan octane:start --caddyfile="${RIG_CADDYFILE}"`)
	env, err := framework.Laravel{}.PrepareProcess(request)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(request.StateDir, "caddy", "Caddyfile")
	if !slices.Contains(env, "RIG_CADDYFILE="+path) || len(env) != 3 {
		t.Errorf("env %q", env)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(data), "{\n\tdefault_bind 127.0.0.1\n\t{$CADDY_GLOBAL_OPTIONS}\n") {
		t.Errorf("Caddyfile %q, %v", data, err)
	}
}

func TestOtherProcessesNeedNothing(t *testing.T) {
	t.Parallel()
	env, err := framework.Laravel{}.PrepareProcess(octaneRequest(t, "php artisan queue:listen"))
	if err != nil || len(env) != 0 {
		t.Errorf("got %q, %v", env, err)
	}
}

func TestOctaneIsRefused(t *testing.T) {
	t.Parallel()
	const good = `php artisan octane:start --caddyfile="${RIG_CADDYFILE}"`
	tests := map[string]func(*core.ProcessRequest){
		"without rig's Caddyfile": func(r *core.ProcessRequest) { r.Command = "php artisan octane:start" },
		"without the binary":      func(r *core.ProcessRequest) { r.Toolchain.Path = nil },
		"without Octane":          func(r *core.ProcessRequest) { r.Root = r.StateDir },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := octaneRequest(t, good)
			change(&request)
			if _, err := (framework.Laravel{}).PrepareProcess(request); err == nil {
				t.Error("it was allowed")
			}
		})
	}
}
