package lang_test

import (
	"slices"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/lang"
)

// A forked PHP worker on macOS crashes when libpq looks for Kerberos.
func TestPHPWithPostgresAsksForNoKerberos(t *testing.T) {
	t.Parallel()
	set := func(cfg core.Config) bool {
		return slices.ContainsFunc(lang.PHP{}.Env(cfg, core.Instance{}), func(v core.EnvVar) bool {
			return v.Name == "PGGSSENCMODE" && v.Value == "disable"
		})
	}
	with := core.Config{Services: make(map[core.ServiceKind]core.Service)}
	with.Services[core.ServicePostgres] = core.Service{Version: "18"}
	if !set(with) || set(core.Config{}) {
		t.Error("PGGSSENCMODE goes with PostgreSQL only")
	}
	if !slices.Contains(lang.PHP{}.ManagedEnv(), "PGGSSENCMODE") {
		t.Error("an inherited value would win")
	}
}
