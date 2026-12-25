package execx_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/execx"
)

func TestRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$GREETING $1\"\nexit 3\n"
	if err := os.WriteFile(filepath.Join(dir, "rig-test-tool"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	// The tool is found in the PATH given to it, not in that of the test.
	code, err := execx.Runner{}.Run(t.Context(), execx.Command{
		Args:   []string{"rig-test-tool", "world"},
		Env:    []string{"PATH=" + dir, "GREETING=hello"},
		Stdout: &out,
	})
	if err != nil || code != 3 || out.String() != "hello world\n" {
		t.Errorf("code %d, output %q, %v", code, out.String(), err)
	}
}

func TestOutputReportsStandardError(t *testing.T) {
	t.Parallel()
	_, err := execx.Runner{}.Output(t.Context(), "", "sh", "-c", "echo broken >&2; exit 1")
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("got %v", err)
	}
}

// A command must not inherit an ignored interrupt, or Ctrl-C would not stop it.
func TestRunLeavesInterruptsToTheCommand(t *testing.T) {
	t.Parallel()
	code, err := execx.Runner{}.Run(t.Context(), execx.Command{
		Args: []string{"/bin/sh", "-c", "kill -INT $$; exit 0"},
	})
	const interrupted = 128 + 2
	if err != nil || code != interrupted {
		t.Errorf("code %d, want %d, %v", code, interrupted, err)
	}
}
