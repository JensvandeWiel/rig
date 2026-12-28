// Package framework holds the web frameworks rig knows.
package framework

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Framework = Laravel{}

const (
	_php     = "php"
	_artisan = "artisan"

	_defaultPostgres = "18"
	_defaultMySQL    = "8.4"
	_defaultValkey   = "9"
)

// Laravel is the Laravel framework.
type Laravel struct{}

// Name implements [core.Framework].
func (Laravel) Name() string { return "laravel" }

// Runtimes implements [core.Framework].
func (Laravel) Runtimes() []string { return []string{_php, "js"} }

// ManagedEnv implements [core.Framework].
func (Laravel) ManagedEnv(cfg core.Config) []string {
	names := []string{"APP_URL", "DB_*", "REDIS_*", "MAIL_HOST", "MAIL_PORT", "MAIL_MAILER"}
	if usesReverb(cfg) {
		names = append(names, reverbNames()...)
	}
	return names
}

// Env implements [core.Framework]. An empty DB_URL or REDIS_URL keeps one in
// .env from taking over.
func (l Laravel) Env(cfg core.Config, instance core.Instance) []core.EnvVar {
	var out []core.EnvVar
	set := func(name, value string) {
		out = append(out, core.EnvVar{Name: name, Value: value, Source: l.Name()})
	}
	const host = "127.0.0.1"
	// HTTPS addresses come with the proxy.
	set("APP_URL", "http://"+net.JoinHostPort(host, strconv.Itoa(instance.Ports["PORT_WEB"])))
	_, postgres := cfg.Services[core.ServicePostgres]
	_, mysql := cfg.Services[core.ServiceMySQL]
	switch {
	case postgres:
		set("DB_CONNECTION", "pgsql")
		set("DB_URL", "")
		set("DB_HOST", host)
		set("DB_PORT", strconv.Itoa(instance.Ports[core.ServicePostgres.String()]))
		set("DB_DATABASE", instance.Database())
		set("DB_USERNAME", core.RoleDev)
		set("DB_PASSWORD", instance.Secrets[core.RoleDev])
	case !mysql:
		set("DB_CONNECTION", "sqlite")
		set("DB_URL", "")
		set("DB_DATABASE", filepath.Join(instance.Root, "database", "database.sqlite"))
	}
	if _, ok := cfg.Services[core.ServiceValkey]; ok {
		set("REDIS_URL", "")
		set("REDIS_HOST", host)
		set("REDIS_PORT", strconv.Itoa(instance.Ports[core.ServiceValkey.String()]))
		set("REDIS_PASSWORD", instance.Secrets[core.SecretValkey])
		set("REDIS_DB", "0")
		set("REDIS_CACHE_DB", "1")
	}
	if usesReverb(cfg) {
		reverbEnv(instance.Ports[_portReverb], set)
	}
	return out
}

// Tests implements [core.Framework]. With a database server, tests get the test
// database and the role that can reach nothing else.
func (l Laravel) Tests(cfg core.Config, instance core.Instance) core.TestPlan {
	plan := core.TestPlan{
		// A cached configuration would send tests to development data.
		NoCache:     []string{"APP_CONFIG_CACHE"},
		Scripts:     []string{"phpunit", "pest", "paratest", "phpunit-wrapper"},
		Commands:    map[string][]string{_artisan: {"test"}},
		Refused:     map[string][]string{_artisan: {"dusk"}},
		ConfigFiles: []string{"phpunit.xml", "phpunit.dist.xml", "phpunit.xml.dist"},
		// One that applies after the guard would undo it.
		Unforced: []string{"DB_*", "REDIS_*", "MAIL_MAILER", "APP_CONFIG_CACHE"},
	}
	set := func(name, value string) {
		plan.Env = append(plan.Env, core.EnvVar{Name: name, Value: value, Source: l.Name()})
	}
	_, postgres := cfg.Services[core.ServicePostgres]
	_, mysql := cfg.Services[core.ServiceMySQL]
	// Set, and empty: unset, a .env file would supply it again.
	set("DB_URL", "")
	switch {
	case cfg.Test == core.TestSQLiteMemory || !postgres && !mysql && cfg.Test == "":
		set("DB_CONNECTION", "sqlite")
		set("DB_DATABASE", ":memory:")
		// The development credentials have no business in a test run.
		if postgres || mysql {
			for _, name := range []string{"DB_HOST", "DB_PORT", "DB_USERNAME", "DB_PASSWORD"} {
				set(name, "")
			}
		}
	case postgres || mysql:
		set("DB_DATABASE", instance.TestDatabase())
		set("DB_USERNAME", core.RoleTest)
		set("DB_PASSWORD", instance.Secrets[core.RoleTest])
	default:
		plan.Refusal = "test.database is \"" + string(cfg.Test) + "\", but rig.toml has no database service"
	}
	if _, ok := cfg.Services[core.ServiceValkey]; ok {
		set("REDIS_DB", "2")
		set("REDIS_CACHE_DB", "3")
	}
	set("MAIL_MAILER", "array")
	return plan
}

