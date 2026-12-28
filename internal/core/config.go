package core

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// SchemaVersion is the version of rig.toml this code reads and writes.
const SchemaVersion = 1

// ServiceKind is a service a project can ask for.
type ServiceKind int

// The services.
const (
	ServicePostgres ServiceKind = iota + 1
	ServiceMySQL
	ServiceValkey
	ServiceMailpit
)

// ServiceKinds lists every service in a fixed order.
func ServiceKinds() []ServiceKind {
	return []ServiceKind{ServicePostgres, ServiceMySQL, ServiceValkey, ServiceMailpit}
}

// String returns the name used in rig.toml.
func (k ServiceKind) String() string {
	switch k {
	case ServicePostgres:
		return "postgres"
	case ServiceMySQL:
		return "mysql"
	case ServiceValkey:
		return "valkey"
	case ServiceMailpit:
		return "mailpit"
	}
	return fmt.Sprintf("ServiceKind(%d)", int(k))
}

// ParseServiceKind is the reverse of [ServiceKind.String].
func ParseServiceKind(name string) (ServiceKind, bool) {
	for _, k := range ServiceKinds() {
		if k.String() == name {
			return k, true
		}
	}
	return 0, false
}

// EnvMode says how rig hands the environment to a project.
type EnvMode string

// The environment modes.
const (
	EnvProcess EnvMode = "process"
	EnvFile    EnvMode = "file"
	EnvOff     EnvMode = "off"
)

// TestDatabase says which database tests use.
type TestDatabase string

// The test databases.
const (
	TestService      TestDatabase = "service"
	TestSQLiteMemory TestDatabase = "sqlite-memory"
)

// Service is the configuration of one service.
type Service struct {
	Version    string
	Extensions []string
	Settings   map[string]any
}

// Env is the [env] section.
type Env struct {
	Mode EnvMode
	Vars map[string]string
}

// Worktree is the [worktree] section.
type Worktree struct {
	Dir  string
	Copy []string
}

// Section is a runtime's own section of rig.toml, checked by that runtime.
type Section map[string]any

// Config is the content of rig.toml.
type Config struct {
	Schema    int
	Name      string
	Framework string
	// Toolchain maps a tool to the version series it must be.
	Toolchain map[string]string
	Services  map[ServiceKind]Service
	Sections  map[string]Section
	Env       Env
	Test      TestDatabase
	Worktree  Worktree
	Processes map[string]string
	Commands  map[string]string
	AllowExec bool
}

