package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// _slugLength keeps a slug well within a label of a hostname.
const _slugLength = 40

// Slug names a worktree: the last part of its branch, or of its folder without
// one. When that is taken or reserved, the whole name, and then a short hash of
// the whole name and the folder.
func Slug(branch, root string, taken []string) string {
	source := branch
	if source == "" {
		source = filepath.Base(root)
	}
	// Hostnames of rig itself, and the suffix of test databases.
	reserved := []string{"test", "vite", "ws", "mail", "www"}
	for _, name := range []string{source[strings.LastIndex(source, "/")+1:], source} {
		slug := slugify(name)
		if slug != "" && len(slug) <= _slugLength && !slices.Contains(reserved, slug) &&
			!slices.Contains(taken, slug) {
			return slug
		}
	}
	sum := sha256.Sum256([]byte(source + "\x00" + root))
	short := hex.EncodeToString(sum[:])[:_hashLength]
	slug := slugify(source)
	slug = strings.TrimRight(slug[:min(len(slug), _slugLength-_hashLength-1)], "-")
	if slug == "" {
		return short
	}
	return slug + "-" + short
}

// slugify keeps lowercase letters and digits, with single hyphens between.
func slugify(name string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(name) {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			gap = b.Len() > 0
			continue
		}
		if gap {
			b.WriteByte('-')
			gap = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// slugFor picks the slug of the worktree p is in.
func (a *App) slugFor(ctx context.Context, p *Project, projectID, instanceID string) (string, error) {
	branch, err := a.deps.Repository.Branch(ctx, p.Checkout)
	if err != nil {
		return "", fmt.Errorf("read the branch: %w", err)
	}
	taken, err := a.slugs(ctx, projectID, instanceID)
	if err != nil {
		return "", err
	}
	return Slug(branch, p.Checkout.Root, taken), nil
}

// slugs lists those of the project's other worktrees. A record of one that was
// at the same path counts: it still has its databases.
func (a *App) slugs(ctx context.Context, projectID, instanceID string) ([]string, error) {
	records, err := a.deps.Registry.Instances(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the registry: %w", err)
	}
	var taken []string
	for _, record := range records {
		if record.Project == projectID && record.ID != instanceID {
			taken = append(taken, record.Slug)
		}
	}
	return taken, nil
}
