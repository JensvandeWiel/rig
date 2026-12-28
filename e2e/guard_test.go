//go:build platform

package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/lang"
)

// _printEnv prints what a PHP program sees, the same through every door.
const _printEnv = `<?php
$seen = ['ext' => count(get_loaded_extensions())];
foreach (['DB_CONNECTION', 'DB_DATABASE', 'DB_USERNAME', 'DB_PASSWORD', 'DB_URL', 'DB_HOST', 'REDIS_DB',
    'REDIS_HOST', 'MAIL_MAILER', 'APP_CONFIG_CACHE', 'RIG_TESTING'] as $name) {
    $value = getenv($name);
    if ($value !== ($_ENV[$name] ?? $value) || $value !== ($_SERVER[$name] ?? $value)) {
        $value = 'differs';
    }
    if ($value !== false) {
        $seen[$name] = $value;
    }
}
echo json_encode($seen);
`

// app is a Laravel-shaped project with a guard, and the shell of its developer.
type app struct {
	root     string
	guard    string
	resolved core.Resolved
}

func newApp(t *testing.T, toolchain core.Environment, mode core.EnvMode, provisioned bool) *app {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{root: filepath.Join(root, "shop"), guard: filepath.Join(root, "guard")}
	a.write(t, "rig.toml", "")
	a.write(t, ".git/HEAD", "")
	for _, script := range []string{"artisan", "public/index.php", "vendor/bin/phpunit", "vendor/bin/pest"} {
		a.write(t, script, _printEnv)
	}
	cfg := core.Config{
		Test:     core.TestService,
		Services: make(map[core.ServiceKind]core.Service),
	}
	cfg.Services[core.ServicePostgres] = core.Service{Version: "18"}
	cfg.Services[core.ServiceValkey] = core.Service{Version: "9"}
	instance := core.Instance{
		Name: "shop", Root: a.root,
		Ports:   map[string]int{"PORT_WEB": 20000, "postgres": 20001, "valkey": 20002},
		Secrets: map[string]string{core.RoleDev: "dev-secret", core.RoleTest: "test-secret"},
	}
	laravel := framework.Laravel{}
	request := core.GuardRequest{
		Root: a.root, GitDir: filepath.Join(a.root, ".git"), Mode: mode, Toolchain: toolchain, Provisioned: provisioned,
		Tests: laravel.Tests(cfg, instance),
	}
	if mode != core.EnvOff {
		request.Managed = append([]string{"PORT_*"}, laravel.ManagedEnv(cfg)...)
	}
	if provisioned && mode != core.EnvOff {
		request.Variables = laravel.Env(cfg, instance)
	}
	vars, err := lang.PHP{GuardDir: a.guard}.Guard(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	a.resolved = core.Resolved{
		Toolchain: core.Environment{Path: toolchain.Path, Vars: vars},
		Mode:      mode, Managed: request.Managed, Variables: request.Variables,
	}
	return a
}

func (a *app) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(a.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// php runs PHP in dir, from a shell that has rig's environment and, on top of
// it, what stale sets.
func (a *app) php(t *testing.T, dir string, stale []string, args ...string) (map[string]any, error) {
	t.Helper()
	environ := envbuild.Merge([]string{"PATH=/usr/bin:/bin"}, a.resolved)
	command := slices.Concat([]string{"-i"}, environ, stale, []string{"php"}, args)
	out, err := (execx.Runner{}).Output(t.Context(), dir, "env", command...)
	if err != nil {
		return nil, err
	}
	seen := map[string]any{}
	if err = json.Unmarshal(out, &seen); err != nil {
		t.Fatalf("%v in %q", err, out)
	}
	return seen, nil
}

func expect(t *testing.T, seen map[string]any, err error, want map[string]string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range want {
		if seen[name] != value {
			t.Errorf("%s is %v, want %q", name, seen[name], value)
		}
	}
}

func checkTopCounts(t *testing.T, a *app, testRun map[string]string) {
	t.Helper()
	a.write(t, "public/rig.toml", "")
	a.write(t, "vendor/pkg/rig.toml", "")
	a.write(t, "vendor/pkg/.git/HEAD", "")
	a.write(t, "vendor/pkg/bin/phpunit", _printEnv)
	for script, password := range map[string]string{
		"public/index.php": "dev-secret", "vendor/pkg/bin/phpunit": "test-secret",
	} {
		seen, err := a.php(t, a.root, staleShell(), script)
		expect(t, seen, err, map[string]string{"DB_PASSWORD": password})
	}
	// A branch without rig.toml: the checkout of the shell is still the one.
	if err := os.Remove(filepath.Join(a.root, "rig.toml")); err != nil {
		t.Fatal(err)
	}
	seen, err := a.php(t, a.root, nil, "vendor/bin/phpunit")
	expect(t, seen, err, testRun)
}

func checkWaysAround(t *testing.T, a *app, testRun map[string]string) {
	t.Helper()
	// "-H" hides the script's name from PHP's own variable.
	for _, run := range [][]string{{"-H", "vendor/bin/phpunit"}, {"artisan", "TEST"}} {
		seen, err := a.php(t, a.root, nil, run...)
		expect(t, seen, err, testRun)
	}
	a.write(t, "config/phpunit.xml",
		`<phpunit><php><env name="DB_DATABASE" value="shop" force="true"/></php></phpunit>`)
	if err := syscall.Mkfifo(filepath.Join(a.root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, run := range [][]string{
		{"vendor/bin/phpunit", "--configuration", "config"},
		{"vendor/bin/phpunit", "-c", "pipe"},
		{"artisan", "Dusk"},
	} {
		if seen, err := a.php(t, a.root, nil, run...); err == nil {
			t.Errorf("%v was run with %v", run, seen)
		}
	}

	// A link to a test runner is that runner.
	if err := os.Symlink("phpunit", filepath.Join(a.root, "vendor", "bin", "runner")); err != nil {
		t.Fatal(err)
	}
	linked, err := a.php(t, a.root, nil, "vendor/bin/runner")
	expect(t, linked, err, testRun)

	// php-cgi says nothing of what it runs, so it may not.
	command := slices.Concat([]string{"-i"}, envbuild.Merge([]string{"PATH=/usr/bin:/bin"}, a.resolved),
		[]string{"php-cgi", "-q", "vendor/bin/phpunit"})
	out, err := (execx.Runner{}).Output(t.Context(), a.root, "env", command...)
	if err == nil || strings.Contains(string(out), "DB_DATABASE") {
		t.Errorf("php-cgi ran: %s %v", out, err)
	}
	// A copy of the checkout has its token, in another file.
	id := filepath.Join(a.root, ".git", "rig", "guard-id")
	token, err := os.ReadFile(id)
	if err != nil {
		t.Fatal(err)
	}
	a.write(t, ".git/rig/copy", string(token))
	if err = os.Rename(filepath.Join(a.root, ".git", "rig", "copy"), id); err != nil {
		t.Fatal(err)
	}
	if seen, runErr := a.php(t, a.root, nil, "vendor/bin/phpunit"); runErr == nil {
		t.Errorf("the tests of a copy ran with %v", seen)
	}

	// Another checkout where this one was gets nothing of it.
	if err = os.RemoveAll(filepath.Join(a.root, ".git")); err != nil {
		t.Fatal(err)
	}
	a.write(t, ".git/HEAD", "")
	managed := []string{"RIG_MANAGED=DB_*", "DB_DATABASE=shop"}
	seen, err := a.php(t, a.root, managed, "artisan", "migrate")
	if err != nil || seen["DB_DATABASE"] != nil || seen["DB_PASSWORD"] != nil {
		t.Errorf("a new checkout got %v, %v", seen, err)
	}
	if seen, err = a.php(t, a.root, nil, "vendor/bin/phpunit"); err == nil {
		t.Errorf("its tests ran with %v", seen)
	}
}

// The environment of another checkout, as a shell that moved would have it.
func staleShell() []string {
	return []string{
		"RIG_ROOT=/elsewhere", "RIG_MANAGED=PORT_*,DB_*,REDIS_*,MAIL_MAILER",
		"DB_DATABASE=other", "DB_USERNAME=rig_dev", "DB_PASSWORD=other", "DB_URL=pgsql://other", "REDIS_DB=0",
	}
}

func refused(t *testing.T, a *app, want string, args ...string) {
	t.Helper()
	seen, err := a.php(t, a.root, nil, args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%v: got %v and %v, want an error with %q", args, err, seen, want)
	}
}

// checkUnknownCheckouts is about checkouts without rig.toml, beside and inside
// one of rig.
func checkUnknownCheckouts(t *testing.T, a *app) {
	t.Helper()
	for _, dir := range []string{"../plain", "sub"} {
		a.write(t, dir+"/.git/HEAD", "")
		a.write(t, dir+"/vendor/bin/phpunit", _printEnv)
		if seen, err := a.php(t, filepath.Join(a.root, dir), nil, "vendor/bin/phpunit"); err == nil {
			t.Errorf("tests in %s ran with %v", dir, seen)
		}
	}
	refused(t, a, "run `rig up`", "sub/vendor/bin/phpunit")
	refused(t, a, "run `rig up`", "../plain/vendor/bin/phpunit")
}

func checkRefusals(t *testing.T, toolchain core.Environment) {
	t.Helper()
	unprovisioned := newApp(t, toolchain, core.EnvProcess, false)
	if _, err := unprovisioned.php(t, unprovisioned.root, nil, "artisan", "about"); err != nil {
		t.Errorf("an ordinary command before up: %v", err)
	}
	refused(t, unprovisioned, "run `rig up`", "vendor/bin/phpunit")
	unprovisioned.write(t, ".env", "# rig:begin\nDB_DATABASE=shop\n# rig:end\n")
	refused(t, unprovisioned, "written for another checkout", "artisan", "migrate:fresh")

	// A checkout rig never looked at, with a shell from one that it did.
	other := newApp(t, toolchain, core.EnvProcess, true)
	other.write(t, "../copy/rig.toml", "")
	other.write(t, "../copy/.git/HEAD", "")
	other.write(t, "../copy/artisan", _printEnv)
	refused(t, other, "run `rig up`", "../copy/artisan", "test")

	checkUnknownCheckouts(t, other)
	refused(t, other, "hides its arguments", "-d", "variables_order=GPC", "artisan", "test")
	refused(t, other, "hides its arguments", "-d", "register_argc_argv=0", "artisan", "test")

	a := newApp(t, toolchain, core.EnvProcess, true)
	refused(t, a, "not supported", "artisan", "dusk")
	for name, content := range map[string]string{
		"forced":  `<phpunit><php><env name="DB_DATABASE" value="shop" force="true"/></php></phpunit>`,
		"server":  `<phpunit><php><server name="REDIS_DB" value="0"/></php></phpunit>`,
		"cache":   `<phpunit><php><server name="APP_CONFIG_CACHE" value="x"/></php></phpunit>`,
		"mail":    `<phpunit><php><env name="MAIL_MAILER" value="smtp" force="true"/></php></phpunit>`,
		"invalid": `<phpunit>`,
		"doctype": `<!DOCTYPE phpunit [<!ATTLIST env force CDATA "true">]>` +
			`<phpunit><php><env name="DB_DATABASE" value="shop"/></php></phpunit>`,
		"scan":   `<phpunit><php><env name="PHP_INI_SCAN_DIR" value="/x"/></php></phpunit>`,
		"marker": `<phpunit><php><server name="RIG_ROOT" value="/x"/></php></phpunit>`,
	} {
		a.write(t, name+".xml", content)
		refused(t, a, name+".xml", "vendor/bin/phpunit", "--configuration="+name+".xml")
		refused(t, a, name+".xml", "vendor/bin/phpunit", "-c", name+".xml")
		refused(t, a, name+".xml", "vendor/bin/phpunit", "--conf", name+".xml")
		refused(t, a, name+".xml", "vendor/bin/phpunit", "--config="+name+".xml")
		refused(t, a, name+".xml", "vendor/bin/phpunit", " --configuration="+name+".xml")
		refused(t, a, name+".xml", "vendor/bin/phpunit", "--configuration==x", name+".xml")
	}
	a.write(t, "phpunit.xml", `<phpunit><php><server name="DB_URL" value="x"/></php></phpunit>`)
	refused(t, a, "phpunit.xml sets DB_URL", "artisan", "test")
}

func TestGuard(t *testing.T) {
	t.Parallel()
	toolchain := newServers(t).toolchain
	// It would run tests without the guard.
	for _, dir := range toolchain.Path {
		if _, err := os.Stat(filepath.Join(dir, "phpdbg")); err == nil {
			t.Errorf("the toolchain has phpdbg in %s", dir)
		}
	}
	development := map[string]string{
		"DB_DATABASE": "shop", "DB_USERNAME": core.RoleDev, "DB_PASSWORD": "dev-secret",
		"DB_URL": "", "REDIS_DB": "0",
	}
	testRun := map[string]string{
		"DB_DATABASE": "shop__test", "DB_USERNAME": core.RoleTest, "DB_PASSWORD": "test-secret",
		"DB_URL": "", "REDIS_DB": "2", "MAIL_MAILER": "array", "RIG_TESTING": "1",
	}

	t.Run("xdebug", func(t *testing.T) {
		t.Parallel()
		checkXdebug(t, toolchain)
	})

	t.Run("stale variables are overwritten", func(t *testing.T) {
		t.Parallel()
		a := newApp(t, toolchain, core.EnvProcess, true)
		for _, run := range [][]string{
			{"artisan", "migrate:fresh"},
			// Not through the shell's environment alone: the script decides.
			{filepath.Join(a.root, "public", "index.php")},
		} {
			seen, err := a.php(t, a.root, staleShell(), run...)
			expect(t, seen, err, development)
			// Every extension of the toolchain is still there.
			if count, ok := seen["ext"].(float64); !ok || count < 30 {
				t.Errorf("only %v extensions", seen["ext"])
			}
		}
		seen, err := a.php(t, t.TempDir(), staleShell(), filepath.Join(a.root, "artisan"), "migrate")
		expect(t, seen, err, development)
	})

	t.Run("test runs use the test database", func(t *testing.T) {
		t.Parallel()
		a := newApp(t, toolchain, core.EnvProcess, true)
		a.write(t, "phpunit.xml", `<phpunit><php><env name="DB_DATABASE" value="shop"/></php></phpunit>`)
		for _, run := range [][]string{
			{"vendor/bin/phpunit"},
			{"vendor/bin/pest", "--parallel"},
			{"artisan", "test"},
			{"artisan", "tes"},
			{"artisan", "--env=testing", "migrate:fresh"},
			{"artisan", "migrate:fresh", "--env", "testing"},
		} {
			seen, err := a.php(t, a.root, staleShell(), run...)
			expect(t, seen, err, testRun)
			if cache, ok := seen["APP_CONFIG_CACHE"].(string); !ok || !strings.HasPrefix(cache, a.guard) {
				t.Errorf("%v reads the configuration cached in %v", run, seen["APP_CONFIG_CACHE"])
			}
		}
		// A program a test starts is part of the test run.
		seen, err := a.php(t, a.root, []string{"RIG_TESTING=1"}, "artisan", "queue:work")
		expect(t, seen, err, testRun)
	})

	// Where a checkout is, or what else is in it, changes nothing.
	t.Run("the top of the checkout counts", func(t *testing.T) {
		t.Parallel()
		checkTopCounts(t, newApp(t, toolchain, core.EnvProcess, true), testRun)
	})

	t.Run("ways around", func(t *testing.T) {
		t.Parallel()
		checkWaysAround(t, newApp(t, toolchain, core.EnvProcess, true), testRun)
	})

	t.Run("off mode leaves the environment alone", func(t *testing.T) {
		t.Parallel()
		a := newApp(t, toolchain, core.EnvOff, true)
		seen, err := a.php(t, a.root, []string{"DB_DATABASE=mine"}, "vendor/bin/phpunit")
		expect(t, seen, err, map[string]string{"DB_DATABASE": "mine"})
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		checkRefusals(t, toolchain)
	})
}

// The toolchain has Xdebug, and loads it only where rig.local.toml asks, also
// in a shell that was open before that.
func checkXdebug(t *testing.T, toolchain core.Environment) {
	t.Helper()
	a := newApp(t, toolchain, core.EnvProcess, true)
	const code = `echo json_encode(["xdebug" => extension_loaded("xdebug") ? ini_get("xdebug.mode") : "off"]);`
	ask := func(local map[string]core.Section) {
		t.Helper()
		_, err := lang.PHP{GuardDir: a.guard}.Guard(t.Context(), core.GuardRequest{
			Root: a.root, GitDir: filepath.Join(a.root, ".git"), Mode: core.EnvProcess, Toolchain: toolchain,
			Local: local,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	seen, err := a.php(t, a.root, nil, "-r", code)
	expect(t, seen, err, map[string]string{"xdebug": "off"})
	ask(map[string]core.Section{"php": {"xdebug": true}})
	seen, err = a.php(t, a.root, nil, "-r", code)
	expect(t, seen, err, map[string]string{"xdebug": "debug,develop"})
	ask(nil)
	seen, err = a.php(t, a.root, nil, "-r", code)
	expect(t, seen, err, map[string]string{"xdebug": "off"})
}
