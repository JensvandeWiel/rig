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

// RestoreEnvFile removes the block and brings back the commented lines. A
// marker without its other half is left alone, with what follows it.
func RestoreEnvFile(content string) string {
	lines := splitLines(content)
	out := make([]string, 0, len(lines))
	// begin is the line of a marker that is waiting for its end, or -1.
	begin := -1
	for i, line := range lines {
		switch marker := strings.TrimSuffix(line, "\r"); {
		case marker == _blockBegin:
			if begin >= 0 {
				out = appendRestored(out, lines[begin:i])
			}
			begin = i
		case marker == _blockEnd && begin >= 0:
			begin = -1
		case begin < 0:
			out = appendRestored(out, []string{line})
		}
	}
	if begin >= 0 {
		out = appendRestored(out, lines[begin:])
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// emptyEnvBlock removes the variables of the block and keeps its markers, so
// that what was agreed to stays commented out until the block is written again.
func emptyEnvBlock(content string) string {
	lines := splitLines(content)
	out := make([]string, 0, len(lines))
	inside := false
	for _, line := range lines {
		switch strings.TrimSuffix(line, "\r") {
		case _blockBegin:
			inside = true
		case _blockEnd:
			inside = false
		default:
			if inside {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n") + "\n"
}

// appendRestored adds lines, with those that rig commented out brought back.
func appendRestored(out, lines []string) []string {
	for _, line := range lines {
		out = append(out, strings.TrimPrefix(line, _wasPrefix))
	}
	return out
}

// dotenvQuote quotes a value so that it is taken as written.
func dotenvQuote(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`, "\r", `\r`).Replace(value)
	return `"` + escaped + `"`
}
