package framework_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/lang"
)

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

func TestDetect(t *testing.T) {
	t.Parallel()
	const composer = `{"require":{"laravel/framework":"^12"}}`
	tests := map[string]struct {
		files map[string]string
		want  bool
	}{
		"laravel":       {map[string]string{"artisan": "", "composer.json": composer}, true},
		"no artisan":    {map[string]string{"composer.json": composer}, false},
		"other project": {map[string]string{"artisan": "", "composer.json": "{}"}, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := framework.Laravel{}.Detect(t.Context(), project(t, test.files))
			if err != nil || got != test.want {
				t.Errorf("got %t, %v", got, err)
			}
		})
	}
}

func TestConfigure(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{
		".env.example": "DB_CONNECTION=mysql\nQUEUE_CONNECTION=\"redis\"\nMAIL_MAILER=smtp\n",
		"phpunit.xml": `<phpunit><php><env name="DB_CONNECTION" value="sqlite"/>` +
			`<env name="DB_DATABASE" value=":memory:"/></php></phpunit>`,
		"package.json": `{"scripts":{"dev":"vite"}}`,
	})
	cfg := core.Config{
		Services:  make(map[core.ServiceKind]core.Service),
		Sections:  map[string]core.Section{"php": {}},
		Processes: map[string]string{},
		Commands:  map[string]string{},
	}
	if err := (framework.Laravel{}).Configure(t.Context(), dir, &cfg, lang.JavaScript{}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []core.ServiceKind{core.ServiceMySQL, core.ServiceValkey, core.ServiceMailpit} {
		if _, ok := cfg.Services[kind]; !ok {
			t.Errorf("%s is missing", kind)
		}
	}
	if cfg.Test != core.TestSQLiteMemory {
		t.Errorf("test database %q", cfg.Test)
	}
	if cfg.Processes["vite"] != "npm run dev -- --host 127.0.0.1 --port ${PORT_VITE} --strictPort" {
		t.Errorf("vite: %q", cfg.Processes["vite"])
	}
}
