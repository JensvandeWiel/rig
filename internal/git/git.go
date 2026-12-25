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

func projectFile(checkout core.Checkout) string {
	return filepath.Join(checkout.CommonDir, "rig", "project-id")
}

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
	return ensureID(projectFile(checkout))
}

// InstanceID returns the ID stored in the checkout's own git directory.
func (r *Repository) InstanceID(_ context.Context, checkout core.Checkout) (string, error) {
	return readID(instanceFile(checkout))
}

// EnsureInstanceID returns the instance ID, creating it first when needed.
func (r *Repository) EnsureInstanceID(_ context.Context, checkout core.Checkout) (string, error) {
	return ensureID(instanceFile(checkout))
}

// Forget removes both IDs from the checkout.
func (r *Repository) Forget(_ context.Context, checkout core.Checkout) error {
	for _, path := range []string{projectFile(checkout), instanceFile(checkout)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove an ID: %w", err)
		}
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
