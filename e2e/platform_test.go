//go:build platform

// Package e2e_test runs rig against the real git and Nix.
package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.uber.org/goleak"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/git"
	"github.com/JensvandeWiel/rig/internal/lang"
	"github.com/JensvandeWiel/rig/internal/provider/nix"
	"github.com/JensvandeWiel/rig/internal/registry"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// Every platform must report the versions in testdata/versions.txt for the
// committed rig.toml and rig.lock.
func TestSameVersionsOnEveryPlatform(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := filepath.Join(dir, "shop")
	if err := os.CopyFS(root, os.DirFS(filepath.Join("testdata", "shop"))); err != nil {
		t.Fatal(err)
	}
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), root, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	app := core.New(core.Deps{
		Repository: git.New(runner),
		Registry:   registry.New(filepath.Join(dir, "state", "registry.db")),
		Codec:      config.Codec{},
		Provider: nix.New(nix.Options{
			Runner:   runner,
			StateDir: filepath.Join(dir, "state"),
			CacheDir: filepath.Join(dir, "cache"),
		}),
		Frameworks: []core.Framework{framework.Laravel{}},
		Runtimes:   []core.Runtime{lang.PHP{}, lang.JavaScript{}},
		Version:    "0.1.0-dev",
	})

	review, err := app.Review(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.Approve(t.Context(), review); err != nil {
		t.Fatal(err)
	}
	// Locking again on this platform must not change the committed lock. It
	// comes after the approval, which lets rig evaluate the locked inputs.
	locked, err := app.Lock(t.Context(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	if locked.Changed {
		t.Error("rig.lock changed")
	}
	env, err := app.Environment(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}

	script, err := filepath.Abs(filepath.Join("testdata", "versions.sh"))
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"-i"}, envbuild.Merge(os.Environ(), env)...)
	out, err := runner.Output(t.Context(), "", "env", append(args, "sh", "-eu", script)...)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "versions.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(want) {
		t.Errorf("versions:\n%s\nwant:\n%s", out, want)
	}
	// The versions must come from the toolchain, not from the machine.
	for _, tool := range []string{"php", "composer", "node", "bun", "psql", "valkey-server"} {
		found := slices.ContainsFunc(env.Toolchain.Path, func(path string) bool {
			_, statErr := os.Stat(filepath.Join(path, tool))
			return statErr == nil
		})
		if !found {
			t.Errorf("%s is not part of the toolchain", tool)
		}
	}
}

// A project's own flake builds the toolchain of its rig.lock through
// lib.mkToolchain. It must be the same one rig uses.
func TestMkToolchainGivesTheLockedPackages(t *testing.T) {
	t.Parallel()
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	// The NixOS VM gets the compiled test and its data, not the repository.
	if _, err = os.Stat(filepath.Join(repo, "go.mod")); errors.Is(err, fs.ErrNotExist) {
		t.Skip("not run from the repository")
	}
	lockFile := filepath.Join(repo, "e2e", "testdata", "shop", "rig.lock")
	data, err := os.ReadFile(lockFile)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := config.Codec{}.DecodeLock(data)
	if err != nil {
		t.Fatal(err)
	}
	expression := fmt.Sprintf(`map (p: p.outPath) ((builtins.getFlake "path:%s").lib.mkToolchain `+
		`{ lockFile = %s; system = builtins.currentSystem; })`, repo, lockFile)
	runner := execx.Runner{}
	system, err := runner.Output(
		t.Context(),
		"",
		"nix",
		"eval",
		"--impure",
		"--raw",
		"--expr",
		"builtins.currentSystem",
	)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runner.Output(t.Context(), "", "nix", "eval", "--impure", "--json", "--no-write-lock-file",
		"--expr", expression)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	packages := lock.Providers["nix"].Systems[string(system)]
	want := make([]string, 0, len(packages))
	for _, pkg := range packages {
		want = append(want, pkg.StorePath)
	}
	slices.Sort(got)
	slices.Sort(want)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("packages %v, want %v", got, want)
	}
}
