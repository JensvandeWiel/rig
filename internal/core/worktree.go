package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Tree is one working tree git knows of a repository.
type Tree struct {
	Root string
	// Branch is empty for a detached HEAD.
	Branch string
	// Locked keeps git, and rig, from pruning it: its disk may be away.
	Locked bool
}

// Listed is a working tree of the project.
type Listed struct {
	Root   string `json:"root"`
	Branch string `json:"branch,omitempty"`
	// Slug is empty for the main checkout and for a worktree not set up yet.
	Slug string `json:"slug,omitempty"`
	Main bool   `json:"main"`
	// WebPort is zero until the tree is set up.
	WebPort int `json:"webPort,omitempty"`
}

// Worktrees lists the working trees of the project around dir, the main one
// first.
func (a *App) Worktrees(ctx context.Context, dir string) ([]Listed, error) {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("find the checkout: %w", err)
	}
	trees, err := a.deps.Repository.Trees(ctx, checkout)
	if err != nil {
		return nil, fmt.Errorf("list the worktrees: %w", err)
	}
	records, err := a.deps.Registry.Instances(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the registry: %w", err)
	}
	projectID, err := a.deps.Repository.ProjectID(ctx, checkout)
	if err != nil {
		return nil, fmt.Errorf("read the project ID: %w", err)
	}
	out := make([]Listed, len(trees))
	for i, tree := range trees {
		out[i] = Listed{Root: tree.Root, Branch: tree.Branch, Main: i == 0}
		for _, record := range records {
			if record.Project == projectID && record.Root == tree.Root {
				out[i].Slug, out[i].WebPort = record.Slug, record.Ports["PORT_WEB"]
			}
		}
	}
	return out, nil
}

// Worktree returns the working tree with that slug, branch or folder name.
func (a *App) Worktree(ctx context.Context, dir, name string) (Listed, error) {
	trees, err := a.Worktrees(ctx, dir)
	if err != nil {
		return Listed{}, err
	}
	// One after the other: a slug may be another tree's branch.
	for _, matches := range []func(Listed) bool{
		func(t Listed) bool { return t.Slug == name },
		func(t Listed) bool { return t.Branch == name },
		func(t Listed) bool { return filepath.Base(t.Root) == name },
	} {
		for _, tree := range trees {
			if name != "" && matches(tree) {
				return tree, nil
			}
		}
	}
	return Listed{}, &Error{Code: CodeUsage, Message: "no worktree " + name, Next: "see `rig wt ls`"}
}

// AddWorktree makes a worktree for a branch next to the main checkout, and
// copies the files of rig.toml into it. A branch that does not exist starts
// from HEAD. It does not set the worktree up: that is `up` there.
func (a *App) AddWorktree(ctx context.Context, dir, branch string) (Listed, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Listed{}, err
	}
	if _, err = a.currentLock(project); err != nil {
		return Listed{}, err
	}
	if err = a.requireApproval(ctx, project); err != nil {
		return Listed{}, err
	}
	// A copied .env would point at the main checkout's database.
	if project.Config.Env.Mode == EnvOff {
		return Listed{}, &Error{
			Code:    CodeConfig,
			Message: "with env.mode off a worktree would use the main checkout's database",
			Next:    "set env.mode to process or file",
		}
	}
	trees, err := a.deps.Repository.Trees(ctx, project.Checkout)
	if err != nil {
		return Listed{}, fmt.Errorf("list the worktrees: %w", err)
	}
	if len(trees) == 0 {
		return Listed{}, errors.New("git lists no working tree")
	}
	main := trees[0].Root
	path, err := a.worktreePath(ctx, project, main, branch)
	if err != nil {
		return Listed{}, err
	}
	if err = a.deps.Repository.AddTree(ctx, project.Checkout, path, branch); err != nil {
		return Listed{}, &Error{Code: CodeUsage, Message: "git cannot add the worktree: " + err.Error()}
	}
	added := Listed{Root: path, Branch: branch}
	for _, name := range project.Config.Worktree.Copy {
		if err = copyFile(main, path, name); err != nil {
			return added, fmt.Errorf("copy %s into %s: %w", name, path, err)
		}
	}
	return added, nil
}

// worktreePath fills in worktree.dir, seen from the main checkout.
func (a *App) worktreePath(ctx context.Context, p *Project, main, branch string) (string, error) {
	projectID, err := a.deps.Repository.ProjectID(ctx, p.Checkout)
	if err != nil {
		return "", fmt.Errorf("read the project ID: %w", err)
	}
	record, found, err := a.deps.Registry.Record(ctx, projectID)
	if err != nil {
		return "", fmt.Errorf("read the registry: %w", err)
	}
	name := p.Config.Name
	if found {
		name = record.Name
	}
	taken, err := a.slugs(ctx, projectID, "")
	if err != nil {
		return "", err
	}
	slug := Slug(branch, main, taken)
	path := filepath.Join(main, strings.NewReplacer("{project}", name, "{slug}", slug).Replace(p.Config.Worktree.Dir))
	if filepath.Dir(path) != filepath.Dir(main) || path == main {
		return "", ConfigErrorf("worktree.dir: %q is not a folder next to the project", p.Config.Worktree.Dir)
	}
	return path, nil
}

// copyFile copies a file of one checkout into another that lacks it. What is
// copied, such as .env, holds keys.
func copyFile(from, to, name string) error {
	for _, root := range []string{from, to} {
		if err := noLinks(root, name); err != nil {
			return err
		}
	}
	data, err := readProject(from, name)
	if err != nil || data == nil {
		return err
	}
	// What rig wrote there is the other checkout's database and keys.
	if bytes.Contains(data, []byte(_blockBegin)) {
		data = []byte(emptyEnvBlock(string(data)))
	}
	if _, err = os.Lstat(filepath.Join(to, name)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(filepath.Join(to, name)), _stateDirPerm); err != nil {
		return fmt.Errorf("make the folder of %s: %w", name, err)
	}
	return writeSecretFile(to, name, data)
}

// noLinks refuses a path below root that goes through a link: what a repository
// holds may lead anywhere.
func noLinks(root, name string) error {
	path := root
	for part := range strings.SplitSeq(filepath.Clean(name), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("look at %s: %w", path, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return &Error{Code: CodeConfig, Message: path + " is a link", Next: "replace it with a file"}
		}
	}
	return nil
}
