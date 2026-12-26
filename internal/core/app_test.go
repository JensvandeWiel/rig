package core_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
)

func TestInitWritesOnlyItsFilesAndIsRepeatable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.replace(t, ".gitignore", "/vendor")

	first, err := w.app.Init(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"rig.toml", ".gitignore", "rig.lock"}; !slices.Equal(first.Written, want) {
		t.Errorf("written %v, want %v", first.Written, want)
	}
	second, err := w.app.Init(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Written) != 0 {
		t.Errorf("the second run wrote %v", second.Written)
	}
	if got := w.read(t, ".gitignore"); got != "/vendor\nrig.local.toml\n" {
		t.Errorf(".gitignore is %q", got)
	}
	if got := w.read(t, "rig.toml"); !strings.Contains(got, `name = "my-shop"`) {
		t.Errorf("rig.toml has no name from the folder:\n%s", got)
	}
	entries, err := os.ReadDir(w.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Errorf("unexpected files: %v", entries)
	}
}

// Nothing of an unapproved configuration is built or returned.
func TestToolchainNeedsApproval(t *testing.T) {
	t.Parallel()
	w := initialised(t)

	_, err := w.app.Environment(t.Context(), w.root)
	if core.CodeOf(err) != core.CodeApprovalNeeded {
		t.Fatalf("got %v, want approval needed", err)
	}
	if _, err = w.app.Direnv(t.Context(), w.root); core.CodeOf(err) != core.CodeApprovalNeeded {
		t.Errorf("direnv: got %v, want approval needed", err)
	}
	if w.provider.entered != 0 {
		t.Fatal("the provider built an unapproved toolchain")
	}

	w.approve(t)
	env, err := w.app.Environment(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(env.Toolchain.Path, []string{"/fake/bin"}) {
		t.Errorf("path is %v", env.Toolchain.Path)
	}
}

func TestEveryChangeNeedsApprovalAgain(t *testing.T) {
	t.Parallel()
	tests := map[string]func(*testing.T, *world){
		"config": func(t *testing.T, w *world) {
			t.Helper()
			w.replace(t, "rig.toml", w.read(t, "rig.toml")+"# changed\n")
		},
		"lock": func(t *testing.T, w *world) {
			t.Helper()
			w.replace(t, "rig.lock", strings.Replace(w.read(t, "rig.lock"), `"one"`, `"two"`, 1))
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := initialised(t)
			w.approve(t)
			change(t, w)

			review, err := w.app.Review(t.Context(), w.root)
			if err != nil {
				t.Fatal(err)
			}
			if review.Approved || !strings.Contains(review.Diff, "\n+") {
				t.Errorf("approved=%t, diff:\n%s", review.Approved, review.Diff)
			}
		})
	}
}

func TestLockKeepsPinsUntilUpdate(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	w.provider.latest = "two"

	kept, err := w.app.Lock(t.Context(), w.root, false)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Changed {
		t.Error("lock changed without a change of settings")
	}
	updated, err := w.app.Lock(t.Context(), w.root, true)
	if err != nil {
		t.Fatal(err)
	}
	if rev := updated.Lock.Providers["fake"].Inputs["source"].Rev; !updated.Changed || rev != "two" {
		t.Errorf("changed=%t, rev=%q", updated.Changed, rev)
	}
}

func TestStaleAndTooNewLocksAreRefused(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	lock := w.read(t, "rig.lock")

	w.replace(t, "rig.lock", strings.Replace(lock, `"0.2.0"`, `"0.10.0"`, 1))
	if _, err := w.app.Environment(t.Context(), w.root); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("newer lock: got %v", err)
	}
	w.replace(t, "rig.lock", lock)
	w.replace(t, "rig.toml", strings.Replace(w.read(t, "rig.toml"), `sbcl = "2"`, `sbcl = "3"`, 1))
	if _, err := w.app.Environment(t.Context(), w.root); core.CodeOf(err) != core.CodeLockStale {
		t.Errorf("changed settings: got %v", err)
	}
}

func TestDirenv(t *testing.T) {
	t.Parallel()
	const plain = "watch_file rig.toml rig.lock\neval \"$(rig env --export bash)\"\n"
	tests := map[string]struct{ before, want string }{
		"new file": {want: plain},
		"appended": {before: "layout php\n", want: "layout php\n" + plain},
		"own flake": {
			before: "use flake\n",
			want:   "use flake\nwatch_file rig.toml rig.lock\neval \"$(rig env --export bash --no-toolchain)\"\n",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkDirenv(t, test.before, test.want)
		})
	}
}

// checkDirenv runs direnv twice on a project whose .envrc holds before.
func checkDirenv(t *testing.T, before, want string) {
	t.Helper()
	w := initialised(t)
	w.approve(t)
	if before != "" {
		w.replace(t, ".envrc", before)
	}
	for _, wantWritten := range []bool{true, false} {
		written, err := w.app.Direnv(t.Context(), w.root)
		if err != nil {
			t.Fatal(err)
		}
		if written != wantWritten {
			t.Errorf("written=%t, want %t", written, wantWritten)
		}
	}
	if got := w.read(t, ".envrc"); got != want {
		t.Errorf(".envrc is %q, want %q", got, want)
	}
	if len(w.registry.envrc) == 0 {
		t.Error("the file was not recorded as approved")
	}
}

