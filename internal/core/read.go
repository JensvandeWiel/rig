package core

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// _maxProjectFile is far more than any file of a project that rig reads needs.
const _maxProjectFile = 4 << 20

// ReadProjectFile reads a file of a checkout, which nobody has approved yet: it
// takes only a file, and not a huge one. It returns nil, without an error, for
// one that does not exist.
func ReadProjectFile(path string) ([]byte, error) {
	// Without blocking: opening a pipe would wait for someone to write.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, ConfigErrorf("%s is not a file", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, _maxProjectFile+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > _maxProjectFile {
		return nil, ConfigErrorf("%s is too large to be read", path)
	}
	return data, nil
}
