package nix

import (
	"bytes"
	"crypto/sha256"
	_ "embed" // For the files of the generated flake.
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"text/template"

	"github.com/JensvandeWiel/rig/internal/core"
)

var (
	//go:embed toolchain.nix
	_toolchainNix []byte
	//go:embed flake.nix.tmpl
	_flakeTemplate string
)

var (
	_revPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	_namePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

const (
	_dirPerm  = 0o700
	_filePerm = 0o600
	// _flakeLockVersion is the format of flake.lock.
	_flakeLockVersion = 7
	_keyBytes         = 16
	_rootNode         = "root"
)

// generate returns the files of the flake for tools. Everything that ends up in
// Nix code is checked first, so that configuration can never inject any.
func generate(tools []core.Tool, nixpkgs core.Input) (map[string][]byte, error) {
	if nixpkgs.Type != "github" || !_namePattern.MatchString(nixpkgs.Owner) ||
		!_namePattern.MatchString(nixpkgs.Repo) || !_revPattern.MatchString(nixpkgs.Rev) {
		return nil, core.ConfigErrorf("the nixpkgs input in rig.lock is not a GitHub commit")
	}
	for _, tool := range tools {
		if err := check(tool); err != nil {
			return nil, err
		}
	}
	tmpl, err := template.New("flake.nix").Parse(_flakeTemplate)
	if err != nil {
		return nil, fmt.Errorf("parse the flake template: %w", err)
	}
	var flake bytes.Buffer
	if err = tmpl.Execute(&flake, nixpkgs); err != nil {
		return nil, fmt.Errorf("write flake.nix: %w", err)
	}
	toolsJSON, err := json.MarshalIndent(tools, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("write tools.json: %w", err)
	}
	lock, err := flakeLock(nixpkgs)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"flake.nix":     flake.Bytes(),
		"flake.lock":    lock,
		"tools.json":    toolsJSON,
		"toolchain.nix": _toolchainNix,
	}, nil
}

func check(tool core.Tool) error {
	if !_namePattern.MatchString(tool.Name) || (tool.Version != "" && !core.ValidVersion(tool.Version)) {
		return core.ConfigErrorf("%q %q is not a tool and a version", tool.Name, tool.Version)
	}
	for _, name := range tool.Extensions {
		if !core.ValidExtension(name) {
			return core.ConfigErrorf("%q is not an extension name", name)
		}
	}
	return nil
}

func flakeLock(nixpkgs core.Input) ([]byte, error) {
	original := map[string]any{"type": nixpkgs.Type, "owner": nixpkgs.Owner, "repo": nixpkgs.Repo, "rev": nixpkgs.Rev}
	data, err := json.MarshalIndent(map[string]any{
		"version": _flakeLockVersion,
		"root":    _rootNode,
		"nodes": map[string]any{
			_rootNode: map[string]any{"inputs": map[string]string{_nixpkgs: _nixpkgs}},
			_nixpkgs:  map[string]any{"original": original, "locked": nixpkgs},
		},
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("write flake.lock: %w", err)
	}
	return data, nil
}

// key names the content of a flake.
func key(files map[string][]byte) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(h, "%s %d\n", name, len(files[name]))
		h.Write(files[name])
	}
	return hex.EncodeToString(h.Sum(nil)[:_keyBytes])
}

// writeFlake writes files to their own directory under parent. Each file is
// renamed into place, so a reader never sees half of one.
func writeFlake(parent string, files map[string][]byte) (string, error) {
	dir := filepath.Join(parent, key(files))
	if err := os.MkdirAll(dir, _dirPerm); err != nil {
		return "", fmt.Errorf("create the flake directory: %w", err)
	}
	for name, data := range files {
		if err := writeAtomic(filepath.Join(dir, name), data); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func writeAtomic(path string, data []byte) error {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err == nil && bytes.Equal(existing, data) {
		return nil
	}
	// Temporary files live beside the flake directory: inside it, Nix would
	// copy them.
	tmp, err := os.CreateTemp(filepath.Dir(filepath.Dir(path)), "tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	err = errors.Join(writeErr, tmp.Chmod(_filePerm), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
