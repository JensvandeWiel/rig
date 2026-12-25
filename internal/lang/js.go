package lang

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

var (
	_ core.Runtime      = JavaScript{}
	_ core.ScriptRunner = JavaScript{}
)

const (
	_js   = "js"
	_node = "node"
	_bun  = "bun"
	_npm  = "npm"
	_pnpm = "pnpm"
	_yarn = "yarn"

	_composer = "composer"
	_install  = "install"
	_frozen   = "--frozen-lockfile"

	_defaultNode = "24"
	_defaultBun  = "1"
	_defaultPNPM = "10"
)

// JavaScript is the JavaScript runtime: Node or Bun, with a package manager.
type JavaScript struct{}

// Name implements [core.Runtime].
func (JavaScript) Name() string { return _js }

// Schema implements [core.Runtime].
func (j JavaScript) Schema() core.ConfigSchema {
	return core.ConfigSchema{
		Section:      _js,
		Tools:        []string{_node, _bun, _pnpm, _yarn},
		ProtectedEnv: []string{"NODE_OPTIONS"},
		Validate:     j.validate,
	}
}

// ManagedEnv implements [core.Runtime].
func (JavaScript) ManagedEnv() []string { return nil }

// Env implements [core.Runtime].
func (JavaScript) Env(core.Config, core.Instance) []core.EnvVar { return nil }

type jsChoice struct {
	runtime string
	manager string
}

func choice(section core.Section) (jsChoice, error) {
	if err := checkKeys(_js, section, "runtime", "package_manager"); err != nil {
		return jsChoice{}, err
	}
	runtime, err := option(_js, section, "runtime", _node, _bun)
	if err != nil {
		return jsChoice{}, err
	}
	manager := _npm
	if runtime == _bun {
		manager = _bun
	}
	manager, err = option(_js, section, "package_manager", manager, _npm, _pnpm, _yarn, _bun)
	if err != nil {
		return jsChoice{}, err
	}
	return jsChoice{runtime: runtime, manager: manager}, nil
}

// uses reports whether the project has anything to do with JavaScript.
func uses(cfg core.Config) bool {
	_, section := cfg.Sections[_js]
	return section || slices.ContainsFunc([]string{_node, _bun, _pnpm, _yarn}, func(tool string) bool {
		return cfg.Toolchain[tool] != ""
	})
}

// needed lists the tools a choice needs. npm, pnpm and yarn run on Node, also
// when Bun runs the project.
func (c jsChoice) needed() []string {
	var tools []string
	if c.runtime == _node || c.manager != _bun {
		tools = append(tools, _node)
	}
	if c.runtime == _bun || c.manager == _bun {
		tools = append(tools, _bun)
	}
	// npm comes with Node.
	if c.manager == _pnpm || c.manager == _yarn {
		tools = append(tools, c.manager)
	}
	return tools
}

// Toolchain implements [core.Runtime].
func (JavaScript) Toolchain(cfg core.Config) ([]core.Tool, error) {
	if !uses(cfg) {
		return nil, nil
	}
	chosen, err := choice(cfg.Sections[_js])
	if err != nil {
		return nil, err
	}
	needed := chosen.needed()
	tools := make([]core.Tool, len(needed))
	for i, name := range needed {
		tools[i] = core.Tool{Name: name, Version: cfg.Toolchain[name]}
	}
	return tools, nil
}

// Install implements [core.Installer]. A lock file is installed as it is.
func (JavaScript) Install(cfg core.Config) []core.Step {
	if !uses(cfg) {
		return nil
	}
	chosen, err := choice(cfg.Sections[_js])
	if err != nil {
		return nil
	}
	args, locks := install(cfg, chosen.manager)
	return []core.Step{{
		Name: _js, Args: args, Needs: "package.json", Creates: "node_modules",
		Inputs: append(locks, "package.json"),
	}}
}

// install returns the command that installs from the lock files of a package
// manager, and the names of those files.
func install(cfg core.Config, manager string) ([]string, []string) {
	switch manager {
	case _pnpm:
		return []string{_pnpm, _install, _frozen}, []string{"pnpm-lock.yaml"}
	case _yarn:
		frozen := _frozen
		if cfg.Toolchain[_yarn] != "1" {
			frozen = "--immutable"
		}
		return []string{_yarn, _install, frozen}, []string{"yarn.lock"}
	case _bun:
		return []string{_bun, _install, _frozen}, []string{"bun.lock", "bun.lockb"}
	default:
		return []string{_npm, "ci"}, []string{"package-lock.json"}
	}
}

