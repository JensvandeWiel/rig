// Package registry stores rig's state in SQLite.
package registry

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // Registers the pure Go "sqlite" driver.

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Registry = (*Registry)(nil)

//go:embed migrations/*.sql
var _migrations embed.FS

const (
	_dirPerm  = 0o700
	_filePerm = 0o600
)

// Registry implements [core.Registry]. It opens the database for each call, so
// there is nothing to close. Reading never creates the database, and changes it
// only to bring an older one up to date.
type Registry struct {
	path string
}

// New returns a registry stored at path.
func New(path string) *Registry { return &Registry{path: path} }

// Approved reports whether the hash was approved for the project.
func (r *Registry) Approved(ctx context.Context, projectID, hash string) (bool, error) {
	var found bool
	err := r.read(ctx, func(db *sql.DB) error {
		return db.QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM approvals WHERE project_id = ? AND hash = ?)", projectID, hash,
		).Scan(&found)
	})
	return found, err
}

// Latest returns the newest approval of a project.
func (r *Registry) Latest(ctx context.Context, projectID string) (core.Approval, bool, error) {
	approval := core.Approval{ProjectID: projectID}
	var found bool
	err := r.read(ctx, func(db *sql.DB) error {
		var at int64
		err := db.QueryRowContext(ctx,
			`SELECT hash, config, lock, approved_at FROM approvals WHERE project_id = ?
			 ORDER BY approved_at DESC LIMIT 1`, projectID,
		).Scan(&approval.Hash, &approval.Config, &approval.Lock, &at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		approval.At, found = time.Unix(0, at).UTC(), err == nil
		return err
	})
	return approval, found, err
}

// Approvals returns every approval of a project.
func (r *Registry) Approvals(ctx context.Context, projectID string) ([]core.Approval, error) {
	var out []core.Approval
	err := r.read(ctx, func(db *sql.DB) error {
		return each(ctx, db, func(rows *sql.Rows) error {
			approval := core.Approval{ProjectID: projectID}
			var at int64
			scanErr := rows.Scan(&approval.Hash, &approval.Config, &approval.Lock, &at)
			approval.At = time.Unix(0, at).UTC()
			out = append(out, approval)
			return scanErr
		}, "SELECT hash, config, lock, approved_at FROM approvals WHERE project_id = ?", projectID)
	})
	return out, err
}

// Approve stores an approval. Approving again makes it the latest.
func (r *Registry) Approve(ctx context.Context, approval core.Approval) error {
	return r.write(ctx, func(db *sql.DB) error {
		_, err := db.ExecContext(ctx,
			`INSERT INTO approvals (project_id, hash, config, lock, approved_at) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT (project_id, hash) DO UPDATE SET approved_at = excluded.approved_at`,
			approval.ProjectID, approval.Hash, approval.Config, approval.Lock, approval.At.UnixNano())
		return err
	})
}

// RecordEnvrc remembers an .envrc that rig wrote.
func (r *Registry) RecordEnvrc(ctx context.Context, projectID, hash string) error {
	return r.write(ctx, func(db *sql.DB) error {
		_, err := db.ExecContext(ctx,
			"INSERT OR IGNORE INTO envrc (project_id, hash) VALUES (?, ?)", projectID, hash)
		return err
	})
}

// read runs query on a read-only database. Without a database it does nothing.
// A database of an older rig, which may lack a table, is upgraded first.
func (r *Registry) read(ctx context.Context, query func(*sql.DB) error) error {
	if _, err := os.Stat(r.path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	current := false
	err := r.with(ctx, "ro", func(db *sql.DB) error {
		pending, err := pendingMigrations(ctx, db)
		if err != nil || len(pending) > 0 {
			return err
		}
		current = true
		return query(db)
	})
	if err != nil || current {
		return err
	}
	if err = r.write(ctx, func(*sql.DB) error { return nil }); err != nil {
		return err
	}
	return r.with(ctx, "ro", query)
}

// Schema is the version of the database that this rig writes.
func Schema() int {
	// The pattern is valid, so this cannot fail.
	names, _ := fs.Glob(_migrations, "migrations/*.sql")
	return len(names)
}

// pendingMigrations returns the migrations the database does not have yet. The
// number of those it has is kept in its user_version.
func pendingMigrations(ctx context.Context, db interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
},
) ([]string, error) {
	names, err := fs.Glob(_migrations, "migrations/*.sql")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	var version int
	if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, fmt.Errorf("read the schema version: %w", err)
	}
	if version > len(names) {
		return nil, errors.New("the registry was written by a newer rig")
	}
	return names[version:], nil
}

func (r *Registry) write(ctx context.Context, change func(*sql.DB) error) error {
	if err := r.create(); err != nil {
		return err
	}
	return r.with(ctx, "rw", func(db *sql.DB) error {
		if err := migrate(ctx, db); err != nil {
			return err
		}
		return change(db)
	})
}

// create makes the database file with its final permissions.
func (r *Registry) create() error {
	if err := os.MkdirAll(filepath.Dir(r.path), _dirPerm); err != nil {
		return fmt.Errorf("create the state directory: %w", err)
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_RDONLY, _filePerm)
	if err != nil {
		return fmt.Errorf("create the registry: %w", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("create the registry: %w", err)
	}
	return nil
}

func (r *Registry) with(ctx context.Context, mode string, use func(*sql.DB) error) error {
	dsn := url.URL{
		Scheme: "file",
		Path:   r.path,
		RawQuery: url.Values{
			"mode":    {mode},
			"_pragma": {"busy_timeout(5000)"},
			"_txlock": {"immediate"},
		}.Encode(),
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return fmt.Errorf("open the registry: %w", err)
	}
	db.SetMaxOpenConns(1)
	err = db.PingContext(ctx)
	if err == nil {
		err = use(db)
	}
	if err = errors.Join(err, db.Close()); err != nil {
		return fmt.Errorf("use the registry %s: %w", r.path, err)
	}
	return nil
}

// migrate applies the numbered migrations the database does not have yet.
func migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the migration: %w", err)
	}
	// After a commit this does nothing.
	defer func() { _ = tx.Rollback() }()
	pending, err := pendingMigrations(ctx, tx)
	if err != nil || len(pending) == 0 {
		return err
	}
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read the schema version: %w", err)
	}
	for _, name := range pending {
		script, readErr := _migrations.ReadFile(name)
		if readErr != nil {
			return fmt.Errorf("read %s: %w", name, readErr)
		}
		if _, err = tx.ExecContext(ctx, string(script)); err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
	}
	// PRAGMA takes no parameters. The number is ours.
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+len(pending))); err != nil {
		return fmt.Errorf("store the schema version: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit the migration: %w", err)
	}
	return nil
}
