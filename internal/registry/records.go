package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/JensvandeWiel/rig/internal/core"
)

// Record returns a project or instance.
func (r *Registry) Record(ctx context.Context, id string) (core.Record, bool, error) {
	record := core.Record{ID: id, Ports: map[string]int{}, Secrets: map[string]string{}}
	var found bool
	err := r.read(ctx, func(db *sql.DB) error {
		err := db.QueryRowContext(ctx, "SELECT project, name, root, slug FROM records WHERE id = ?", id).
			Scan(&record.Project, &record.Name, &record.Root, &record.Slug)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		err = each(ctx, db, func(rows *sql.Rows) error {
			var name string
			var port int
			scanErr := rows.Scan(&name, &port)
			record.Ports[name] = port
			return scanErr
		}, "SELECT name, port FROM ports WHERE owner = ?", id)
		if err != nil {
			return err
		}
		return each(ctx, db, func(rows *sql.Rows) error {
			var name, value string
			scanErr := rows.Scan(&name, &value)
			record.Secrets[name] = value
			return scanErr
		}, "SELECT name, value FROM secrets WHERE owner = ?", id)
	})
	return record, found, err
}

// Instances returns the records of every instance, with their ports and no
// secrets, in the order of their checkouts.
func (r *Registry) Instances(ctx context.Context) ([]core.Record, error) {
	var out []core.Record
	err := r.read(ctx, func(db *sql.DB) error {
		return each(ctx, db, func(rows *sql.Rows) error {
			var record core.Record
			scanErr := rows.Scan(&record.ID, &record.Project, &record.Root, &record.Slug)
			out = append(out, record)
			return scanErr
		}, "SELECT id, project, root, slug FROM records WHERE project <> '' ORDER BY root")
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		record, _, readErr := r.Record(ctx, out[i].ID)
		if readErr != nil {
			return nil, readErr
		}
		out[i].Ports = record.Ports
	}
	return out, nil
}

// ProjectNames lists the names of all projects.
func (r *Registry) ProjectNames(ctx context.Context) ([]string, error) {
	var names []string
	err := r.read(ctx, func(db *sql.DB) error {
		return each(ctx, db, func(rows *sql.Rows) error {
			var name string
			err := rows.Scan(&name)
			names = append(names, name)
			return err
		}, "SELECT name FROM records WHERE project = ''")
	})
	return names, err
}

// UsedPorts lists the ports of all records.
func (r *Registry) UsedPorts(ctx context.Context) (map[int]bool, error) {
	ports := map[int]bool{}
	err := r.read(ctx, func(db *sql.DB) error {
		return each(ctx, db, func(rows *sql.Rows) error {
			var port int
			err := rows.Scan(&port)
			ports[port] = true
			return err
		}, "SELECT port FROM ports")
	})
	return ports, err
}

// Save stores all records or none. Ports and secrets a record has already are
// never changed.
func (r *Registry) Save(ctx context.Context, records ...core.Record) error {
	return r.write(ctx, func(db *sql.DB) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin: %w", err)
		}
		// After a commit this does nothing.
		defer func() { _ = tx.Rollback() }()
		for _, record := range records {
			if err = save(ctx, tx, record); err != nil {
				return fmt.Errorf("save %s: %w", record.ID, err)
			}
		}
		return tx.Commit()
	})
}

func save(ctx context.Context, tx *sql.Tx, record core.Record) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO records (id, project, name, root, slug) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET root = excluded.root`,
		record.ID, record.Project, record.Name, record.Root, record.Slug)
	if err != nil {
		return err
	}
	for name, port := range record.Ports {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO ports (port, owner, name) VALUES (?, ?, ?) ON CONFLICT (owner, name) DO NOTHING",
			port, record.ID, name)
		if err != nil {
			return err
		}
	}
	for name, value := range record.Secrets {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO secrets (owner, name, value) VALUES (?, ?, ?) ON CONFLICT (owner, name) DO NOTHING",
			record.ID, name, value)
		if err != nil {
			return err
		}
	}
	return nil
}

// Delete forgets records, with their ports and secrets.
func (r *Registry) Delete(ctx context.Context, ids ...string) error {
	return r.write(ctx, func(db *sql.DB) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin: %w", err)
		}
		// After a commit this does nothing.
		defer func() { _ = tx.Rollback() }()
		for _, id := range ids {
			for _, query := range []string{
				"DELETE FROM records WHERE id = ?",
				"DELETE FROM ports WHERE owner = ?",
				"DELETE FROM secrets WHERE owner = ?",
			} {
				if _, err = tx.ExecContext(ctx, query, id); err != nil {
					return fmt.Errorf("delete %s: %w", id, err)
				}
			}
		}
		return tx.Commit()
	})
}

// each calls scan for every row of a query.
func each(ctx context.Context, db *sql.DB, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err = scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
