package core

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// sharedDatabase refuses a worktree whose database extensions or settings are
// not those of the main checkout. They apply to a whole server, and the
// worktree uses the main checkout's.
func (a *App) sharedDatabase(ctx context.Context, p *Project) error {
	kind, ok := databaseServer(p.Config)
	if !ok {
		return nil
	}
	trees, err := a.deps.Repository.Trees(ctx, p.Checkout)
	if err != nil {
		return fmt.Errorf("list the worktrees: %w", err)
	}
	if len(trees) == 0 || trees[0].Root == p.Checkout.Root {
		return nil
	}
	main := trees[0].Root
	data, err := readCommitted(main, ConfigFile)
	// A main checkout without rig.toml has no server to protect.
	if err != nil || data == nil {
		return err
	}
	cfg, err := a.deps.Codec.DecodeConfig(data)
	if err != nil {
		return fmt.Errorf("read %s: %w", filepath.Join(main, ConfigFile), err)
	}
	// The version may differ: another major has a server of its own.
	mine, theirs := p.Config.Services[kind], cfg.Services[kind]
	var differs []string
	if !slices.Equal(set(mine.Extensions), set(theirs.Extensions)) {
		differs = append(differs, "extensions")
	}
	if !maps.EqualFunc(mine.Settings, theirs.Settings, reflect.DeepEqual) {
		differs = append(differs, "settings")
	}
	if len(differs) == 0 {
		return nil
	}
	return &Error{
		Code: CodeConfig,
		Message: "services." + kind.String() + " has other " + strings.Join(differs, " and ") +
			" than in the main checkout, whose database server this worktree shares",
		Next: "make " + ConfigFile + " match the one in " + main + ", or run this branch there",
	}
}

func set(values []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(values)))
}
