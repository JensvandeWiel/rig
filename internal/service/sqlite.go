package service

import (
	"errors"
	"fmt"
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
