package framework_test

import (
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/framework"
)

func TestLaravelTestsStayAwayFromDevelopmentData(t *testing.T) {
	t.Parallel()
	postgres := make(map[core.ServiceKind]core.Service)
	postgres[core.ServicePostgres] = core.Service{Version: "18"}
	instance := core.Instance{Name: "shop", Secrets: map[string]string{core.RoleTest: "secret"}}
	tests := []struct {
		name     string
		cfg      core.Config
		database string
		username string
		refused  bool
	}{
		{"server", core.Config{Test: core.TestService, Services: postgres}, "shop__test", core.RoleTest, false},
		{"unset with server", core.Config{Services: postgres}, "shop__test", core.RoleTest, false},
		{"memory", core.Config{Test: core.TestSQLiteMemory, Services: postgres}, ":memory:", "", false},
		{"no server", core.Config{}, ":memory:", "", false},
		{"server wanted but missing", core.Config{Test: core.TestService}, "", "", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			plan := framework.Laravel{}.Tests(test.cfg, instance)
			env := map[string]string{}
			for _, v := range plan.Env {
				env[v.Name] = v.Value
			}
			if env["DB_DATABASE"] != test.database || env["DB_USERNAME"] != test.username {
				t.Errorf("database %q as %q", env["DB_DATABASE"], env["DB_USERNAME"])
			}
			if url, ok := env["DB_URL"]; !ok || url != "" {
				t.Errorf("DB_URL is %q, set %v", url, ok)
			}
			if (plan.Refusal != "") != test.refused {
				t.Errorf("refusal %q", plan.Refusal)
			}
		})
	}
}
