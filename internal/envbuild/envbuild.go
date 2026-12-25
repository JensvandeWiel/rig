// Package envbuild turns a toolchain environment into the environment of a
// process or of a shell.
package envbuild

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

const _path = "PATH"

// injected are the variables that go into the environment of a process.
func injected(resolved core.Resolved) map[string]string {
	out := map[string]string{}
	maps.Copy(out, resolved.Toolchain.Vars)
	if resolved.Mode == core.EnvProcess {
		for _, v := range resolved.Variables {
			out[v.Name] = v.Value
		}
	}
	return out
}

// Clean keeps of an environment what the daemon and what it runs need to find
// their files, tools and network, and to read the clock and the language. What
// is particular to the shell stays behind: its secrets, and TMPDIR too, as that
// of a "nix develop" shell is removed when the shell ends.
func Clean(environ []string) []string {
	keep := []string{
		"HOME", "USER", "LOGNAME", _path, "LANG", "LC_ALL", "XDG_STATE_HOME", "XDG_CACHE_HOME",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR", "NIX_PATH", "NIX_PROFILES",
		"LANGUAGE", "TZ",
		// What a machine behind a proxy or with its own authority needs.
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"NIX_SSL_CERT_FILE", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "CURL_CA_BUNDLE",
		"REQUESTS_CA_BUNDLE",
	}
	return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return !slices.Contains(keep, name) && !strings.HasPrefix(name, "LC_")
	})
}

// Merge returns base with the environment applied to it. Inherited managed
// variables are removed first: they may belong to another checkout.
func Merge(base []string, resolved core.Resolved) []string {
	values := map[string]string{}
	for _, entry := range base {
		name, value, _ := strings.Cut(entry, "=")
		if !core.MatchesManaged(resolved.Managed, name) {
			values[name] = value
		}
	}
	maps.Copy(values, injected(resolved))
	env := resolved.Toolchain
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

var _shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Export returns the lines a bash or zsh shell evaluates to get the
// environment. base is the shell's environment now.
func Export(base []string, resolved core.Resolved) string {
	var b strings.Builder
	values := injected(resolved)
	for _, entry := range slices.Sorted(slices.Values(base)) {
		name, _, _ := strings.Cut(entry, "=")
		if _, set := values[name]; !set && _shellName.MatchString(name) &&
			core.MatchesManaged(resolved.Managed, name) {
			b.WriteString("unset " + name + "\n")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		b.WriteString("export " + name + "=" + quote(values[name]) + "\n")
	}
	if resolved.Stamp != "" {
		// Only direnv has watch_file.
		b.WriteString("! command -v watch_file >/dev/null || watch_file " + quote(resolved.Stamp) + "\n")
	}
	env := resolved.Toolchain
	if len(env.Path) > 0 {
		b.WriteString("export " + _path + "=" + quote(strings.Join(env.Path, ":")) + `"${PATH:+:$PATH}"` + "\n")
	}
	return b.String()
}

// quote quotes a word for a POSIX shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
