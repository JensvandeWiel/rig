package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Direnv writes .envrc, or adds rig's lines to it, and records the result as
// approved. A file that already loads a flake only gets rig's variables.
func (a *App) Direnv(ctx context.Context, dir string) (bool, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return false, err
	}
	if _, err = a.currentLock(project); err != nil {
		return false, err
	}
	if err = a.requireApproval(ctx, project); err != nil {
		return false, err
	}
	root := project.Checkout.Root
	data, err := readProject(root, _envrcFile)
	if err != nil {
		return false, err
	}
	export := "rig env --export bash"
	usesFlake := slices.ContainsFunc(splitLines(string(data)), func(line string) bool {
		return strings.HasPrefix(strings.TrimSpace(line), "use flake")
	})
	if usesFlake {
		export += " --no-toolchain"
	}
	written, err := appendLines(root, _envrcFile, "watch_file "+ConfigFile+" "+LockFile, `eval "$(`+export+`)"`)
	if err != nil {
		return false, err
	}
	data, err = readProject(root, _envrcFile)
	if err != nil {
		return false, err
	}
	id, err := a.deps.Repository.ProjectID(ctx, project.Checkout)
	if err != nil {
		return false, fmt.Errorf("read the project ID: %w", err)
	}
	if err = a.deps.Registry.RecordEnvrc(ctx, id, hashParts(data)); err != nil {
		return false, fmt.Errorf("record %s: %w", _envrcFile, err)
	}
	return written, nil
}
