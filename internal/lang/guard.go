package lang

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_guardDirPerm  = 0o700
	_guardFilePerm = 0o600

	_scanDir     = "PHP_INI_SCAN_DIR"
	_markerBytes = 16

	// _xdebugSO is where the toolchain has Xdebug, beside its php.ini.
	_xdebugSO = "rig-xdebug.so"
)

//go:embed guard.php
var _guardScript []byte

var _ core.Guarder = PHP{}

// guardRules is what tells a test run apart. guard.php reads it.
type guardRules struct {
	Scripts     []string            `json:"scripts"`
	Commands    map[string][]string `json:"commands"`
	Refused     map[string][]string `json:"refused"`
	ConfigFiles []string            `json:"configFiles"`
	Unforced    []string            `json:"unforced"`
	Refusal     string              `json:"refusal"`
}

// guardRecord is what guard.php knows of one checkout. It has passwords.
type guardRecord struct {
	Root string `json:"root"`
	// Marker is also in the checkout's git directory. Another checkout at the
	// same path does not have it.
	Marker string `json:"marker"`
	// Inode is that of the file with the marker, which a copy does not share.
	Inode       uint64            `json:"inode"`
	Off         bool              `json:"off"`
	Provisioned bool              `json:"provisioned"`
	Managed     []string          `json:"managed"`
	Env         map[string]string `json:"env"`
	TestEnv     map[string]string `json:"testEnv"`
	NoCache     map[string]string `json:"noCache"`
	Tests       guardRules        `json:"tests"`
}

// Guard implements [core.Guarder]: it writes guard.php, an ini file that loads
// it before every program, and the record of the checkout.
func (p PHP) Guard(_ context.Context, request core.GuardRequest) (map[string]string, error) {
	if p.GuardDir == "" {
		return map[string]string{}, nil
	}
	scan, err := wrapperINIDir(request.Toolchain.Path)
	if err != nil {
		return nil, err
	}
	// ":" separates the directories PHP scans, and the path is quoted in an ini.
	if strings.ContainsAny(p.GuardDir, ":\"\n") {
		return nil, core.ConfigErrorf("the state directory %q may not have a colon or a quote", p.GuardDir)
	}
	if err = p.writeGuard(request); err != nil {
		return nil, err
	}
	local, err := p.localINI(request, filepath.Join(scan, _xdebugSO))
	if err != nil {
		return nil, err
	}
	// The wrapper only sets its directory when none is set, so it is listed
	// here, or every extension would be lost.
	if request.Mode != core.EnvOff {
		scan += ":" + filepath.Join(p.GuardDir, "ini")
	}
	// Always listed, so that a shell that is open already sees a later change.
	scan += ":" + local
	return map[string]string{
		_scanDir:      scan,
		"RIG_ROOT":    realPath(request.Root),
		"RIG_MANAGED": strings.Join(request.Managed, ","),
	}, nil
}

// localINI writes or removes what rig.local.toml asks of this checkout's PHP,
// and returns the directory it is in.
func (p PHP) localINI(request core.GuardRequest, xdebug string) (string, error) {
	dir := filepath.Join(p.GuardDir, "local", checkoutName(realPath(request.Root)))
	ini := filepath.Join(dir, "xdebug.ini")
	if on, ok := request.Local[_php][_xdebug].(bool); !ok || !on {
		if err := os.Remove(ini); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("turn Xdebug off: %w", err)
		}
		return dir, nil
	}
	if _, err := os.Stat(xdebug); err != nil {
		return "", fmt.Errorf("the toolchain has no Xdebug: %w", err)
	}
	return dir, writeGuardFile(ini, []byte("zend_extension=\""+xdebug+"\"\n"+
		"xdebug.mode=debug,develop\nxdebug.start_with_request=yes\n"))
}

// checkoutName names the files of one checkout.
func checkoutName(root string) string {
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:])
}

