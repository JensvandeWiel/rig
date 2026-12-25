package core

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// LockVersion is the format version of rig.lock.
const LockVersion = 1

// Lock is the content of rig.lock.
type Lock struct {
	Version       int                     `json:"version"`
	MinRigVersion string                  `json:"minRigVersion"`
	SettingsHash  string                  `json:"settingsHash"`
	Providers     map[string]ProviderLock `json:"providers"`
}

// SettingsHash hashes the build-affecting settings. The order of tools and
// extensions does not matter.
func SettingsHash(tools []Tool) (string, error) {
	data, err := json.Marshal(sortedTools(tools))
	if err != nil {
		return "", fmt.Errorf("encode tools: %w", err)
	}
	return hashParts(data), nil
}

func sortedTools(tools []Tool) []Tool {
	out := slices.Clone(tools)
	for i := range out {
		out[i].Extensions = slices.Compact(slices.Sorted(slices.Values(out[i].Extensions)))
	}
	slices.SortFunc(out, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ApprovalHash covers the whole of rig.toml and rig.lock.
func ApprovalHash(config, lock []byte) string { return hashParts(config, lock) }

// hashParts hashes each part with its length, so that parts cannot run into
// each other.
func hashParts(parts ...[]byte) string {
	h := sha256.New()
	for _, part := range parts {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		h.Write(size[:])
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// newerThan reports whether version a is newer than b. Suffixes such as
// "-dev" are ignored.
func newerThan(a, b string) bool {
	return slices.Compare(versionNumbers(a), versionNumbers(b)) > 0
}

func versionNumbers(v string) []int {
	v, _, _ = strings.Cut(v, "-")
	fields := strings.Split(v, ".")
	numbers := make([]int, len(fields))
	for i, field := range fields {
		// A field that is not a number counts as zero.
		if n, err := strconv.Atoi(field); err == nil {
			numbers[i] = n
		}
	}
	return numbers
}