var (
	_namePattern      = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	_processPattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	_versionPattern   = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}$`)
	_extensionPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	_envNamePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidVersion reports whether v is a version series such as "8.4".
func ValidVersion(v string) bool { return _versionPattern.MatchString(v) }

// ValidExtension reports whether name can be an extension. Names end up in
// generated Nix code, so nothing else is let through.
func ValidExtension(name string) bool { return _extensionPattern.MatchString(name) }

// ValidateConfig checks cfg against what the framework and its runtimes accept.
func ValidateConfig(cfg Config, framework Framework, runtimes []Runtime) error {
	if cfg.Schema != SchemaVersion {
		return ConfigErrorf("schema must be %d, not %d", SchemaVersion, cfg.Schema)
	}
	if !_namePattern.MatchString(cfg.Name) {
		return ConfigErrorf("name %q must match %s", cfg.Name, _namePattern)
	}
	if framework.Name() != cfg.Framework {
		return ConfigErrorf("unknown framework %q", cfg.Framework)
	}
	for name := range cfg.Processes {
		// A name becomes a file name of the logs.
		if !_processPattern.MatchString(name) {
			return ConfigErrorf("processes: %q must match %s", name, _processPattern)
		}
	}
	for _, check := range []func(Config) error{validateServices, validateEnv, validateWorktree} {
		if err := check(cfg); err != nil {
			return err
		}
	}
	managed := managedNames(cfg, framework, runtimes)
	for name := range cfg.Env.Vars {
		if MatchesManaged(managed, name) {
			return ConfigErrorf("env.vars may not set %s, rig manages it", name)
		}
	}
	return validateRuntimes(cfg, runtimes)
}

func validateServices(cfg Config) error {
	for kind, service := range cfg.Services {
		if kind != ServiceMailpit && !ValidVersion(service.Version) {
			return ConfigErrorf("services.%s.version %q is not a version such as \"18\"", kind, service.Version)
		}
		if len(service.Extensions) > 0 && kind != ServicePostgres {
			return ConfigErrorf("services.%s has no extensions", kind)
		}
		for _, name := range service.Extensions {
			if !ValidExtension(name) {
				return ConfigErrorf("services.%s.extensions: %q is not an extension name", kind, name)
			}
		}
	}
	_, postgres := cfg.Services[ServicePostgres]
	_, mysql := cfg.Services[ServiceMySQL]
	if postgres && mysql {
		return ConfigErrorf("choose one of services.postgres and services.mysql")
	}
	return nil
}

// forbiddenEnv reports whether env.vars may never set name, whatever the runtime.
func forbiddenEnv(name string) bool {
	// RIG_ names are how rig talks to its own guard.
	return name == "PATH" ||
		slices.ContainsFunc([]string{"LD_", "DYLD_", "RIG_"}, func(p string) bool { return strings.HasPrefix(name, p) })
}

func validateEnv(cfg Config) error {
	switch cfg.Env.Mode {
	case EnvProcess, EnvFile, EnvOff:
	default:
		return ConfigErrorf("env.mode %q must be process, file or off", cfg.Env.Mode)
	}
	for name := range cfg.Env.Vars {
		if !_envNamePattern.MatchString(name) {
			return ConfigErrorf("env.vars: %q is not a variable name", name)
		}
		if forbiddenEnv(name) {
			return ConfigErrorf("env.vars may not set %s", name)
		}
	}
	switch cfg.Test {
	case TestService, TestSQLiteMemory:
		return nil
	default:
		return ConfigErrorf("test.database %q must be service or sqlite-memory", cfg.Test)
	}
}

func validateWorktree(cfg Config) error {
	// Until there are allowed roots, a worktree lies next to the main checkout.
	if dir := cfg.Worktree.Dir; dir != "" {
		name, sibling := strings.CutPrefix(filepath.Clean(dir), "../")
		if !sibling || name == ".." || strings.Contains(name, "/") {
			return ConfigErrorf(
				"worktree.dir: %q must name a folder next to the project, such as \"../{project}-{slug}\"",
				dir,
			)
		}
	}
	for _, path := range cfg.Worktree.Copy {
		if !filepath.IsLocal(path) {
			return ConfigErrorf("worktree.copy: %q must stay inside the project", path)
		}
	}
	return nil
}

func validateRuntimes(cfg Config, runtimes []Runtime) error {
	var tools, sections []string
	for _, runtime := range runtimes {
		schema := runtime.Schema()
		tools = append(tools, schema.Tools...)
		sections = append(sections, schema.Section)
		for _, name := range schema.ProtectedEnv {
			if _, ok := cfg.Env.Vars[name]; ok {
				return ConfigErrorf("env.vars may not set %s", name)
			}
		}
		if err := schema.Validate(cfg); err != nil {
			return err
		}
	}
	for tool, version := range cfg.Toolchain {
		if !slices.Contains(tools, tool) {
			return ConfigErrorf("toolchain.%s: this project has no such tool", tool)
		}
		if !ValidVersion(version) {
			return ConfigErrorf("toolchain.%s %q is not a version such as \"24\"", tool, version)
		}
	}
	for section := range cfg.Sections {
		if !slices.Contains(sections, section) {
			return ConfigErrorf("[%s]: this project does not use it", section)
		}
	}
	return nil
}