// Setup implements [core.Framework].
func (Laravel) Setup(core.Config) core.Setup {
	return core.Setup{
		EnvFile: ".env", EnvTemplate: ".env.example",
		Steps: []core.Step{{
			Name: "app-key", Args: []string{_php, _artisan, "key:generate", "--ansi"},
			IfUnset: "APP_KEY",
		}},
		Migrate:  []string{_php, _artisan, "migrate"},
		SeedArgs: []string{"--seed"},
		Reseed:   []string{_php, _artisan, "migrate:fresh", "--seed"},
	}
}

// LogSources implements [core.Framework].
func (l Laravel) LogSources(instance core.Instance) []core.LogSource {
	return []core.LogSource{{Name: l.Name(), Path: filepath.Join(instance.Root, "storage", "logs", "laravel.log")}}
}

// Detect implements [core.Framework].
func (Laravel) Detect(_ context.Context, dir string) (bool, error) {
	artisan, err := readOptional(dir, "artisan")
	if err != nil || artisan == nil {
		return false, err
	}
	data, err := readOptional(dir, "composer.json")
	if err != nil || data == nil {
		return false, err
	}
	var composer struct {
		Require map[string]string `json:"require"`
	}
	if err = json.Unmarshal(data, &composer); err != nil {
		return false, core.ConfigErrorf("composer.json is not valid JSON: %v", err)
	}
	_, ok := composer.Require["laravel/framework"]
	return ok, nil
}

// Configure implements [core.Framework].
func (Laravel) Configure(_ context.Context, dir string, cfg *core.Config, scripts core.ScriptRunner) error {
	env, err := dotenv(dir)
	if err != nil {
		return err
	}
	services(cfg, env)
	cfg.Test, err = testDatabase(dir, cfg)
	if err != nil {
		return err
	}
	cfg.Processes["web"] = "php artisan serve --no-reload --host=127.0.0.1 --port=${PORT_WEB}"
	cfg.Processes["queue"] = "php artisan queue:listen"
	cfg.Commands["test"] = "php artisan test"
	cfg.Commands["fresh"] = "php artisan migrate:fresh --seed"
	vite, err := hasScript(dir, "dev")
	if err != nil {
		return err
	}
	if vite && scripts != nil {
		cfg.Processes["vite"] = scripts.RunScript(*cfg, "dev",
			"--host", "127.0.0.1", "--port", "${PORT_VITE}", "--strictPort")
	}
	return servers(dir, env, cfg)
}

// services adds what the project's .env uses.
func services(cfg *core.Config, env map[string]string) {
	switch env["DB_CONNECTION"] {
	case "pgsql":
		cfg.Services[core.ServicePostgres] = core.Service{Version: _defaultPostgres}
	case "mysql", "mariadb":
		cfg.Services[core.ServiceMySQL] = core.Service{Version: _defaultMySQL}
	}
	drivers := []string{"CACHE_STORE", "CACHE_DRIVER", "QUEUE_CONNECTION", "SESSION_DRIVER", "BROADCAST_CONNECTION"}
	if slices.ContainsFunc(drivers, func(key string) bool { return env[key] == "redis" }) {
		cfg.Services[core.ServiceValkey] = core.Service{Version: _defaultValkey}
		addPHPExtension(cfg, "redis")
	}
	if env["MAIL_MAILER"] == "smtp" {
		cfg.Services[core.ServiceMailpit] = core.Service{}
	}
}

