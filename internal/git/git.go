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
	return core.Checkout{Root: lines[0], CommonDir: lines[1], GitDir: lines[2]}, nil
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
	return id, keepHome(checkout)
}

// keepHome notes where the IDs are, unless the noted place still holds them too:
// then this is a copy, which SeparateCopy tells apart. Rewriting after a move
// lets a later copy of the moved checkout be seen.
func keepHome(checkout core.Checkout) error {
	noted, err := readID(homeFile(checkout.CommonDir))
	if err != nil || noted == checkout.CommonDir {
		return err
	}
	if noted != "" {
		shared, sharedErr := sharesID(noted, checkout.CommonDir)
		if sharedErr != nil || shared {
			return sharedErr
		}
	}
	return noteHome(checkout)
}

// InstanceID returns the ID stored in the checkout's own git directory.
func (r *Repository) InstanceID(_ context.Context, checkout core.Checkout) (string, error) {
	return readID(instanceFile(checkout))
}

// EnsureInstanceID returns the instance ID, creating it first when needed.
func (r *Repository) EnsureInstanceID(_ context.Context, checkout core.Checkout) (string, error) {
	return ensureID(instanceFile(checkout))
}

// SeparateCopy removes the IDs from a checkout that was copied with them. Next
// to the IDs rig notes where they are: when another place still holds the same
// project ID, this one is a copy, and when none does, this one was moved.
func (r *Repository) SeparateCopy(_ context.Context, checkout core.Checkout) (bool, error) {
	noted, err := readID(homeFile(checkout.CommonDir))
	if err != nil || noted == checkout.CommonDir {
		return false, err
	}
	copied := false
	if noted != "" {
		copied, err = sharesID(noted, checkout.CommonDir)
		if err != nil {
			return false, err
		}
	}
	if copied {
		for _, path := range []string{projectFile(checkout), instanceFile(checkout)} {
			if err = os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, fmt.Errorf("remove an ID: %w", err)
			}
		}
	}
	return copied, noteHome(checkout)
}

// sharesID reports whether the git directory at other is another one than that
// at this, with the same project ID.
func sharesID(other, this string) (bool, error) {
	theirs, err := readID(idFile(other))
	if err != nil || theirs == "" {
		return false, err
	}
	ours, err := readID(idFile(this))
	if err != nil || ours != theirs {
		return false, err
	}
	their, theirErr := os.Stat(idFile(other))
	our, ourErr := os.Stat(idFile(this))
	if err = errors.Join(theirErr, ourErr); err != nil {
		return false, fmt.Errorf("compare two checkouts: %w", err)
	}
	// One directory may be reached by two paths.
	return !os.SameFile(their, our), nil
}

// noteHome records where the IDs of the project are.
func noteHome(checkout core.Checkout) error {
	path := homeFile(checkout.CommonDir)
	if err := os.MkdirAll(filepath.Dir(path), _dirPerm); err != nil {
		return fmt.Errorf("note where the IDs are: %w", err)
	}
	if err := os.WriteFile(path, []byte(checkout.CommonDir+"\n"), _filePerm); err != nil {
		return fmt.Errorf("note where the IDs are: %w", err)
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