// A file may hold secrets, so rig keeps its mode.
func TestRewritingKeepsTheFileMode(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.approve(t)
	w.replace(t, ".envrc", "export TOKEN=x\n")
	if _, err := w.app.Direnv(t.Context(), w.root); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(w.root, ".envrc"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
}

// Evaluating an input can run code, so what a repository pins is not evaluated
// before a human approved it.
func TestAnUnapprovedPinIsNotEvaluated(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	w.replace(t, "rig.lock", strings.Replace(w.read(t, "rig.lock"), `"one"`, `"evil"`, 1))
	w.provider.evaluated = nil

	kept, err := w.app.Lock(t.Context(), w.root, false)
	if err != nil || kept.Changed {
		t.Errorf("a current lock: changed=%t, %v", kept.Changed, err)
	}
	w.replace(t, "rig.toml", strings.Replace(w.read(t, "rig.toml"), `sbcl = "2"`, `sbcl = "3"`, 1))
	if _, err = w.app.Lock(t.Context(), w.root, false); core.CodeOf(err) != core.CodeApprovalNeeded {
		t.Errorf("a stale lock: got %v", err)
	}
	if _, err = w.app.Init(t.Context(), w.root); core.CodeOf(err) != core.CodeApprovalNeeded {
		t.Errorf("init: got %v", err)
	}
	if len(w.provider.evaluated) != 0 {
		t.Fatalf("evaluated %v", w.provider.evaluated)
	}
	// update takes nothing from the file.
	if _, err = w.app.Lock(t.Context(), w.root, true); err != nil {
		t.Fatal(err)
	}
	if len(w.provider.evaluated) != 1 || w.provider.evaluated[0] != nil {
		t.Errorf("evaluated %v", w.provider.evaluated)
	}
}

func TestTheDiffHidesNothing(t *testing.T) {
	t.Parallel()
	got := core.Diff("rig.lock", "", "a\rb \u202e c\u009b\x00\xff\té\n")
	const want = "--- rig.lock\n+a\\u{000d}b \\u{202e} c\\u{009b}\\u{0000}\\xff\té\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A repository chooses where its links lead, so rig follows none out of it.
func TestWritesDoNotLeaveTheProject(t *testing.T) {
	t.Parallel()
	commands := map[string]func(*testing.T, *world) error{
		"rig.lock": func(t *testing.T, w *world) error {
			t.Helper()
			_, err := w.app.Lock(t.Context(), w.root, true)
			return err
		},
		".gitignore": func(t *testing.T, w *world) error {
			t.Helper()
			_, err := w.app.Init(t.Context(), w.root)
			return err
		},
		".envrc": func(t *testing.T, w *world) error {
			t.Helper()
			_, err := w.app.Direnv(t.Context(), w.root)
			return err
		},
	}
	for name, command := range commands {
		for _, place := range []string{"outside", "git directory", "another file", "nowhere"} {
			t.Run(name+" "+place, func(t *testing.T) {
				t.Parallel()
				checkLinkOut(t, name, place, command)
			})
		}
	}
}

// checkLinkOut makes the project file name a link to place and runs command.
func checkLinkOut(t *testing.T, name, place string, command func(*testing.T, *world) error) {
	t.Helper()
	const content = "keep me\n"
	w := initialised(t)
	w.approve(t)
	target := filepath.Join(t.TempDir(), "victim")
	if place == "git directory" {
		target = filepath.Join(w.root, ".git", "config")
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if place == "another file" {
		target = filepath.Join(w.root, ".env")
	}
	if place != "nowhere" {
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link(t, target, filepath.Join(w.root, name))

	if err := command(t, w); core.CodeOf(err) != core.CodeConfig {
		t.Errorf("got %v", err)
	}
	data, err := os.ReadFile(target)
	if place == "nowhere" {
		if !os.IsNotExist(err) {
			t.Errorf("the target was made: %q %v", data, err)
		}
		return
	}
	if err != nil || string(data) != content {
		t.Errorf("the target holds %q, %v", data, err)
	}
}

// link replaces path with a link to target.
func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// otherRuntime has a command, and no project here uses it.
type otherRuntime struct{ fakeRuntime }

func (otherRuntime) Name() string { return "ml" }

func (otherRuntime) Commands() []core.Command {
	return []core.Command{{Name: "toggle", Choices: []string{"on"}}}
}

func TestACommandNeedsItsRuntime(t *testing.T) {
	t.Parallel()
	w := initialised(t)
	app := core.New(core.Deps{
		Repository: w.repository,
		Registry:   w.registry,
		Codec:      config.Codec{},
		Provider:   w.provider,
		Frameworks: []core.Framework{fakeFramework{}},
		Runtimes:   []core.Runtime{fakeRuntime{}, otherRuntime{}},
		Version:    "0.2.0",
	})
	if app.Uses(t.Context(), w.root, "ml") || !app.Uses(t.Context(), w.root, "lisp") {
		t.Error("the project uses lisp and not ml")
	}
	_, err := app.RunCommand(t.Context(), w.root, "ml", "toggle", "on", core.UpOptions{})
	if err == nil || core.CodeOf(err) != core.CodeUsage || !strings.Contains(err.Error(), "not a ML project") {
		t.Errorf("got %v", err)
	}
}
