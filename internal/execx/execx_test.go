package execx_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JensvandeWiel/rig/internal/execx"
)

func TestOutputReportsStandardError(t *testing.T) {
	t.Parallel()
	_, err := execx.Runner{}.Output(t.Context(), "", "sh", "-c", "echo broken >&2; exit 1")
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("got %v", err)
	}
}

// The command takes the place of the process that ran it, so a signal sent to
// rig reaches it and nothing is left behind.
func TestExecReplacesTheProcess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A link, not a script of its own: running a file that was just written
	// fails now and then while other tests fork.
	if err := os.Symlink("/bin/sh", filepath.Join(dir, "rig-test-tool")); err != nil {
		t.Fatal(err)
	}
	// The tool is found in the PATH given to it, not in that of the test.
	out, err := execx.Runner{}.Output(t.Context(), "", "env", _helper+"="+dir,
		os.Args[0], "rig-test-tool", "-c", `echo "$$ $GREETING $1"`, "sh", "world")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || lines[1] != lines[0]+" hello world" {
		t.Errorf("output %q", out)
	}
	if _, err = strconv.Atoi(lines[0]); err != nil {
		t.Error(err)
	}
}

func TestExecKeepsTheExitCode(t *testing.T) {
	t.Parallel()
	_, err := execx.Runner{}.Output(t.Context(), "", "env", _helper+"=/bin", os.Args[0], "sh", "-c", "exit 3")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Errorf("got %v", err)
	}
}

func TestExecReportsAMissingCommand(t *testing.T) {
	t.Parallel()
	if err := (execx.Runner{}).Exec(t.Context(), []string{"rig-no-such-tool"}, nil); err == nil {
		t.Error("no error")
	}
}

// What is detached leads a session of its own, sees only the environment it was
// given and writes to the log.
func TestDetach(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "log")
	err := execx.Runner{}.Detach(t.Context(), log, []string{"ONLY=this"},
		"/bin/sh", "-c", `echo "$ONLY ${HOME:-none}"; echo done`)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, readErr := os.ReadFile(log)
		if readErr == nil && string(data) == "this none\ndone\n" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("log %q, %v", data, readErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
