package core_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

// A checkout that nobody has approved may not make rig wait or fill its memory.
func TestReadingAProjectFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pipe, huge, empty := filepath.Join(dir, "pipe"), filepath.Join(dir, "huge"), filepath.Join(dir, "empty")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(huge, make([]byte, 5<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pipe, huge, "/dev/zero", dir} {
		if _, err := core.ReadProjectFile(path); err == nil {
			t.Errorf("%s was read", path)
		}
	}
	if data, err := core.ReadProjectFile(empty); err != nil || data == nil {
		t.Errorf("an empty file gave %v, %v", data, err)
	}
	if data, err := core.ReadProjectFile(filepath.Join(dir, "none")); err != nil || data != nil {
		t.Errorf("no file gave %v, %v", data, err)
	}
}

// A file too large to compare is still shown in full.
func TestADiffOfLargeFiles(t *testing.T) {
	t.Parallel()
	before := strings.Repeat("a\n", 3000)
	after := strings.Repeat("b\n", 3000) + "the end\n"
	diff := core.Diff("rig.toml", before, after)
	if strings.Count(diff, "\n-a") != 3000 || !strings.Contains(diff, "+the end") {
		t.Errorf("lines are missing from a diff of %d bytes", len(diff))
	}
}
