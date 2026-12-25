package supervisor_test

import (
	"os"
	"path/filepath"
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
	entries, err := logs.Read("i", nil, 9)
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
	entries, err := logs.Read("i", nil, 0)
	if err != nil || len(entries) != 1 || entries[0].Text != "after the crash" {
		t.Errorf("%+v %v", entries, err)
	}
}
