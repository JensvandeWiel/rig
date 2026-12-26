package core_test

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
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
	// A shell's own value of a variable of rig.toml is taken away.
	env, err := w.app.Environment(t.Context(), w.root)
	if err != nil || !core.MatchesManaged(env.Managed, "FEATURE") {
		t.Errorf("managed %q, %v", env.Managed, err)
	}
}

func TestAWorktreeHasItsOwnNames(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	w.repository.linked, w.repository.branch = true, "feature/Billing"
	instance, err := w.app.Provision(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if instance.Slug != "billing" || instance.TestDatabase() != "my_shop__billing__test" {
		t.Errorf("slug %q, test database %q", instance.Slug, instance.TestDatabase())
	}
	// The slug stays when the worktree changes branch.
	w.repository.branch = "other"
	if again, provisionErr := w.app.Provision(t.Context(), w.root); provisionErr != nil || again.Slug != "billing" {
		t.Errorf("slug %q, %v", again.Slug, provisionErr)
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

// A copy of a checkout keeps the IDs, but may share nothing with the original.
func TestACopyGetsItsOwnInstance(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	first, err := w.app.Provision(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	copied := w.root + " copy"
	if err = os.CopyFS(copied, os.DirFS(w.root)); err != nil {
		t.Fatal(err)
	}
	w.repository.copied, w.repository.root = true, copied

	second, err := w.app.Provision(t.Context(), copied)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID || second.Name == first.Name || second.Ports["PORT_WEB"] == first.Ports["PORT_WEB"] {
		t.Errorf("shared:\n%+v\n%+v", first, second)
	}
	if got := w.registry.records[first.ID].Root; got != w.root {
		t.Errorf("the original moved to %q", got)
	}
	// The copy stays approved under its new ID.
	if _, err = w.app.Environment(t.Context(), copied); err != nil {
		t.Error(err)
	}
}

func TestAMovedCheckoutKeepsItsInstance(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	first, err := w.app.Provision(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	moved := w.root + " moved"
	if err = os.Rename(w.root, moved); err != nil {
		t.Fatal(err)
	}
	w.repository.root, w.root = moved, moved
	second, err := w.app.Provision(t.Context(), moved)
	if err != nil || second.ID != first.ID || second.Ports["PORT_WEB"] != first.Ports["PORT_WEB"] {
		t.Errorf("%+v %v", second, err)
	}
}

func TestProvisioningReturnsWhatWasStored(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	w.registry.beforeSave = func() {
		w.registry.records = map[string]core.Record{
			"project":  {ID: "project", Name: "theirs"},
			"instance": {ID: "instance", Project: "project", Ports: map[string]int{"PORT_WEB": 25000}},
		}
	}
	got, err := w.app.Provision(t.Context(), w.root)
	if err != nil || got.Name != "theirs" || got.Ports["PORT_WEB"] != 25000 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestConfigurationAddedLaterIsNotGuessed(t *testing.T) {
	t.Parallel()
	for name, added := range map[string]string{
		"a port":     "[processes]\nvite = \"x ${PORT_VITE}\"\n",
		"a database": "[services.postgres]\nversion = \"18\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := initialised(t)
			w.approve(t)
			if _, err := w.app.Provision(t.Context(), w.root); err != nil {
				t.Fatal(err)
			}
			w.replace(t, "rig.toml", w.read(t, "rig.toml")+added)
			if _, err := w.app.Lock(t.Context(), w.root, false); err != nil {
				t.Fatal(err)
			}
			w.approve(t)
			if env, err := w.app.Environment(t.Context(), w.root); core.CodeOf(err) != core.CodeUsage {
				t.Errorf("got %v with %v", env.Variables, err)
			}
		})
	}
}

func TestTheToolsOfTheLockMustBeThoseOfTheConfiguration(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.replace(t, "rig.lock", strings.Replace(w.read(t, "rig.lock"), `"sbcl"`, `"other"`, 1))
	if _, err := w.app.Review(t.Context(), w.root); core.CodeOf(err) != core.CodeLockStale {
		t.Errorf("got %v", err)
	}
}

func TestEnvFileMarkers(t *testing.T) {
	t.Parallel()
	variables := []core.EnvVar{{Name: "DB_HOST", Value: "x"}}
	// A block without an end loses nothing, not even after another is written.
	const unbalanced = "A=1\n# rig:begin\nB=2\n"
	written := core.WriteEnvBlock(unbalanced, variables)
	if got := core.RestoreEnvFile(written); got != unbalanced {
		t.Errorf("restored %q", got)
	}
	// Lines below a stray marker are brought back too.
	const stray = "# rig:begin\nDB_HOST=mine\n"
	if got := core.RestoreEnvFile(core.WriteEnvBlock(stray, variables)); got != stray {
		t.Errorf("restored %q", got)
	}
	// An editor may save the file with other line endings.
	windows := strings.ReplaceAll(core.WriteEnvBlock("A=1\n", variables), "\n", "\r\n")
	if got := core.RestoreEnvFile(windows); got != "A=1\r\n" {
		t.Errorf("restored %q", got)
	}
}

func TestWorktreeDirStaysNextToTheProject(t *testing.T) {
	t.Parallel()
	for dir, ok := range map[string]bool{
		"../{project}-{slug}": true, "../x/": true,
		"/tmp/{slug}": false, "../../{slug}": false, "..": false, "inside": false, "../a/b": false,
	} {
		cfg := valid()
		cfg.Worktree.Dir = dir
		err := core.ValidateConfig(cfg, fakeFramework{}, []core.Runtime{fakeRuntime{}})
		if (err == nil) != ok {
			t.Errorf("%q: %v", dir, err)
		}
	}
}

func TestProcessNamesMustNameALog(t *testing.T) {
	t.Parallel()
	for name, ok := range map[string]bool{"queue-high_2": true, "../x": false, ".hidden": false, "A b": false} {
		cfg := valid()
		cfg.Processes = map[string]string{name: "x"}
		err := core.ValidateConfig(cfg, fakeFramework{}, []core.Runtime{fakeRuntime{}})
		if (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// strictDriver refuses every setting.
type strictDriver struct{ core.ServiceDriver }

func (strictDriver) Kind() core.ServiceKind { return core.ServicePostgres }

func (strictDriver) CheckSettings(map[string]any) error { return core.ConfigErrorf("refused") }

func TestADriverChecksTheSettings(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.replace(t, "rig.toml", w.read(t, "rig.toml")+"[services.postgres]\nversion = \"18\"\n")
	app := core.New(core.Deps{
		Repository: w.repository, Registry: w.registry, Codec: config.Codec{}, Provider: w.provider,
		Frameworks: []core.Framework{fakeFramework{}}, Runtimes: []core.Runtime{fakeRuntime{}},
		Services: []core.ServiceDriver{strictDriver{}},
	})
	if _, err := app.Load(t.Context(), w.root); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("got %v", err)
	}
}
