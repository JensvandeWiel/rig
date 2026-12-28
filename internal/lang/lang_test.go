package lang_test

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/lang"
)

func phpConfig(section core.Section) core.Config {
	return core.Config{
		Toolchain: map[string]string{"php": "8.4"},
		Sections:  map[string]core.Section{"php": section},
	}
}

func TestProtectedINIKeysAreRefused(t *testing.T) {
	t.Parallel()
	validate := lang.PHP{}.Schema().Validate
	keys := []string{
		"extension", "zend_extension", "auto_prepend_file", "auto_append_file", "open_basedir",
		"curl.cainfo", "openssl.cafile", "sendmail_path", "opcache.preload", "Extension",
		"mail.force_extra_parameters", "opcache.file_cache", "a\nextension", "a = 1",
	}
	for _, key := range keys {
		err := validate(phpConfig(core.Section{"ini": map[string]any{key: "x"}}))
		if core.CodeOf(err) != core.CodeConfig {
			t.Errorf("%s: got %v", key, err)
		}
	}
	lines := map[string]any{"memory_limit": "1G\nextension=/tmp/x.so"}
	if err := validate(phpConfig(core.Section{"ini": lines})); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("a value of two lines: got %v", err)
	}
	if err := validate(phpConfig(core.Section{"ini": map[string]any{"memory_limit": "1G"}})); err != nil {
		t.Error(err)
	}
}

func TestPHPToolchainAddsTheDatabaseDriver(t *testing.T) {
	t.Parallel()
	cfg := phpConfig(core.Section{"extensions": []any{"intl"}})
	cfg.Services = make(map[core.ServiceKind]core.Service)
	cfg.Services[core.ServicePostgres] = core.Service{Version: "18"}
	tools, err := lang.PHP{}.Toolchain(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"intl", "pdo_pgsql", "pgsql"}; !slices.Equal(tools[0].Extensions, want) {
		t.Errorf("extensions %v, want %v", tools[0].Extensions, want)
	}
}

func TestJavaScriptToolsAndScripts(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		runtime, manager string
		tools            []string
		script           string
	}{
		"npm":      {"node", "npm", []string{"node"}, "npm run dev -- --port 1"},
		"pnpm":     {"node", "pnpm", []string{"node", "pnpm"}, "pnpm run dev --port 1"},
		"yarn":     {"node", "yarn", []string{"node", "yarn"}, "yarn run dev --port 1"},
		"bun pm":   {"node", "bun", []string{"node", "bun"}, "bun run dev --port 1"},
		"bun only": {"bun", "bun", []string{"bun"}, "bun --bun run dev --port 1"},
		"bun npm":  {"bun", "npm", []string{"node", "bun"}, "bun --bun run dev --port 1"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := core.Config{
				Toolchain: map[string]string{},
				Sections: map[string]core.Section{
					"js": {"runtime": test.runtime, "package_manager": test.manager},
				},
			}
			for _, tool := range test.tools {
				cfg.Toolchain[tool] = "1"
			}
			js := lang.JavaScript{}
			if err := js.Schema().Validate(cfg); err != nil {
				t.Fatal(err)
			}
			tools, err := js.Toolchain(cfg)
			if err != nil {
				t.Fatal(err)
			}
			names := make([]string, 0, len(tools))
			for _, tool := range tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, test.tools) {
				t.Errorf("tools %v, want %v", names, test.tools)
			}
			if got := js.RunScript(cfg, "dev", "--port", "1"); got != test.script {
				t.Errorf("script %q, want %q", got, test.script)
			}
		})
	}
}

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAVersionFileThatIsNoFile(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{"package.json": "{}", "package-lock.json": "{}"})
	if err := syscall.Mkfifo(filepath.Join(dir, ".nvmrc"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := core.Config{Toolchain: map[string]string{}, Sections: map[string]core.Section{}}
	if err := (lang.JavaScript{}).Configure(t.Context(), dir, &cfg); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("got %v", err)
	}
}

func TestJavaScriptDetection(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{
		"package.json": `{"packageManager":"pnpm@9.1.0"}`, "pnpm-lock.yaml": "", ".nvmrc": "v22.3\n",
	})
	cfg := core.Config{Toolchain: map[string]string{}, Sections: map[string]core.Section{}}
	if err := (lang.JavaScript{}).Configure(t.Context(), dir, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Toolchain["node"] != "22" || cfg.Toolchain["pnpm"] != "9" {
		t.Errorf("toolchain %v", cfg.Toolchain)
	}

	two := project(t, map[string]string{"package.json": "{}", "yarn.lock": "", "bun.lock": ""})
	if err := (lang.JavaScript{}).Configure(t.Context(), two, &cfg); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("two lock files: got %v", err)
	}
}

func TestPHPDetection(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"^8.2": "8.4", "^8.5": "8.5", ">=9": "9.0", "": "8.4", "8.3.*": "8.3", "~8.2.0": "8.2", "~8.2": "8.4",
		"8.3": "8.3", "^7.4 || ^8.0": "8.4", "^7.4": "7.4", ">=8.1 <8.4": "8.1", "8.*": "8.4", "~8.2.0|~8.3.0": "8.2",
		"<8.4": "8.3", "<=8.3": "8.3", "<8.3.5": "8.3", "<8.0": "7.4", "<9.0": "8.4",
	}
	for constraint, want := range tests {
		dir := project(t, map[string]string{
			"composer.json": `{"require":{"php":"` + constraint + `","ext-redis":"*","ext-json":"*"}}`,
		})
		cfg := core.Config{Toolchain: map[string]string{}, Sections: map[string]core.Section{}}
		if err := (lang.PHP{}).Configure(t.Context(), dir, &cfg); err != nil {
			t.Fatal(err)
		}
		if got := cfg.Toolchain["php"]; got != want {
			t.Errorf("%q: php %q, want %q", constraint, got, want)
		}
		// ext-json is part of PHP and has no package.
		if got, ok := cfg.Sections["php"]["extensions"].([]string); !ok || !slices.Equal(got, []string{"redis"}) {
			t.Errorf("extensions %v", got)
		}
	}
}

func TestFrankenPHPComesWithItsServer(t *testing.T) {
	t.Parallel()
	for server, want := range map[string]int{"artisan": 2, "frankenphp": 3} {
		cfg := phpConfig(core.Section{"server": server})
		tools, err := lang.PHP{}.Toolchain(cfg)
		if err != nil || len(tools) != want {
			t.Errorf("%s: tools %v, %v", server, tools, err)
		}
		if err = (lang.PHP{}).Schema().Validate(cfg); err != nil {
			t.Errorf("%s: %v", server, err)
		}
	}
}
