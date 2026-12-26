package framework_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/framework"
)

// init reads .env as Laravel does, or it sets up another database.
func TestConfigureReadsDotenvAsLaravelDoes(t *testing.T) {
	t.Parallel()
	for _, env := range []string{
		"DB_CONNECTION=pgsql # local", "export DB_CONNECTION=pgsql", `"DB_CONNECTION"=pgsql`,
		`DB_CONNECTION="pgsql" # local`, "DB_CONNECTION='pgsql'",
		"DB_CONNECTION=pgsql#local", "DB_CONNECTION=pgsql\t# local", "export\tDB_CONNECTION=pgsql",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := core.Config{Services: make(map[core.ServiceKind]core.Service), Processes: map[string]string{},
			Commands: map[string]string{}, Toolchain: map[string]string{}, Sections: map[string]core.Section{}}
		if err := (framework.Laravel{}).Configure(t.Context(), dir, &cfg, nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := cfg.Services[core.ServicePostgres]; !ok {
			t.Errorf("%q: no PostgreSQL", env)
		}
	}
}