func addPHPExtension(cfg *core.Config, name string) {
	section := cfg.Sections[_php]
	if section == nil {
		return
	}
	// The PHP runtime writes this list as strings.
	extensions, ok := section["extensions"].([]string)
	if !ok {
		extensions = nil
	}
	if !slices.Contains(extensions, name) {
		section["extensions"] = append(extensions, name)
	}
}

// dotenv reads .env, or .env.example when there is none. Only simple lines
// matter here.
func dotenv(dir string) (map[string]string, error) {
	data, err := readOptional(dir, ".env")
	if err == nil && data == nil {
		data, err = readOptional(dir, ".env.example")
	}
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if ok && !strings.HasPrefix(key, "#") {
			key = strings.TrimSpace(key)
			// "export" and any blank before the name.
			if rest, exported := strings.CutPrefix(key, "export"); exported && strings.TrimLeft(rest, " \t") != rest {
				key = strings.TrimLeft(rest, " \t")
			}
			values[strings.Trim(key, `"'`)] = dotenvValue(strings.TrimSpace(value))
		}
	}
	if err = scanner.Err(); err != nil {
		return nil, fmt.Errorf("read .env: %w", err)
	}
	return values, nil
}

// dotenvValue is a value as phpdotenv reads it: what is between quotes, or
// without them what comes before a comment.
func dotenvValue(value string) string {
	if value != "" && (value[0] == '"' || value[0] == '\'') {
		quoted, _, _ := strings.Cut(value[1:], value[:1])
		return quoted
	}
	value, _, _ = strings.Cut(value, "#")
	return strings.TrimSpace(value)
}

// testDatabase reads which database phpunit.xml gives the tests.
func testDatabase(dir string, cfg *core.Config) (core.TestDatabase, error) {
	_, postgres := cfg.Services[core.ServicePostgres]
	_, mysql := cfg.Services[core.ServiceMySQL]
	data, err := readOptional(dir, "phpunit.xml")
	if err == nil && data == nil {
		data, err = readOptional(dir, "phpunit.xml.dist")
	}
	if err != nil {
		return "", err
	}
	// Without a database service there is only SQLite, in memory for tests.
	if !postgres && !mysql {
		return core.TestSQLiteMemory, nil
	}
	if data == nil {
		return core.TestService, nil
	}
	type variable struct {
		Name  string `xml:"name,attr"`
		Value string `xml:"value,attr"`
	}
	var phpunit struct {
		Env    []variable `xml:"php>env"`
		Server []variable `xml:"php>server"`
	}
	if err = xml.Unmarshal(data, &phpunit); err != nil {
		return "", core.ConfigErrorf("phpunit.xml is not valid XML: %v", err)
	}
	values := map[string]string{}
	for _, v := range slices.Concat(phpunit.Env, phpunit.Server) {
		values[v.Name] = v.Value
	}
	if values["DB_CONNECTION"] == "sqlite" && values["DB_DATABASE"] == ":memory:" {
		return core.TestSQLiteMemory, nil
	}
	return core.TestService, nil
}

func hasScript(dir, name string) (bool, error) {
	data, err := readOptional(dir, "package.json")
	if err != nil || data == nil {
		return false, err
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err = json.Unmarshal(data, &pkg); err != nil {
		return false, core.ConfigErrorf("package.json is not valid JSON: %v", err)
	}
	return pkg.Scripts[name] != "", nil
}

// readOptional returns nil, without an error, for a file that does not exist.
func readOptional(dir, name string) ([]byte, error) {
	return core.ReadProjectFile(filepath.Join(dir, name))
}
