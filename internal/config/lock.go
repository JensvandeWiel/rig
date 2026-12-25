package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/JensvandeWiel/rig/internal/core"
)

// DecodeLock parses rig.lock.
func (Codec) DecodeLock(data []byte) (core.Lock, error) {
	var lock core.Lock
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&lock); err != nil {
		return core.Lock{}, core.ConfigErrorf("rig.lock is damaged: %v", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return core.Lock{}, core.ConfigErrorf("rig.lock is damaged: there is more after it")
	}
	if lock.Version != core.LockVersion {
		return core.Lock{}, core.ConfigErrorf(
			"rig.lock has format %d, this rig reads %d",
			lock.Version,
			core.LockVersion,
		)
	}
	return lock, nil
}

// EncodeLock writes rig.lock. Keys are sorted, so equal locks are equal files.
func (Codec) EncodeLock(lock core.Lock) ([]byte, error) {
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode the lock: %w", err)
	}
	return append(data, '\n'), nil
}
