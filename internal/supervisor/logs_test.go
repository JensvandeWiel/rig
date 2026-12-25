package supervisor_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/supervisor"
)

func TestLogsRotateAndKeepCounting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	options := supervisor.LogsOptions{Dir: dir, MaxFile: 300}
	web := core.ProcessKey{Instance: "i", Name: "web"}
	logs := supervisor.NewLogs(options)
	for range 10 {
		if err := logs.Append(web, "stdout", "line"); err != nil {
			t.Fatal(err)
		}
	}
	// A restarted daemon goes on with the numbers, over all processes.
	logs = supervisor.NewLogs(options)
	if err := logs.Append(core.ProcessKey{Instance: "i", Name: "vite"}, "stdout", "next"); err != nil {
		t.Fatal(err)
	}
	entries, err := logs.Read("i", nil, 9, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Seq != 10 || entries[1].Seq != 11 || entries[1].Process != "vite" {
		t.Errorf("entries %+v", entries)
	}
	info, err := os.Stat(filepath.Join(dir, "i", "web.jsonl"))
	if err != nil || info.Size() > 300 {
		t.Errorf("not rotated: %v %v", info, err)
	}
}

// The newest lines are read from the end, also across the parts it is read in.
func TestReadingTheNewestLines(t *testing.T) {
	t.Parallel()
	logs := supervisor.NewLogs(supervisor.LogsOptions{Dir: t.TempDir()})
	long := strings.Repeat("x", 100_000)
	for i := range 30 {
		text := strconv.Itoa(i)
		if i%7 == 0 {
			text += long
		}
		name := []string{"web", "queue"}[i%2]
		if err := logs.Append(core.ProcessKey{Instance: "i", Name: name}, "stdout", text); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		after       uint64
		limit       int
		first, last uint64
	}{{0, 0, 1, 30}, {0, 25, 6, 30}, {28, 0, 29, 30}, {10, 3, 28, 30}} {
		entries, err := logs.Read("i", nil, test.after, test.limit)
		if err != nil {
			t.Fatal(err)
		}
		if want := int(test.last - test.first + 1); len(entries) != want {
			t.Fatalf("%+v: %d lines", test, len(entries))
		}
		for i, e := range entries {
			number := strconv.FormatUint(e.Seq-1, 10)
			if e.Seq != test.first+uint64(i) || strings.TrimRight(e.Text, "x") != number {
				t.Fatalf("%+v: line %d is %d %.10q", test, i, e.Seq, e.Text)
			}
		}
	}
}

// An instance is a name, not a pattern that reads the logs of others.
func TestReadingTakesNoPattern(t *testing.T) {
	t.Parallel()
	logs := supervisor.NewLogs(supervisor.LogsOptions{Dir: t.TempDir()})
	for _, instance := range []string{"*", "?", "[a-z]*", "..", ".", "/", ""} {
		if _, err := logs.Read(instance, nil, 0, 0); err == nil {
			t.Errorf("%q was read", instance)
		}
	}
}

func TestALogNameCannotLeaveItsDirectory(t *testing.T) {
	t.Parallel()
	logs := supervisor.NewLogs(supervisor.LogsOptions{Dir: t.TempDir()})
	for _, key := range []core.ProcessKey{{Instance: "..", Name: "a"}, {Instance: "i", Name: "../a"}, {}} {
		if err := logs.Append(key, "stdout", "x"); err == nil {
			t.Errorf("%+v was accepted", key)
		}
	}
}

func TestALineCutOffDoesNotTakeTheNextOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key := core.ProcessKey{Instance: "i", Name: "web"}
	if err := os.MkdirAll(filepath.Join(dir, "i"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "i", "web.jsonl"), []byte(`{"seq":1,"te`), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := supervisor.NewLogs(supervisor.LogsOptions{Dir: dir})
	if err := logs.Append(key, "stdout", "after the crash"); err != nil {
		t.Fatal(err)
	}
	entries, err := logs.Read("i", nil, 0, 0)
	if err != nil || len(entries) != 1 || entries[0].Text != "after the crash" {
		t.Errorf("%+v %v", entries, err)
	}
}
