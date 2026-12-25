package lang_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/lang"
)

// fakePHP is a toolchain laid out as nixpkgs lays out PHP.
func fakePHP(t *testing.T) core.Environment {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"bin/php", "lib/php.ini"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return core.Environment{Path: []string{t.TempDir(), filepath.Join(dir, "bin")}}
}

func TestGuardListsTheWrappersDirectoryAndItsOwn(t *testing.T) {
	t.Parallel()
	toolchain := fakePHP(t)
	lib := filepath.Join(filepath.Dir(toolchain.Path[1]), "lib")
	runtime := lang.PHP{GuardDir: t.TempDir()}
	request := core.GuardRequest{
		Root: t.TempDir(), GitDir: t.TempDir(), Mode: core.EnvProcess, Toolchain: toolchain,
	}

	vars, err := runtime.Guard(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if want := lib + ":" + filepath.Join(runtime.GuardDir, "ini"); vars["PHP_INI_SCAN_DIR"] != want {
		t.Errorf("scan directories %q, want %q", vars["PHP_INI_SCAN_DIR"], want)
	}
	records, err := filepath.Glob(filepath.Join(runtime.GuardDir, "checkouts", "*.json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("records %v, %v", records, err)
	}
	info, err := os.Stat(records[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the record with passwords has mode %v", info.Mode())
	}

	// Off: PHP keeps its extensions and loads no guard.
	request.Mode = core.EnvOff
	if vars, err = runtime.Guard(t.Context(), request); err != nil || vars["PHP_INI_SCAN_DIR"] != lib {
		t.Errorf("off mode scans %q, %v", vars["PHP_INI_SCAN_DIR"], err)
	}
}

func TestGuardFailsWithoutAKnownPHP(t *testing.T) {
	t.Parallel()
	request := core.GuardRequest{Root: t.TempDir(), Mode: core.EnvProcess}
	if _, err := (lang.PHP{GuardDir: t.TempDir()}).Guard(t.Context(), request); err == nil {
		t.Error("no error without PHP")
	}
	request.Toolchain = fakePHP(t)
	_, err := lang.PHP{GuardDir: filepath.Join(t.TempDir(), "a:b")}.Guard(t.Context(), request)
	if err == nil || !strings.Contains(err.Error(), "colon") {
		t.Errorf("a colon in the state directory: %v", err)
	}
}
