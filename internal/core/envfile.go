package core

import (
	"slices"
	"strings"
)

const (
	_blockBegin = "# rig:begin"
	_blockEnd   = "# rig:end"
	_wasPrefix  = "# rig:was "
)

// WriteEnvBlock puts variables into the marked block of a .env file. Lines
// outside it that set the same names are commented out. Applying it again with
// the same variables changes nothing.
func WriteEnvBlock(content string, variables []EnvVar) string {
	lines := splitLines(RestoreEnvFile(content))
	for i, line := range lines {
		name, _, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "export "), "=")
		defines := func(v EnvVar) bool { return v.Name == strings.TrimSpace(name) }
		if ok && slices.ContainsFunc(variables, defines) {
			lines[i] = _wasPrefix + line
		}
	}
	lines = append(lines, _blockBegin)
	for _, v := range variables {
		lines = append(lines, v.Name+"="+dotenvQuote(v.Value))
	}
	lines = append(lines, _blockEnd)
	return strings.Join(lines, "\n") + "\n"
}

// RestoreEnvFile removes the block and brings back the commented lines.
func RestoreEnvFile(content string) string {
	var out []string
	inside := false
	for _, line := range splitLines(content) {
		switch {
		case line == _blockBegin:
			inside = true
		case line == _blockEnd:
			inside = false
		case !inside:
			out = append(out, strings.TrimPrefix(line, _wasPrefix))
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// dotenvQuote quotes a value so that it is taken as written.
func dotenvQuote(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`, "\r", `\r`).Replace(value)
	return `"` + escaped + `"`
}
