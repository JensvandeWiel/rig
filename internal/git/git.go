// Package git finds checkouts through the git binary.
package git

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Repository = (*Repository)(nil)

const (
	_idBytes  = 16
	_dirPerm  = 0o700
	_filePerm = 0o600
)

// Runner runs a command and returns its output.
type Runner interface {
	Output(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// Repository implements [core.Repository].
type Repository struct {
	runner Runner
}

// New returns a Repository that runs git through runner.
func New(runner Runner) *Repository { return &Repository{runner: runner} }

// Find returns the checkout that dir is in.
func (r *Repository) Find(ctx context.Context, dir string) (core.Checkout, error) {
	out, err := r.runner.Output(ctx, dir, "git",
		"rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--absolute-git-dir")
	if err != nil {
		return core.Checkout{}, &core.Error{
			Code:    core.CodeNotProject,
			Message: dir + " is not in a git checkout",
			Err:     err,
		}
	}
	const parts = 3
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != parts {
		return core.Checkout{}, fmt.Errorf("unexpected output of git rev-parse: %q", out)
	}
	checkout := core.Checkout{Root: lines[0], CommonDir: lines[1], GitDir: lines[2]}
	if err = belongs(dir, checkout); err != nil {
		return core.Checkout{}, err
	}
	return checkout, nil
}

// belongs rejects a checkout that git's configuration or a ".git" file points
// elsewhere: rig writes in its root and keeps the project's identity in its git
// directory.
func belongs(dir string, checkout core.Checkout) error {
	refuse := func(message string) error {
		return &core.Error{Code: core.CodeNotProject, Message: message, Next: "see `git rev-parse --show-toplevel`"}
	}
	if !within(dir, checkout.Root) {
		return refuse(dir + " is not in the checkout git names for it, " + checkout.Root)
	}
	own := filepath.Join(checkout.Root, ".git")
	if sameFile(own, checkout.GitDir) {
		if linkedElsewhere(own) {
			return refuse(own + " is a link to the git directory of another checkout")
		}
		return nil
	}
	back, err := readID(filepath.Join(checkout.GitDir, "gitdir"))
	if err != nil {
		return err
	}
	switch {
	// A worktree's git directory names the worktree.
	case back != "" && !sameFile(back, own):
		return refuse(checkout.GitDir + " is the git directory of another worktree; `git worktree repair` if it moved")
	// A submodule's and a separate one are not some other checkout's ".git".
	case back == "" && filepath.Base(checkout.GitDir) == ".git":
		return refuse(checkout.GitDir + " is the git directory of another checkout")
	}
	// A separate one serves a single checkout, the one rig first used it from
	// for as long as that one uses it.
	user, err := readID(rootFile(checkout))
	if err != nil {
		return err
	}
	if back == "" && user != "" && !sameFile(user, checkout.Root) && pointsAt(user, checkout.GitDir) {
		return refuse(checkout.GitDir + " is the git directory of " + user + "; a copy needs one of its own")
	}
	return nil
}

// within reports whether dir is root or below it, whatever links and letter
// case the two are written with.
func within(dir, root string) bool {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for {
		if sameFile(resolved, root) {
			return true
		}
		parent := filepath.Dir(resolved)
		if parent == resolved {
			return false
		}
		resolved = parent
	}
}

// linkedElsewhere reports whether path is a link to some ".git", which is
// another checkout's.
func linkedElsewhere(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	return err != nil || filepath.Base(target) == ".git"
}

// pointsAt reports whether the checkout at root has gitDir as its git
// directory.
func pointsAt(root, gitDir string) bool {
	own := filepath.Join(root, ".git")
	if sameFile(own, gitDir) {
		return true
	}
	line, err := readID(own)
	target, ok := strings.CutPrefix(line, "gitdir: ")
	if err != nil || !ok {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	return sameFile(target, gitDir)
}

func rootFile(checkout core.Checkout) string {
	return filepath.Join(checkout.GitDir, "rig", "root")
}

func sameFile(a, b string) bool {
	first, firstErr := os.Stat(a)
	second, secondErr := os.Stat(b)
	return firstErr == nil && secondErr == nil && os.SameFile(first, second)
}

func idFile(commonDir string) string { return filepath.Join(commonDir, "rig", "project-id") }

func homeFile(commonDir string) string { return filepath.Join(commonDir, "rig", "home") }

func projectFile(checkout core.Checkout) string { return idFile(checkout.CommonDir) }

func instanceFile(checkout core.Checkout) string {
	return filepath.Join(checkout.GitDir, "rig", "instance-id")
}

// ProjectID returns the ID stored in the common git directory, so that it
// survives a move. It is empty when the project has none yet.
func (r *Repository) ProjectID(_ context.Context, checkout core.Checkout) (string, error) {
	return readID(projectFile(checkout))
}

// EnsureProjectID returns the project ID, creating it first when needed.
func (r *Repository) EnsureProjectID(_ context.Context, checkout core.Checkout) (string, error) {
	id, err := ensureID(projectFile(checkout))
	if err != nil {
		return "", err
	}
	now, copied, err := home(checkout)
	// A copy is left as it is, for SeparateCopy to tell apart.
	if err != nil || copied {
		return id, err
	}
	return id, noteHome(checkout, now)
}

// InstanceID returns the ID stored in the checkout's own git directory.
func (r *Repository) InstanceID(_ context.Context, checkout core.Checkout) (string, error) {
	return readID(instanceFile(checkout))
}

// EnsureInstanceID returns the instance ID, creating it first when needed.
func (r *Repository) EnsureInstanceID(_ context.Context, checkout core.Checkout) (string, error) {
	id, err := ensureID(instanceFile(checkout))
	if err != nil {
		return "", err
	}
	return id, writeNote(rootFile(checkout), checkout.Root)
}

// Copied reports whether the checkout was copied, with its IDs, from one that
// still exists. It changes nothing.
func (r *Repository) Copied(_ context.Context, checkout core.Checkout) (bool, error) {
	// Without a note there is nothing to compare with.
	noted, err := readID(homeFile(checkout.CommonDir))
	if err != nil || noted == "" {
		return false, err
	}
	_, copied, err := home(checkout)
	return copied, err
}

// SeparateCopy removes the IDs from a checkout that was copied with them.
func (r *Repository) SeparateCopy(_ context.Context, checkout core.Checkout) (bool, error) {
	now, copied, err := home(checkout)
	if err != nil {
		return false, err
	}
	if copied {
		for _, path := range []string{projectFile(checkout), instanceFile(checkout)} {
			if err = os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, fmt.Errorf("remove an ID: %w", err)
			}
		}
	}
	return copied, noteHome(checkout, now)
}

// home compares the checkout with the note rig keeps beside its IDs: which
// directory holds them, and where it was. A moved directory is still the same
// one, and a copy is another, whether or not the original is still in its place.
// One found at the noted path is taken to be the original, so that a restored
// backup or a renumbered device changes nothing. A move to another file system
// is a copy. It returns the note that fits the checkout.
func home(checkout core.Checkout) (string, bool, error) {
	dir := filepath.Dir(idFile(checkout.CommonDir))
	if err := os.MkdirAll(dir, _dirPerm); err != nil {
		return "", false, fmt.Errorf("note where the IDs are: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", false, fmt.Errorf("look at %s: %w", dir, err)
	}
	directory := identity(info)
	if directory == "" {
		return "", false, fmt.Errorf("%s has no file identity", dir)
	}
	now := directory + "\n" + checkout.CommonDir

	noted, err := readID(homeFile(checkout.CommonDir))
	if err != nil || noted == "" {
		return now, false, err
	}
	was, path, found := strings.Cut(noted, "\n")
	// rig once noted the path only.
	if !found {
		was, path = "", noted
	}
	switch {
	case was == directory:
		return now, false, nil
	case path != checkout.CommonDir:
		return now, true, nil
	}
	// Another directory at the noted path: the original may have been moved
	// aside, and this put in its place.
	moved, err := besides(checkout.CommonDir, was)
	return now, moved, err
}

// besides reports whether a checkout next to this one has the directory with
// the identity was.
func besides(commonDir, was string) (bool, error) {
	root := filepath.Dir(commonDir)
	entries, err := os.ReadDir(filepath.Dir(root))
	if errors.Is(err, fs.ErrPermission) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for the original checkout: %w", err)
	}
	for _, entry := range entries {
		dir := filepath.Join(filepath.Dir(root), entry.Name(), filepath.Base(commonDir), "rig")
		// Whatever cannot be looked at is not the original.
		if info, statErr := os.Stat(dir); statErr == nil && identity(info) == was {
			return true, nil
		}
	}
	return false, nil
}

// identity tells a directory from every other; empty when the system does not
// say.
func identity(info fs.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

// noteHome writes the note of [home].
func noteHome(checkout core.Checkout, note string) error {
	return writeNote(homeFile(checkout.CommonDir), note)
}

// writeNote writes a note in one step: half a note would make a copy look like
// the original.
func writeNote(path, note string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "note-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(note + "\n")
	if err = errors.Join(writeErr, tmp.Chmod(_filePerm), tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func readID(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func ensureID(path string) (string, error) {
	if id, err := readID(path); err != nil || id != "" {
		return id, err
	}
	raw := make([]byte, _idBytes)
	// Read never fails, see the documentation of crypto/rand.
	_, _ = rand.Read(raw)
	if err := os.MkdirAll(filepath.Dir(path), _dirPerm); err != nil {
		return "", fmt.Errorf("store an ID: %w", err)
	}
	// Write it in full elsewhere first, then link it into place. A second rig
	// that does the same loses, and both read the winner's ID.
	tmp, err := os.CreateTemp(filepath.Dir(path), "id-*")
	if err != nil {
		return "", fmt.Errorf("store an ID: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(hex.EncodeToString(raw) + "\n")
	if err = errors.Join(writeErr, tmp.Chmod(_filePerm), tmp.Close()); err != nil {
		return "", fmt.Errorf("store an ID: %w", err)
	}
	if err = os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("store an ID: %w", err)
	}
	return readID(path)
}
