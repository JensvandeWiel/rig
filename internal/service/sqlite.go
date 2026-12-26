package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// sqliteFiles are the suffixes of a database and what SQLite has not yet
// written into it.
func sqliteFiles() []string { return []string{"", "-wal", "-journal"} }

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
	for _, suffix := range sqliteFiles() {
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

// RestoreSQLite puts a backup in place of the database file of a checkout, or
// removes the database without one. It writes inside the checkout only.
func RestoreSQLite(root, file string) error {
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open the project: %w", err)
	}
	defer checkout.Close()
	name := filepath.Join("database", "database.sqlite")
	// Read first: without the backup, what is there stays.
	if file != "" {
		if _, err = os.Stat(file); err != nil {
			return fmt.Errorf("look at the backup: %w", err)
		}
	}
	for _, suffix := range append([]string{"-shm"}, sqliteFiles()...) {
		if err = checkout.Remove(name + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", name+suffix, err)
		}
	}
	if file == "" {
		return nil
	}
	if err = checkout.MkdirAll(filepath.Dir(name), _projectDirPerm); err != nil {
		return fmt.Errorf("create the database directory: %w", err)
	}
	for _, suffix := range sqliteFiles() {
		if err = copyIn(checkout, file+suffix, name+suffix); err != nil {
			return err
		}
	}
	return nil
}

// copyIn copies a file into a new one of the checkout, when it is there.
func copyIn(checkout *os.Root, from, name string) error {
	source, err := os.Open(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", from, err)
	}
	defer source.Close()
	out, err := checkout.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, _filePerm)
	if err != nil {
		return fmt.Errorf("make %s: %w", name, err)
	}
	_, copyErr := io.Copy(out, source)
	if err = errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
		return fmt.Errorf("copy %s: %w", from, err)
	}
	return nil
}
