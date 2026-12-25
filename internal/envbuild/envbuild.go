// Package envbuild turns a toolchain environment into the environment of a
// process or of a shell.
package envbuild

import (
	"maps"
	"slices"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

const _path = "PATH"

// Merge returns base with env applied to it.
func Merge(base []string, env core.Environment) []string {
	values := map[string]string{}
	for _, entry := range base {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	maps.Copy(values, env.Vars)
	if len(env.Path) > 0 {
		path := strings.Join(env.Path, ":")
		if values[_path] != "" {
			path += ":" + values[_path]
		}
		values[_path] = path
	}
	out := make([]string, 0, len(values))
	for _, name := range slices.Sorted(maps.Keys(values)) {
		out = append(out, name+"="+values[name])
	}
	return out
}

// Export returns the lines a bash or zsh shell evaluates to get env.
func Export(env core.Environment) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(env.Vars)) {
		b.WriteString("export " + name + "=" + quote(env.Vars[name]) + "\n")
	}
	if len(env.Path) > 0 {
		b.WriteString("export " + _path + "=" + quote(strings.Join(env.Path, ":")) + `"${PATH:+:$PATH}"` + "\n")
	}
	return b.String()
}

// quote quotes a word for a POSIX shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
