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

	"golang.org/x/term"

	"github.com/JensvandeWiel/rig/cmd"
	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/git"
	"github.com/JensvandeWiel/rig/internal/lang"
	"github.com/JensvandeWiel/rig/internal/provider/nix"
	"github.com/JensvandeWiel/rig/internal/registry"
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
	app := core.New(core.Deps{
		Repository: git.New(runner),
		Registry:   registry.New(filepath.Join(stateDir, "registry.db")),
		Codec:      config.Codec{},
		Provider:   nix.New(nix.Options{Runner: runner, StateDir: stateDir, CacheDir: cacheDir}),
		Frameworks: []core.Framework{framework.Laravel{}},
		Runtimes:   []core.Runtime{lang.PHP{}, lang.JavaScript{}},
		Version:    cmd.Version,
	})
	return cmd.Run(ctx, cmd.Options{
		App:     app,
		Runner:  runner,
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
