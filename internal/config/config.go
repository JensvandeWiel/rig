// Package config reads and writes rig.toml and rig.lock.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Codec = Codec{}

// Codec implements [core.Codec].
type Codec struct{}

type file struct {
	Schema    int                    `toml:"schema"`
	Name      string                 `toml:"name"`
	Framework string                 `toml:"framework"`
	Toolchain map[string]string      `toml:"toolchain"`
	Services  map[string]serviceFile `toml:"services"`
	Env       envFile                `toml:"env"`
	Test      testFile               `toml:"test"`
	Worktree  worktreeFile           `toml:"worktree"`
	Processes map[string]string      `toml:"processes"`
	Commands  map[string]string      `toml:"commands"`
	MCP       mcpFile                `toml:"mcp"`
}

type serviceFile struct {
	Version    string         `toml:"version"`
	Extensions []string       `toml:"extensions"`
	Settings   map[string]any `toml:"settings"`
}

type envFile struct {
	Mode string            `toml:"mode"`
	Vars map[string]string `toml:"vars"`
}

type testFile struct {
	Database string `toml:"database"`
}

type worktreeFile struct {
	Dir  string   `toml:"dir"`
	Copy []string `toml:"copy"`
}

type mcpFile struct {
	AllowExec bool `toml:"allow_exec"`
}

// fixedKeys are the top-level keys every project has. Any other table belongs
// to a runtime.
func fixedKeys() []string {
	return []string{
		"schema",
		"name",
		"framework",
		"toolchain",
		"services",
		"env",
		"test",
		"worktree",
		"processes",
		"commands",
		"mcp",
	}
}

// DecodeConfig parses rig.toml. Unknown keys are an error.
func (Codec) DecodeConfig(data []byte) (core.Config, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return core.Config{}, core.ConfigErrorf("%v", err)
	}
	sections := map[string]core.Section{}
	for key, value := range raw {
		if slices.Contains(fixedKeys(), key) {
			continue
		}
		table, ok := value.(map[string]any)
		if !ok {
			return core.Config{}, core.ConfigErrorf("unknown key %q", key)
		}
		sections[key] = table
		delete(raw, key)
	}
	parsed, err := decodeStrict(raw)
	if err != nil {
		return core.Config{}, err
	}
	cfg := core.Config{
		Schema:    parsed.Schema,
		Name:      parsed.Name,
		Framework: parsed.Framework,
		Toolchain: parsed.Toolchain,
		Services:  make(map[core.ServiceKind]core.Service),
		Sections:  sections,
		Env:       core.Env{Mode: core.EnvMode(parsed.Env.Mode), Vars: parsed.Env.Vars},
		Test:      core.TestDatabase(parsed.Test.Database),
		Worktree:  core.Worktree{Dir: parsed.Worktree.Dir, Copy: parsed.Worktree.Copy},
		Processes: parsed.Processes,
		Commands:  parsed.Commands,
		AllowExec: parsed.MCP.AllowExec,
	}
	for name, service := range parsed.Services {
		kind, ok := core.ParseServiceKind(name)
		if !ok {
			return core.Config{}, core.ConfigErrorf("unknown service %q", name)
		}
		cfg.Services[kind] = core.Service{
			Version:    service.Version,
			Extensions: service.Extensions,
			Settings:   service.Settings,
		}
	}
	return cfg, nil
}

// DecodeLocal parses rig.local.toml. Whether a section is allowed is for the
// caller to check.
func (Codec) DecodeLocal(data []byte) (map[string]core.Section, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, core.ConfigErrorf("%v", err)
	}
	local := map[string]core.Section{}
	for name, value := range raw {
		table, ok := value.(map[string]any)
		if !ok {
			return nil, core.ConfigErrorf("unknown key %q", name)
		}
		local[name] = table
	}
	return local, nil
}

// SetLocal changes single lines of rig.local.toml, which the user writes by
// hand. A file written in a way it cannot change like that is refused.
func (c Codec) SetLocal(data []byte, section string, values core.Section) ([]byte, error) {
	want, err := c.DecodeLocal(data)
	if err != nil {
		return nil, err
	}
	if want[section] == nil {
		want[section] = core.Section{}
	}
	text := string(data)
	for _, key := range slices.Sorted(maps.Keys(values)) {
		want[section][key] = values[key]
		w := &writer{}
		w.pair(key, values[key])
		if w.err != nil {
			return nil, w.err
		}
		text = setLine(text, section, key, strings.TrimSuffix(w.buf.String(), "\n"))
	}
	got, err := c.DecodeLocal([]byte(text))
	if err != nil || !reflect.DeepEqual(got, want) {
		return nil, core.ConfigErrorf("cannot change [%s] as it is written, edit it by hand", section)
	}
	return []byte(text), nil
}

