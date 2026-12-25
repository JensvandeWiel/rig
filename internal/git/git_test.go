package git_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/git"
)

func TestProjectID(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), dir, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	checkout, err := repository.Find(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if id, idErr := repository.ProjectID(t.Context(), checkout); idErr != nil || id != "" {
		t.Fatalf("a new project has ID %q, %v", id, idErr)
	}
	first, err := repository.EnsureProjectID(t.Context(), checkout)
	if err != nil || first == "" {
		t.Fatal(first, err)
	}

	// The ID survives a move.
	moved := dir + "-moved"
	if err = os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	checkout, err = repository.Find(t.Context(), moved)
	if err != nil {
		t.Fatal(err)
	}
	if again, idErr := repository.EnsureProjectID(t.Context(), checkout); idErr != nil || again != first {
		t.Errorf("got %q, want %q, %v", again, first, idErr)
	}
}

func TestOutsideARepository(t *testing.T) {
	t.Parallel()
	_, err := git.New(execx.Runner{}).Find(t.Context(), t.TempDir())
	if core.CodeOf(err) != core.CodeNotProject {
		t.Errorf("got %v", err)
	}
}

func TestAWorktreeHasItsOwnInstanceID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	main, added := filepath.Join(dir, "main"), filepath.Join(dir, "added")
	runner := execx.Runner{}
	for _, args := range [][]string{
		{"init", "-q", main},
		{"-C", main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x", "--allow-empty"},
		{"-C", main, "worktree", "add", "-q", added},
	} {
		if _, err := runner.Output(t.Context(), dir, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	repository := git.New(runner)
	ids := map[string]bool{}
	for path, linked := range map[string]bool{main: false, added: true} {
		checkout, err := repository.Find(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if checkout.Linked() != linked {
			t.Errorf("%s: linked=%t", path, checkout.Linked())
		}
		id, err := repository.EnsureInstanceID(t.Context(), checkout)
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if len(ids) != 2 {
		t.Errorf("IDs %v", ids)
	}
}

func TestForgetRemovesBothIDs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), dir, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	checkout, err := repository.Find(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	project, projectErr := repository.EnsureProjectID(t.Context(), checkout)
	instance, instanceErr := repository.EnsureInstanceID(t.Context(), checkout)
	if projectErr != nil || instanceErr != nil {
		t.Fatal(projectErr, instanceErr)
	}
	// Twice, as after an interrupted run.
	for range 2 {
		if err = repository.Forget(t.Context(), checkout); err != nil {
			t.Fatal(err)
		}
	}
	newProject, projectErr := repository.EnsureProjectID(t.Context(), checkout)
	newInstance, instanceErr := repository.EnsureInstanceID(t.Context(), checkout)
	if projectErr != nil || instanceErr != nil || newProject == project || newInstance == instance {
		t.Errorf("%q %q %v %v", newProject, newInstance, projectErr, instanceErr)
	}
}
