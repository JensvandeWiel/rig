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