// setLine puts pair, "key = value", in a table: over the line that sets the
// key, keeping its comment, or else right under the table's header.
func setLine(text, section, key, pair string) string {
	header := regexp.MustCompile(`^\s*\[\s*` + regexp.QuoteMeta(section) + `\s*\]\s*(#.*)?$`)
	assignment := regexp.MustCompile(`^(\s*)` + regexp.QuoteMeta(key) + `\s*=[^#]*?(\s*#.*)?$`)
	lines := strings.Split(text, "\n")
	at := -1
	for i, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case header.MatchString(line):
			at = i
		case at < 0:
		case strings.HasPrefix(strings.TrimSpace(line), "["):
			return strings.Join(slices.Insert(lines, at+1, pair), "\n")
		default:
			if found := assignment.FindStringSubmatch(line); found != nil {
				lines[i] = found[1] + pair + found[2]
				return strings.Join(lines, "\n")
			}
		}
	}
	if at >= 0 {
		return strings.Join(slices.Insert(lines, at+1, pair), "\n")
	}
	if text != "" {
		text = strings.TrimRight(text, "\n") + "\n\n"
	}
	return text + "[" + section + "]\n" + pair + "\n"
}

// decodeStrict decodes the fixed part of rig.toml, over its defaults.
func decodeStrict(raw map[string]any) (file, error) {
	again, err := toml.Marshal(raw)
	if err != nil {
		return file{}, fmt.Errorf("encode the fixed keys: %w", err)
	}
	parsed := file{
		Env:      envFile{Mode: string(core.EnvProcess)},
		Test:     testFile{Database: string(core.TestService)},
		Worktree: worktreeFile{Dir: "../{project}-{slug}", Copy: []string{".env"}},
	}
	decoder := toml.NewDecoder(bytes.NewReader(again)).DisallowUnknownFields()
	if err = decoder.Decode(&parsed); err != nil {
		if unknown, ok := errors.AsType[*toml.StrictMissingError](err); ok && len(unknown.Errors) > 0 {
			return file{}, core.ConfigErrorf("unknown key %q", unknown.Errors[0].Key())
		}
		return file{}, core.ConfigErrorf("%v", err)
	}
	return parsed, nil
}

// EncodeConfig writes rig.toml in the order of the documentation.
func (Codec) EncodeConfig(cfg core.Config) ([]byte, error) {
	w := &writer{}
	w.pair("schema", cfg.Schema)
	w.pair("name", cfg.Name)
	w.pair("framework", cfg.Framework)
	writeMap(w, "toolchain", cfg.Toolchain)
	for _, kind := range core.ServiceKinds() {
		service, ok := cfg.Services[kind]
		if !ok {
			continue
		}
		name := "services." + kind.String()
		w.table(name)
		if service.Version != "" {
			w.pair("version", service.Version)
		}
		if len(service.Extensions) > 0 {
			w.pair("extensions", service.Extensions)
		}
		writeMap(w, name+".settings", service.Settings)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Sections)) {
		writeSection(w, name, cfg.Sections[name])
	}
	w.table("env")
	w.pair("mode", string(cfg.Env.Mode))
	writeMap(w, "env.vars", cfg.Env.Vars)
	w.table("test")
	w.pair("database", string(cfg.Test))
	w.table("worktree")
	w.pair("dir", cfg.Worktree.Dir)
	w.pair("copy", cfg.Worktree.Copy)
	writeMap(w, "processes", cfg.Processes)
	writeMap(w, "commands", cfg.Commands)
	w.table("mcp")
	w.pair("allow_exec", cfg.AllowExec)
	if w.err != nil {
		return nil, w.err
	}
	return w.buf.Bytes(), nil
}

type writer struct {
	buf bytes.Buffer
	err error
}

func (w *writer) table(name string) { fmt.Fprintf(&w.buf, "\n[%s]\n", name) }

// pair writes one line. JSON strings, numbers, booleans and arrays are also
// valid TOML.
func (w *writer) pair(key string, value any) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil && w.err == nil {
		w.err = fmt.Errorf("encode %s: %w", key, err)
	}
	fmt.Fprintf(&w.buf, "%s = %s\n", key, bytes.TrimSpace(encoded.Bytes()))
}

func writeMap[V any](w *writer, name string, values map[string]V) {
	if len(values) == 0 {
		return
	}
	w.table(name)
	for _, key := range slices.Sorted(maps.Keys(values)) {
		w.pair(key, values[key])
	}
}

// writeSection writes a runtime's table and, after it, its sub-tables.
func writeSection(w *writer, name string, section core.Section) {
	w.table(name)
	var tables []string
	for _, key := range slices.Sorted(maps.Keys(section)) {
		if _, ok := section[key].(map[string]any); ok {
			tables = append(tables, key)
			continue
		}
		w.pair(key, section[key])
	}
	for _, key := range tables {
		if table, ok := section[key].(map[string]any); ok {
			writeMap(w, name+"."+key, table)
		}
	}
}