func (p PHP) writeGuard(request core.GuardRequest) error {
	root := realPath(request.Root)
	name := checkoutName(root)
	tests := request.Tests
	rules := guardRules{
		Scripts:     tests.Scripts,
		Commands:    tests.Commands,
		Refused:     tests.Refused,
		ConfigFiles: tests.ConfigFiles,
		Unforced:    tests.Unforced,
		Refusal:     tests.Refusal,
	}
	marker, err := checkoutMarker(request.GitDir)
	if err != nil {
		return err
	}
	inode, err := fileInode(filepath.Join(request.GitDir, "rig", "guard-id"))
	if err != nil {
		return err
	}
	record := guardRecord{
		Inode:       inode,
		Root:        root,
		Marker:      marker,
		Off:         request.Mode == core.EnvOff,
		Provisioned: request.Provisioned,
		Managed:     request.Managed,
		Env:         envMap(request.Variables),
		TestEnv:     envMap(tests.Env),
		NoCache:     map[string]string{},
		Tests:       rules,
	}
	for _, variable := range tests.NoCache {
		record.NoCache[variable] = filepath.Join(p.GuardDir, "nocache", name+"-"+variable+".php")
	}
	recordData, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode the guard's record: %w", err)
	}
	// For a checkout that has no record yet, whether to refuse does not matter.
	rules.Refusal = ""
	rulesData, err := json.Marshal(rules)
	if err != nil {
		return fmt.Errorf("encode the guard's rules: %w", err)
	}
	script := filepath.Join(p.GuardDir, "guard.php")
	files := map[string][]byte{
		script: _guardScript,
		filepath.Join(p.GuardDir, "ini", "zz-rig.ini"):       []byte("auto_prepend_file=\"" + script + "\"\n"),
		filepath.Join(p.GuardDir, "rules.json"):              rulesData,
		filepath.Join(p.GuardDir, "checkouts", name+".json"): recordData,
	}
	for path, data := range files {
		if err = writeGuardFile(path, data); err != nil {
			return err
		}
	}
	return nil
}

func fileInode(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("look at %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("%s has no inode", path)
	}
	return stat.Ino, nil
}

// checkoutMarker returns the checkout's own token, making it first when needed.
func checkoutMarker(gitDir string) (string, error) {
	if gitDir == "" {
		return "", errors.New("the checkout has no git directory")
	}
	path := filepath.Join(gitDir, "rig", "guard-id")
	data, err := os.ReadFile(path)
	if err == nil {
		return strings.TrimSpace(string(data)), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if err = os.MkdirAll(filepath.Dir(path), _guardDirPerm); err != nil {
		return "", fmt.Errorf("mark the checkout: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return "", fmt.Errorf("mark the checkout: %w", err)
	}
	defer os.Remove(tmp.Name())
	raw := make([]byte, _markerBytes)
	// Read never fails, see the documentation of crypto/rand.
	_, _ = rand.Read(raw)
	_, writeErr := tmp.WriteString(hex.EncodeToString(raw) + "\n")
	if err = errors.Join(writeErr, tmp.Close()); err != nil {
		return "", fmt.Errorf("mark the checkout: %w", err)
	}
	// Linked into place, so that of two rigs both read the winner's.
	if err = os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("mark the checkout: %w", err)
	}
	return checkoutMarker(gitDir)
}

func envMap(variables []core.EnvVar) map[string]string {
	out := map[string]string{}
	for _, v := range variables {
		out[v.Name] = v.Value
	}
	return out
}

// wrapperINIDir returns the directory that the PHP on path reads its ini files
// from, the one with its extensions. That is how nixpkgs lays it out.
func wrapperINIDir(path []string) (string, error) {
	for _, dir := range path {
		if _, err := os.Stat(filepath.Join(dir, _php)); err != nil {
			continue
		}
		lib := filepath.Join(filepath.Dir(dir), "lib")
		if _, err := os.Stat(filepath.Join(lib, "php.ini")); err == nil {
			return lib, nil
		}
	}
	return "", errors.New("the toolchain has no PHP with a php.ini beside it")
}

// realPath is the path as PHP's realpath gives it.
func realPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return resolved
}

// writeGuardFile replaces a file in one step, so that a PHP that starts now
// reads the old or the new one. An unchanged file is left alone.
func writeGuardFile(path string, data []byte) error {
	old, err := os.ReadFile(path)
	if err == nil && bytes.Equal(old, data) {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err = os.MkdirAll(filepath.Dir(path), _guardDirPerm); err != nil {
		return fmt.Errorf("create the guard's directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	err = errors.Join(writeErr, tmp.Chmod(_guardFilePerm), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
