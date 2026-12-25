// Package nix is the Nix provider. Everything specific to Nix stays here.
package nix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Provider = (*Provider)(nil)

// _latest is where the first lock and an update take nixpkgs from.
const _latest = "github:NixOS/nixpkgs/nixpkgs-unstable"

const (
	_name    = "nix"
	_nixpkgs = "nixpkgs"
)

// Runner runs a command and returns its output.
type Runner interface {
	Output(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// Options configures a [Provider].
type Options struct {
	Runner Runner
	// StateDir is where generated flakes go.
	StateDir string
	// CacheDir is where environments are cached.
	CacheDir string
}

// Provider implements [core.Provider].
type Provider struct {
	opts Options
}

// New returns a Provider.
func New(opts Options) *Provider { return &Provider{opts: opts} }

// Name is the key of the provider's section in rig.lock.
func (p *Provider) Name() string { return _name }

// Lock pins tools for every supported system. It builds nothing.
func (p *Provider) Lock(
	ctx context.Context,
	tools []core.Tool,
	previous map[string]core.Input,
) (core.ProviderLock, error) {
	nixpkgs, ok := previous[_nixpkgs]
	if !ok {
		var err error
		if nixpkgs, err = p.latest(ctx); err != nil {
			return core.ProviderLock{}, err
		}
	}
	dir, err := p.flake(tools, nixpkgs)
	if err != nil {
		return core.ProviderLock{}, err
	}
	out, err := p.nix(ctx, "eval", p.evaluate("--json", "path:"+dir+"#rigPackages")...)
	if err != nil {
		return core.ProviderLock{}, err
	}
	var systems map[string]map[string]core.Package
	if err = json.Unmarshal(out, &systems); err != nil {
		return core.ProviderLock{}, fmt.Errorf("read the output of nix eval: %w", err)
	}
	if err = checkSeries(tools, systems); err != nil {
		return core.ProviderLock{}, err
	}
	return core.ProviderLock{
		Inputs:  map[string]core.Input{_nixpkgs: nixpkgs},
		Tools:   tools,
		Systems: systems,
	}, nil
}

// checkSeries makes sure nixpkgs provides the series each tool asks for.
func checkSeries(tools []core.Tool, systems map[string]map[string]core.Package) error {
	for system, packages := range systems {
		for _, tool := range tools {
			got := packages[tool.Name].Version
			if tool.Version == "" || got == tool.Version || strings.HasPrefix(got, tool.Version+".") {
				continue
			}
			return core.ConfigErrorf("%s %s: the locked nixpkgs has %q for %s", tool.Name, tool.Version, got, system)
		}
	}
	return nil
}

// Environment returns the toolchain of a lock. A cached one is returned without
// calling nix, which takes seconds.
func (p *Provider) Environment(ctx context.Context, lock core.ProviderLock) (core.Environment, error) {
	system, err := hostSystem()
	if err != nil {
		return core.Environment{}, err
	}
	dir, err := p.flake(lock.Tools, lock.Inputs[_nixpkgs])
	if err != nil {
		return core.Environment{}, err
	}
	envs := filepath.Join(p.opts.CacheDir, "envs")
	base := filepath.Join(envs, filepath.Base(dir)+"-"+system)
	env, ok, err := cached(base + ".json")
	if err != nil || ok {
		return env, err
	}
	if err = os.MkdirAll(envs, _dirPerm); err != nil {
		return core.Environment{}, fmt.Errorf("create the cache directory: %w", err)
	}
	// The profile is a GC root, so nix-collect-garbage keeps the toolchain.
	out, err := p.nix(ctx, "print-dev-env", p.evaluate("--json", "--profile", base+".profile", "path:"+dir)...)
	if err != nil {
		return core.Environment{}, err
	}
	env, err = parseDevEnv(out)
	if err != nil {
		return core.Environment{}, err
	}
	data, err := json.Marshal(env)
	if err != nil {
		return core.Environment{}, fmt.Errorf("encode the environment: %w", err)
	}
	if err = writeAtomic(base+".json", data); err != nil {
		return core.Environment{}, fmt.Errorf("cache the environment: %w", err)
	}
	return env, nil
}

// evaluate adds what every evaluation of a flake needs. Import-from-derivation
// would let an input run a build while it is only being read.
func (*Provider) evaluate(args ...string) []string {
	return append([]string{"--no-update-lock-file", "--option", "allow-import-from-derivation", "false"}, args...)
}

func (p *Provider) latest(ctx context.Context) (core.Input, error) {
	out, err := p.nix(ctx, "flake", "metadata", "--json", "--refresh", _latest)
	if err != nil {
		return core.Input{}, err
	}
	var metadata struct {
		Locked core.Input `json:"locked"`
	}
	if err = json.Unmarshal(out, &metadata); err != nil {
		return core.Input{}, fmt.Errorf("read the output of nix flake metadata: %w", err)
	}
	return metadata.Locked, nil
}

// cached reads a cached environment. A damaged one, or one of which a directory
// is gone, is not used and gets built again. That happens, for example, after
// the profile was deleted and Nix collected garbage.
func cached(path string) (core.Environment, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return core.Environment{}, false, nil
	}
	if err != nil {
		return core.Environment{}, false, fmt.Errorf("read the cached environment: %w", err)
	}
	env, ok := usable(data)
	return env, ok, nil
}

func usable(data []byte) (core.Environment, bool) {
	var env core.Environment
	if json.Unmarshal(data, &env) != nil || slices.ContainsFunc(env.Path, missing) {
		return core.Environment{}, false
	}
	return env, true
}

func missing(dir string) bool {
	_, err := os.Stat(dir)
	return err != nil
}

// parseDevEnv takes only what rig's flake declares. The rest of the output
// belongs to the build environment: HOME, TMPDIR, compilers and so on.
func parseDevEnv(out []byte) (core.Environment, error) {
	var devEnv struct {
		Variables map[string]struct {
			Value json.RawMessage `json:"value"`
		} `json:"variables"`
	}
	if err := json.Unmarshal(out, &devEnv); err != nil {
		return core.Environment{}, fmt.Errorf("read the output of nix print-dev-env: %w", err)
	}
	var path string
	if err := json.Unmarshal(devEnv.Variables["RIG_PATH"].Value, &path); err != nil {
		return core.Environment{}, fmt.Errorf("nix print-dev-env gave no toolchain path: %w", err)
	}
	return core.Environment{Path: filepath.SplitList(path)}, nil
}

func (p *Provider) flake(tools []core.Tool, nixpkgs core.Input) (string, error) {
	files, err := generate(tools, nixpkgs)
	if err != nil {
		return "", err
	}
	return writeFlake(filepath.Join(p.opts.StateDir, "flakes"), files)
}

func (p *Provider) nix(ctx context.Context, command string, args ...string) ([]byte, error) {
	out, err := p.opts.Runner.Output(ctx, "", "nix", append([]string{command}, args...)...)
	if err != nil {
		return nil, &core.Error{Code: core.CodeProvider, Message: "nix " + command + " failed", Err: err}
	}
	return out, nil
}

func hostSystem() (string, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return "x86_64-linux", nil
	case "linux/arm64":
		return "aarch64-linux", nil
	case "darwin/arm64":
		return "aarch64-darwin", nil
	default:
		return "", fmt.Errorf("%s/%s is not supported", runtime.GOOS, runtime.GOARCH)
	}
}
