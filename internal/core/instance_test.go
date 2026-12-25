package core_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

func (w *world) variables(t *testing.T) map[string]string {
	t.Helper()
	env, err := w.app.Environment(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, v := range env.Variables {
		out[v.Name] = v.Value + " from " + v.Source
	}
	return out
}

func TestProvisioningIsStable(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.replace(t, "rig.toml", w.read(t, "rig.toml")+
		"[env.vars]\nFEATURE = \"on\"\n[processes]\nvite = \"x ${PORT_VITE}\"\n")
	w.approve(t)

	before := w.variables(t)
	if len(before) != 1 || before["FEATURE"] != "on from env.vars" {
		t.Fatalf("before provisioning: %v", before)
	}
	first, err := w.app.Provision(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.app.Provision(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("changed:\n%+v\n%+v", first, second)
	}
	web, vite := first.Ports["PORT_WEB"], first.Ports["PORT_VITE"]
	if web%2 != 0 || vite%2 != 0 || web == vite || web < 20000 || vite > 29999 {
		t.Errorf("ports %d %d", web, vite)
	}
	after := w.variables(t)
	if after["DB_DATABASE"] != "my_shop from web" || !strings.HasSuffix(after["PORT_WEB"], " from rig") {
		t.Errorf("after provisioning: %v", after)
	}
}

func TestAWorktreeIsNotProvisioned(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	w.repository.linked = true
	if _, err := w.app.Provision(t.Context(), w.root); core.CodeOf(err) != core.CodeUsage {
		t.Errorf("got %v", err)
	}
}

func TestProvisioningNeedsApproval(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	if _, err := w.app.Provision(t.Context(), w.root); core.CodeOf(err) != core.CodeApprovalNeeded {
		t.Errorf("got %v", err)
	}
}

func TestEnvVarsMayNotSetManagedNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"DB_HOST", "PORT_WEB", "LISP_PORT"} {
		cfg := valid()
		cfg.Env.Vars = map[string]string{name: "x"}
		err := core.ValidateConfig(cfg, fakeFramework{}, []core.Runtime{fakeRuntime{}})
		if core.CodeOf(err) != core.CodeConfig {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestDatabaseName(t *testing.T) {
	t.Parallel()
	if got := core.DatabaseName("my-shop", "new-billing"); got != "my_shop__new_billing" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("a", 60)
	first, second := core.DatabaseName(long, "one"), core.DatabaseName(long, "two")
	if len(first) > 48 || first == second {
		t.Errorf("%q %q", first, second)
	}
}

func TestEnvBlock(t *testing.T) {
	t.Parallel()
	const original = "APP_NAME=Shop\nDB_HOST=db\nexport DB_PORT=1\n"
	variables := []core.EnvVar{{Name: "DB_HOST", Value: "127.0.0.1"}, {Name: "DB_PORT", Value: `a"$b\`}}
	const want = "APP_NAME=Shop\n# rig:was DB_HOST=db\n# rig:was export DB_PORT=1\n" +
		"# rig:begin\nDB_HOST=\"127.0.0.1\"\nDB_PORT=\"a\\\"\\$b\\\\\"\n# rig:end\n"
	got := core.WriteEnvBlock(original, variables)
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if again := core.WriteEnvBlock(got, variables); again != got {
		t.Errorf("applying twice gives %q", again)
	}
	if restored := core.RestoreEnvFile(got); restored != original {
		t.Errorf("restored %q", restored)
	}
	if !slices.Equal([]string{core.RestoreEnvFile("")}, []string{""}) {
		t.Error("an empty file grew")
	}
}
