package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// _projectDirPerm is the mode of a directory in the project.
const _projectDirPerm = 0o755

// CreateSQLite creates the database file of a project without a database
// service, when it is not there, and reports whether the database is empty. It stays inside the checkout, whatever links
// the repository has.
func CreateSQLite(root string) (bool, error) {
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return false, fmt.Errorf("open the project: %w", err)
	}
	defer checkout.Close()
	name := filepath.Join("database", "database.sqlite")
	if err = checkout.MkdirAll(filepath.Dir(name), _projectDirPerm); err != nil {
		return false, fmt.Errorf("create the database directory: %w", err)
	}
	file, err := checkout.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, _filePerm)
	if errors.Is(err, fs.ErrExist) {
		info, statErr := checkout.Stat(name)
		if statErr != nil {
			return false, fmt.Errorf("look at %s: %w", name, statErr)
		}
		return info.Size() == 0, nil
	}
	if err != nil {
		return false, fmt.Errorf("create %s: %w", name, err)
	}
	if err = file.Close(); err != nil {
		return false, fmt.Errorf("create %s: %w", name, err)
	}
	return true, nil
}

// BackupSQLite copies the database file of a project without a database service
// into a new file, and reports false when there is nothing to copy. It reads
// inside the checkout only, whatever links the repository has.
func BackupSQLite(root, file string) (bool, error) {
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return false, fmt.Errorf("open the project: %w", err)
	}
	defer checkout.Close()
	name := filepath.Join("database", "database.sqlite")
	var made bool
	// With what SQLite has not yet written into the file itself.
	for _, suffix := range []string{"", "-wal", "-journal"} {
		copied, copyErr := copyOut(checkout, name+suffix, file+suffix)
		if copyErr != nil {
			return false, copyErr
		}
		made = made || suffix == "" && copied
	}
	return made, nil
}

// copyOut copies a file of the checkout, when it is there and not empty.
func copyOut(checkout *os.Root, name, to string) (bool, error) {
	from, err := checkout.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open %s: %w", name, err)
	}
	defer from.Close()
	info, err := from.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false, err
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, _filePerm)
	if err != nil {
		return false, fmt.Errorf("make %s: %w", to, err)
	}
	_, copyErr := io.Copy(out, from)
	if err = errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
		return false, fmt.Errorf("copy %s: %w", name, err)
	}
	return true, nil
}
