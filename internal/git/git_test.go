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

// A copy has the IDs of its original. A moved checkout does too, but there is
// no original left.
func TestSeparateCopy(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "shop")
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), "", "git", "init", "-q", dir); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	original := find(t, repository, dir)
	// Approving gives a project its ID, long before anything is provisioned.
	first, err := repository.EnsureProjectID(t.Context(), original)
	if err != nil {
		t.Fatal(err)
	}
	copied := dir + "-copy"
	if err = os.CopyFS(copied, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	separate(t, repository, original, false)
	separate(t, repository, find(t, repository, copied), true)
	separate(t, repository, find(t, repository, copied), false)
	if id, idErr := repository.ProjectID(t.Context(), find(t, repository, copied)); idErr != nil || id != "" {
		t.Errorf("the copy kept %q, %v", id, idErr)
	}

	// The same directory by another path is not a copy.
	link := dir + "-link"
	if err = os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	other := core.Checkout{Root: link, CommonDir: filepath.Join(link, ".git"), GitDir: filepath.Join(link, ".git")}
	separate(t, repository, other, false)

	moved := dir + "-moved"
	if err = os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	separate(t, repository, find(t, repository, moved), false)
	if id, idErr := repository.ProjectID(t.Context(), find(t, repository, moved)); idErr != nil || id != first {
		t.Errorf("the moved checkout has %q, want %q, %v", id, first, idErr)
	}
}

// The original is moved aside and a copy takes its place: the copy, though at
// the noted path, is the copy.
func TestACopyInPlaceOfTheOriginal(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "shop")
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), "", "git", "init", "-q", dir); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	if _, err := repository.EnsureProjectID(t.Context(), find(t, repository, dir)); err != nil {
		t.Fatal(err)
	}
	aside := dir + ".bak"
	if err := os.Rename(dir, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS(aside)); err != nil {
		t.Fatal(err)
	}
	// Told without changing anything, so that it can be asked again.
	for path, want := range map[string]bool{dir: true, aside: false, dir + "/.": true} {
		copied, err := repository.Copied(t.Context(), find(t, repository, path))
		if err != nil || copied != want {
			t.Errorf("%s: copied %v, %v", path, copied, err)
		}
	}
	separate(t, repository, find(t, repository, dir), true)
	separate(t, repository, find(t, repository, aside), false)
}

// Neither git's configuration nor a ".git" file may send rig elsewhere.
func TestACheckoutThatPointsElsewhere(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	runner := execx.Runner{}
	for _, name := range []string{"victim", "redirected"} {
		if _, err := runner.Output(t.Context(), parent, "git", "init", "-q", name); err != nil {
			t.Fatal(err)
		}
	}
	outside, borrowed := filepath.Join(parent, "outside"), filepath.Join(parent, "borrowed")
	for _, dir := range []string{outside, borrowed} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	redirected := filepath.Join(parent, "redirected")
	if _, err := runner.Output(t.Context(), redirected, "git", "config", "core.worktree", outside); err != nil {
		t.Fatal(err)
	}
	link := []byte("gitdir: " + filepath.Join(parent, "victim", ".git") + "\n")
	if err := os.WriteFile(filepath.Join(borrowed, ".git"), link, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{redirected, borrowed} {
		_, err := git.New(runner).Find(t.Context(), dir)
		if core.CodeOf(err) != core.CodeNotProject {
			t.Errorf("%s: %v", dir, err)
		}
	}
	linked := filepath.Join(parent, "linked")
	if err := os.Mkdir(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "victim", ".git"), filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := git.New(runner).Find(t.Context(), linked); core.CodeOf(err) != core.CodeNotProject {
		t.Errorf("a link to another checkout: %v", err)
	}
	// A git directory of its own, kept elsewhere, is fine.
	separate, store := filepath.Join(parent, "separate"), filepath.Join(parent, "store")
	if _, err := runner.Output(
		t.Context(), parent, "git", "init", "-q", "--separate-git-dir="+store, separate,
	); err != nil {
		t.Fatal(err)
	}
	find(t, git.New(runner), separate)
}

// rig once noted only the path, which says nothing about a checkout still there.
func TestANoteOfThePathAlone(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "shop")
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), "", "git", "init", "-q", dir); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	checkout := find(t, repository, dir)
	if _, err := repository.EnsureProjectID(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(checkout.CommonDir, "rig", "home")
	if err := os.WriteFile(note, []byte(checkout.CommonDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	separate(t, repository, checkout, false)
}

// No rig command runs between the move and the copy, so only the directory
// itself tells the two apart, whichever is asked first.
func TestACopyOfAMovedCheckout(t *testing.T) {
	t.Parallel()
	for name, copyFirst := range map[string]bool{"the copy first": true, "the moved one first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMoveThenCopy(t, copyFirst)
		})
	}
}

func checkMoveThenCopy(t *testing.T, copyFirst bool) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "shop")
	runner := execx.Runner{}
	if _, err := runner.Output(t.Context(), "", "git", "init", "-q", dir); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	if _, err := repository.EnsureProjectID(t.Context(), find(t, repository, dir)); err != nil {
		t.Fatal(err)
	}
	moved, copied := dir+"-moved", dir+"-copy"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(copied, os.DirFS(moved)); err != nil {
		t.Fatal(err)
	}
	if copyFirst {
		separate(t, repository, find(t, repository, copied), true)
		separate(t, repository, find(t, repository, moved), false)
		return
	}
	separate(t, repository, find(t, repository, moved), false)
	separate(t, repository, find(t, repository, copied), true)
}

func find(t *testing.T, repository *git.Repository, dir string) core.Checkout {
	t.Helper()
	checkout, err := repository.Find(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return checkout
}

func separate(t *testing.T, repository *git.Repository, checkout core.Checkout, want bool) {
	t.Helper()
	got, err := repository.SeparateCopy(t.Context(), checkout)
	if err != nil || got != want {
		t.Errorf("%s: separated=%t, want %t, %v", checkout.Root, got, want, err)
	}
}

// A copy of a checkout with a separate git directory still points at it.
func TestASeparateGitDirectoryServesOneCheckout(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	runner := execx.Runner{}
	dir, store := filepath.Join(parent, "shop"), filepath.Join(parent, "store")
	if _, err := runner.Output(t.Context(), parent, "git", "init", "-q", "--separate-git-dir="+store, dir); err != nil {
		t.Fatal(err)
	}
	repository := git.New(runner)
	if _, err := repository.EnsureInstanceID(t.Context(), find(t, repository, dir)); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(parent, "copy")
	if err := os.CopyFS(second, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Find(t.Context(), second); core.CodeOf(err) != core.CodeNotProject {
		t.Errorf("the copy: %v", err)
	}
	find(t, repository, dir)
	// Moved, it is the same one.
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	find(t, repository, moved)
}
