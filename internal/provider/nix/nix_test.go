package nix_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/provider/nix"
)

type fakeNix struct {
	calls []string
	args  [][]string
	eval  string
	bin   string
}

func (f *fakeNix) Output(_ context.Context, _, _ string, args ...string) ([]byte, error) {
	command := strings.Join(args[:min(1, len(args))], "")
	f.calls = append(f.calls, command)
	f.args = append(f.args, args)
	switch command {
	case "flake":
		return []byte(`{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs",` +
			`"rev":"0123456789012345678901234567890123456789","narHash":"sha256-x","lastModified":1}}`), nil
	case "eval":
		return []byte(f.eval), nil
	default:
		data, err := json.Marshal(map[string]any{
			"variables": map[string]any{
				"RIG_PATH": map[string]string{"type": "exported", "value": f.bin},
				"HOME":     map[string]string{"type": "exported", "value": "/homeless-shelter"},
			},
		})
		return data, err
	}
}

func setup(t *testing.T, eval string) (*nix.Provider, *fakeNix, string) {
	t.Helper()
	dir := t.TempDir()
	fake := &fakeNix{eval: eval, bin: dir}
	provider := nix.New(nix.Options{
		Runner:   fake,
		StateDir: filepath.Join(dir, "state"),
		CacheDir: filepath.Join(dir, "cache"),
	})
	return provider, fake, dir
}

const _eval = `{"x86_64-linux":{"php":{"version":"8.4.1","storePath":"/nix/store/x"}}}`

func tools() []core.Tool { return []core.Tool{{Name: "php", Version: "8.4"}} }

func TestLockAndCachedEnvironment(t *testing.T) {
	t.Parallel()
	provider, fake, dir := setup(t, _eval)
	lock, err := provider.Lock(t.Context(), tools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		env, envErr := provider.Environment(t.Context(), lock)
		if envErr != nil {
			t.Fatal(envErr)
		}
		if !slices.Equal(env.Path, []string{dir}) || env.Vars != nil {
			t.Errorf("environment %+v", env)
		}
	}
	// The second environment comes from the cache.
	if want := []string{"flake", "eval", "print-dev-env"}; !slices.Equal(fake.calls, want) {
		t.Errorf("calls %v, want %v", fake.calls, want)
	}

	// No evaluation may build what it reads.
	for _, args := range fake.args[1:] {
		if !strings.Contains(strings.Join(args, " "), "--option allow-import-from-derivation false") {
			t.Errorf("import-from-derivation is on: %v", args)
		}
	}

	// Pinned inputs are kept.
	fake.calls = nil
	if _, err = provider.Lock(t.Context(), tools(), lock.Inputs); err != nil {
		t.Fatal(err)
	}
	if want := []string{"eval"}; !slices.Equal(fake.calls, want) {
		t.Errorf("calls %v, want %v", fake.calls, want)
	}
}

func TestAnotherSeriesIsRefused(t *testing.T) {
	t.Parallel()
	provider, _, _ := setup(t, strings.ReplaceAll(_eval, "8.4.1", "8.40.1"))
	if _, err := provider.Lock(t.Context(), tools(), nil); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("got %v", err)
	}
}

func TestNothingCanInjectNixCode(t *testing.T) {
	t.Parallel()
	good := core.Input{Type: "github", Owner: "NixOS", Repo: "nixpkgs", Rev: strings.Repeat("a", 40)}
	bad := good
	bad.Rev = `"; evil = builtins.abort "`
	tests := map[string]struct {
		tools []core.Tool
		input core.Input
	}{
		"input":     {tools(), bad},
		"version":   {[]core.Tool{{Name: "php", Version: "${x}"}}, good},
		"extension": {[]core.Tool{{Name: "php", Extensions: []string{"a b"}}}, good},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider, fake, dir := setup(t, _eval)
			_, err := provider.Lock(t.Context(), test.tools, map[string]core.Input{"nixpkgs": test.input})
			if core.CodeOf(err) != core.CodeConfig || len(fake.calls) != 0 {
				t.Errorf("got %v after calls %v", err, fake.calls)
			}
			if _, err = os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
				t.Errorf("a flake was written: %v", err)
			}
		})
	}
}

func TestGeneratedFlake(t *testing.T) {
	t.Parallel()
	provider, _, dir := setup(t, _eval)
	if _, err := provider.Lock(t.Context(), tools(), nil); err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(dir, "state", "flakes", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(found))
	for _, path := range found {
		names = append(names, filepath.Base(path))
		if filepath.Ext(path) == ".nix" && filepath.Base(path) != "toolchain.nix" {
			compareGolden(t, path, filepath.Join("testdata", "flake.golden"))
		}
	}
	if len(names) != 4 {
		t.Errorf("files %v", names)
	}
}

func compareGolden(t *testing.T, got, want string) {
	t.Helper()
	gotData, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	wantData, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotData) != string(wantData) {
		t.Errorf("%s differs from %s:\n%s", got, want, gotData)
	}
}
