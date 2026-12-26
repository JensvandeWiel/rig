package git

import (
	"context"
	"fmt"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_git      = "git"
	_worktree = "worktree"
)

// Branch implements [core.Repository].
func (r *Repository) Branch(ctx context.Context, checkout core.Checkout) (string, error) {
	out, err := r.runner.Output(ctx, checkout.Root, _git, "branch", "--show-current")
	if err != nil {
		return "", fmt.Errorf("read the branch: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Trees implements [core.Repository].
func (r *Repository) Trees(ctx context.Context, checkout core.Checkout) ([]core.Tree, error) {
	out, err := r.runner.Output(ctx, checkout.Root, _git, _worktree, "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("list the worktrees: %w", err)
	}
	var trees []core.Tree
	// Each tree is a run of fields, ended by an empty one.
	for field := range strings.SplitSeq(string(out), "\x00") {
		key, value, _ := strings.Cut(field, " ")
		switch {
		case key == _worktree:
			trees = append(trees, core.Tree{Root: value})
		case key == "locked" && len(trees) > 0:
			trees[len(trees)-1].Locked = true
		case key == "branch" && len(trees) > 0:
			trees[len(trees)-1].Branch = strings.TrimPrefix(value, "refs/heads/")
		}
	}
	return trees, nil
}

// AddTree implements [core.Repository].
func (r *Repository) AddTree(ctx context.Context, checkout core.Checkout, path, branch string) error {
	// It refuses what would be read as an option or as something else than a
	// branch.
	if _, err := r.runner.Output(ctx, checkout.Root, _git, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("%q is not a branch name: %w", branch, err)
	}
	known, err := r.runner.Output(ctx, checkout.Root, _git, "for-each-ref", "--format=%(refname)",
		"refs/heads/"+branch, "refs/remotes/*/"+branch)
	if err != nil {
		return fmt.Errorf("look for the branch: %w", err)
	}
	args := []string{_worktree, "add", "-b", branch, "--", path}
	// git itself follows a remote's branch of that name.
	if len(strings.TrimSpace(string(known))) > 0 {
		args = []string{_worktree, "add", "--", path, branch}
	}
	if _, err = r.runner.Output(ctx, checkout.Root, _git, args...); err != nil {
		return fmt.Errorf("add a worktree: %w", err)
	}
	return nil
}

// Changes implements [core.Repository]: the changed files, then the unknown.
func (r *Repository) Changes(ctx context.Context, checkout core.Checkout) ([]string, []string, error) {
	out, err := r.runner.Output(ctx, checkout.Root, _git, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return nil, nil, fmt.Errorf("read the state of %s: %w", checkout.Root, err)
	}
	// Each entry is two letters, a space and a path. A rename is followed by
	// the path it had.
	const prefix = len("XY ")
	fields := strings.Split(string(out), "\x00")
	var changed, untracked []string
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		if len(field) <= prefix {
			continue
		}
		state, path := field[:2], field[prefix:]
		if state == "??" {
			untracked = append(untracked, path)
			continue
		}
		changed = append(changed, path)
		if strings.ContainsAny(state, "RC") {
			i++
		}
	}
	return changed, untracked, nil
}

// RemoveTree implements [core.Repository].
func (r *Repository) RemoveTree(ctx context.Context, checkout core.Checkout, path string) error {
	_, err := r.runner.Output(ctx, checkout.Root, _git, _worktree, "remove", "--force", "--", path)
	if err != nil {
		return fmt.Errorf("remove the worktree: %w", err)
	}
	return nil
}
