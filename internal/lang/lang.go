// Package lang holds the runtimes: PHP, and JavaScript with Node and Bun.
package lang

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/JensvandeWiel/rig/internal/core"
)

// readJSON reads a project's JSON file into v. It reports whether it exists.
func readJSON(dir, name string, v any) (bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, err)
	}
	if err = json.Unmarshal(data, v); err != nil {
		return false, core.ConfigErrorf("%s is not valid JSON: %v", name, err)
	}
	return true, nil
}

// checkKeys rejects keys of a section that the runtime does not know.
func checkKeys(name string, section core.Section, known ...string) error {
	for key := range section {
		if !slices.Contains(known, key) {
			return core.ConfigErrorf("unknown key %q in [%s]", key, name)
		}
	}
	return nil
}

// option returns the string at key, which must be fallback, the default, or one
// of others.
func option(name string, section core.Section, key, fallback string, others ...string) (string, error) {
	value, ok := section[key]
	if !ok {
		return fallback, nil
	}
	allowed := append([]string{fallback}, others...)
	text, ok := value.(string)
	if !ok || !slices.Contains(allowed, text) {
		return "", core.ConfigErrorf("%s.%s must be one of %v", name, key, allowed)
	}
	return text, nil
}

// stringList returns the list of strings at key.
func stringList(name string, section core.Section, key string) ([]string, error) {
	switch value := section[key].(type) {
	case nil:
		return nil, nil
	case []string:
		return value, nil
	case []any:
		list := make([]string, 0, len(value))
		for _, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, core.ConfigErrorf("%s.%s must be a list of strings", name, key)
			}
			list = append(list, text)
		}
		return list, nil
	default:
		return nil, core.ConfigErrorf("%s.%s must be a list of strings", name, key)
	}
}
