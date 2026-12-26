// Package service runs the servers of a project: PostgreSQL, Valkey and the
// SQLite file.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_host     = "127.0.0.1"
	_dirPerm  = 0o700
	_filePerm = 0o600
	// _portSetting is what both servers call the port they listen on.
	_portSetting = "port"
	// _poll is how often a starting server is asked whether it answers.
	_poll = 50 * time.Millisecond
)

// Runner runs a command and returns what it prints.
type Runner interface {
	Output(ctx context.Context, dir, name string, args ...string) ([]byte, error)
	// Run runs a command with an environment of its own.
	Run(ctx context.Context, dir string, args, env []string, stdout, stderr io.Writer) error
}

// binary finds a tool of the toolchain. The machine's own never counts.
func binary(toolchain core.Environment, name string) (string, error) {
	for _, dir := range toolchain.Path {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", fmt.Errorf("the toolchain has no %s", name)
}

// serverEnv is the whole environment of a server: nothing of the shell that
// happened to start it.
func serverEnv(toolchain core.Environment) []string {
	// PostgreSQL refuses to start on macOS without a locale.
	return []string{"PATH=" + strings.Join(toolchain.Path, string(os.PathListSeparator)), "LC_ALL=C"}
}

// port returns the port the instance has for a kind of service.
func port(instance core.Instance, kind core.ServiceKind) (string, error) {
	n := instance.Ports[kind.String()]
	if n == 0 {
		return "", fmt.Errorf("the instance has no port for %s", kind)
	}
	return strconv.Itoa(n), nil
}

// secret returns a password the instance has to have.
func secret(instance core.Instance, name string) (string, error) {
	value := instance.Secrets[name]
	if value == "" {
		return "", fmt.Errorf("the instance has no password for %s", name)
	}
	return value, nil
}

// setting is one line of a server's configuration.
type setting struct {
	name, value string
}

// settings checks the settings of rig.toml and returns them in a fixed order.
// Each is one line of the configuration, so neither side may add another.
func settings(
	kind core.ServiceKind, values map[string]any, valid func(string) bool, protected func(string) bool,
) ([]setting, error) {
	var out []setting
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !valid(name) {
			return nil, core.ConfigErrorf("services.%s.settings: %q is not a setting", kind, name)
		}
		if protected(strings.ToLower(name)) {
			return nil, core.ConfigErrorf("services.%s.settings may not set %q, it belongs to rig", kind, name)
		}
		var text string
		switch value := values[name].(type) {
		case string:
			text = value
		case bool:
			text = "no"
			if value {
				text = "yes"
			}
		case int, int64, float64:
			text = fmt.Sprint(value)
		default:
			return nil, core.ConfigErrorf("services.%s.settings.%s must be a single value", kind, name)
		}
		if strings.ContainsFunc(text, unicode.IsControl) {
			return nil, core.ConfigErrorf("services.%s.settings.%s must be a single line", kind, name)
		}
		out = append(out, setting{name: name, value: text})
	}
	return out, nil
}

// until tries ready until it succeeds or ctx ends.
func until(ctx context.Context, what string, ready func(context.Context) error) error {
	ticker := time.NewTicker(_poll)
	defer ticker.Stop()
	for {
		err := ready(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not answer: %w", what, errors.Join(ctx.Err(), err))
		case <-ticker.C:
		}
	}
}

// writeConfig replaces a configuration file, which may hold a password.
func writeConfig(path string, content string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "config-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(content)
	if err = errors.Join(writeErr, tmp.Chmod(_filePerm), tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look at %s: %w", path, err)
	}
	return true, nil
}