// RunScript implements [core.ScriptRunner].
func (JavaScript) RunScript(cfg core.Config, script string, args ...string) string {
	// The section was validated, or written by Configure.
	chosen, err := choice(cfg.Sections[_js])
	if err != nil {
		return ""
	}
	// The longest start is "bun --bun run <script>".
	const words = 4
	command := make([]string, 0, words+len(args))
	switch {
	case chosen.runtime == _bun:
		// Without --bun a script with a Node shebang still runs under Node.
		command = append(command, _bun, "--bun", "run", script)
	case chosen.manager == _npm && len(args) > 0:
		// Only npm needs a separator before the script's arguments.
		command = append(command, _npm, "run", script, "--")
	default:
		command = append(command, chosen.manager, "run", script)
	}
	return strings.Join(append(command, args...), " ")
}

type packageJSON struct {
	PackageManager string `json:"packageManager"`
	Engines        struct {
		Node string `json:"node"`
	} `json:"engines"`
}

// Configure implements [core.Runtime].
func (JavaScript) Configure(_ context.Context, dir string, cfg *core.Config) error {
	var pkg packageJSON
	found, err := readJSON(dir, "package.json", &pkg)
	if err != nil || !found {
		return err
	}
	manager, err := detectManager(dir, pkg)
	if err != nil {
		return err
	}
	chosen := jsChoice{runtime: _node, manager: manager}
	for _, tool := range chosen.needed() {
		version, versionErr := detectVersion(dir, tool, pkg)
		if versionErr != nil {
			return versionErr
		}
		cfg.Toolchain[tool] = version
	}
	cfg.Sections[_js] = core.Section{"runtime": _node, "package_manager": manager}
	return nil
}

func (JavaScript) validate(cfg core.Config) error {
	if !uses(cfg) {
		return nil
	}
	chosen, err := choice(cfg.Sections[_js])
	if err != nil {
		return err
	}
	needed := chosen.needed()
	for _, tool := range needed {
		if cfg.Toolchain[tool] == "" {
			return core.ConfigErrorf("toolchain.%s is missing, [js] needs it", tool)
		}
	}
	for _, tool := range []string{_node, _bun, _pnpm, _yarn} {
		if cfg.Toolchain[tool] != "" && !slices.Contains(needed, tool) {
			return core.ConfigErrorf("toolchain.%s is not used by [js]", tool)
		}
	}
	return nil
}

// detectManager picks the package manager from the lock files.
func detectManager(dir string, pkg packageJSON) (string, error) {
	var found []string
	for _, lock := range []struct{ file, manager string }{
		{"package-lock.json", _npm},
		{"pnpm-lock.yaml", _pnpm},
		{"yarn.lock", _yarn},
		{"bun.lock", _bun},
		{"bun.lockb", _bun},
	} {
		_, err := os.Stat(filepath.Join(dir, lock.file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("look for %s: %w", lock.file, err)
		}
		if !slices.Contains(found, lock.manager) {
			found = append(found, lock.manager)
		}
	}
	switch len(found) {
	case 0:
		if name, _, _ := strings.Cut(pkg.PackageManager, "@"); slices.Contains([]string{_pnpm, _yarn, _bun}, name) {
			return name, nil
		}
		return _npm, nil
	case 1:
		return found[0], nil
	default:
		return "", core.ConfigErrorf(
			"lock files of %s: remove all but one, or write rig.toml with js.package_manager yourself",
			strings.Join(found, " and "))
	}
}

func detectVersion(dir, tool string, pkg packageJSON) (string, error) {
	name, version, _ := strings.Cut(pkg.PackageManager, "@")
	switch tool {
	case _bun:
		return _defaultBun, nil
	case _pnpm:
		if major := firstVersion(version, 1); name == _pnpm && major != "" {
			return major, nil
		}
		return _defaultPNPM, nil
	case _yarn:
		if major := firstVersion(version, 1); name == _yarn && major != "" {
			return major, nil
		}
		return "1", nil
	default:
		return nodeVersion(dir, pkg)
	}
}

func nodeVersion(dir string, pkg packageJSON) (string, error) {
	for _, file := range []string{".nvmrc", ".node-version"} {
		data, err := core.ReadProjectFile(filepath.Join(dir, file))
		if err != nil {
			return "", err
		}
		if major := firstVersion(string(data), 1); major != "" {
			return major, nil
		}
	}
	// A constraint such as ">=20" is a minimum, so only a newer one than the
	// default counts.
	if major := firstVersion(pkg.Engines.Node, 1); major != "" && minorOf(major) > minorOf(_defaultNode) {
		return major, nil
	}
	return _defaultNode, nil
}
