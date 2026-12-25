// Command rig gives a Laravel project, and every git worktree of it, its own
// reproducible local environment.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/term"

	"github.com/JensvandeWiel/rig/cmd"
	"github.com/JensvandeWiel/rig/internal/api"
	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/git"
	"github.com/JensvandeWiel/rig/internal/lang"
	"github.com/JensvandeWiel/rig/internal/provider/nix"
	"github.com/JensvandeWiel/rig/internal/registry"
	"github.com/JensvandeWiel/rig/internal/service"
	"github.com/JensvandeWiel/rig/internal/supervisor"
)

func main() {
	code, err := run(context.Background())
	if err != nil {
		slog.New(slog.NewTextHandler(os.Stderr, nil)).
			ErrorContext(context.Background(), "rig cannot start", "error", err)
		code = 1
	}
	os.Exit(code)
}

// run wires the adapters and runs the command line.
func run(ctx context.Context) (int, error) {
	dir, err := os.Getwd()
	if err != nil {
		return 0, fmt.Errorf("find the working directory: %w", err)
	}
	stateDir, stateErr := xdgDir("XDG_STATE_HOME", ".local/state")
	cacheDir, cacheErr := xdgDir("XDG_CACHE_HOME", ".cache")
	if err = errors.Join(stateErr, cacheErr); err != nil {
		return 0, err
	}
	runner := execx.Runner{}
	records := registry.New(filepath.Join(stateDir, "registry.db"))
	logs := supervisor.NewLogs(supervisor.LogsOptions{Dir: filepath.Join(stateDir, "logs")})
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	daemon := api.NewClient(api.ClientOptions{
		Dir:    stateDir,
		Logs:   logs,
		Schema: registry.Schema(),
		Notify: func(message string) { fmt.Fprintln(os.Stderr, message) },
		Spawn:  func(ctx context.Context) error { return spawn(ctx, runner, stateDir) },
	})
	app := core.New(core.Deps{
		Repository: git.New(runner),
		// Commands read the registry themselves; the daemon changes it.
		Registry:   api.NewRegistry(records, daemon),
		Codec:      config.Codec{},
		Provider:   nix.New(nix.Options{Runner: runner, StateDir: stateDir, CacheDir: cacheDir}),
		Frameworks: []core.Framework{framework.Laravel{}},
		Runtimes:   []core.Runtime{lang.PHP{GuardDir: filepath.Join(stateDir, "guard")}, lang.JavaScript{}},
		Services:   []core.ServiceDriver{service.Postgres{Runner: runner}, service.Valkey{}},
		Version:    cmd.Version,
		StateDir:   stateDir,

		CreateSQLite: service.CreateSQLite,
	})
	return cmd.Run(ctx, cmd.Options{
		App:    app,
		Runner: runner,
		Daemon: daemon,
		Serve: func(ctx context.Context) error {
			return api.Serve(ctx, api.ServerOptions{
				Dir:      stateDir,
				Registry: records,
				Supervisor: supervisor.New(supervisor.Options{
					Processes: runner, Store: records, Logs: logs, Logger: logger,
				}),
				Logs:    logs,
				Logger:  logger,
				Version: cmd.Version,
				Schema:  registry.Schema(),
			})
		},
		Dir:     dir,
		Environ: os.Environ(),
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Interactive: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
		},
	}, os.Args[1:]), nil
}

// spawn starts this rig as the daemon, with a clean environment.
func spawn(ctx context.Context, runner execx.Runner, stateDir string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find rig: %w", err)
	}
	if err = os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create the state directory: %w", err)
	}
	return runner.Detach(ctx, filepath.Join(stateDir, api.LogName), cleanEnv(os.Environ()), self, "daemon")
}

// cleanEnv keeps what the daemon needs to find its files and tools. What is
// particular to the shell that happened to start it stays behind, TMPDIR too:
// that of a "nix develop" shell is removed when the shell ends.
func cleanEnv(environ []string) []string {
	keep := []string{
		"HOME", "USER", "LOGNAME", "PATH", "LANG", "LC_ALL", "XDG_STATE_HOME", "XDG_CACHE_HOME",
		"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "NIX_PATH", "NIX_PROFILES", "NIX_SSL_CERT_FILE", "SSL_CERT_FILE",
	}
	return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return !slices.Contains(keep, name)
	})
}

// xdgDir returns rig's directory under an XDG base directory.
func xdgDir(variable, fallback string) (string, error) {
	base := os.Getenv(variable)
	// The specification says to ignore a relative path.
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find the home directory: %w", err)
		}
		base = filepath.Join(home, fallback)
	}
	return filepath.Join(base, "rig"), nil
}
