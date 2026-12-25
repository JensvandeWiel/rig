package registry

import (
	"context"
	"database/sql"

	"github.com/JensvandeWiel/rig/internal/core"
)

// SaveProcess remembers a started process group.
func (r *Registry) SaveProcess(ctx context.Context, record core.ProcessRecord) error {
	return r.write(ctx, func(db *sql.DB) error {
		_, err := db.ExecContext(ctx,
			`INSERT OR REPLACE INTO processes (instance, name, pgid, boot, start, session)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			record.Key.Instance, record.Key.Name, record.PGID, record.Identity.Boot, record.Identity.Start,
			record.Identity.Session)
		return err
	})
}

// DeleteProcess forgets a process group.
func (r *Registry) DeleteProcess(ctx context.Context, key core.ProcessKey) error {
	return r.write(ctx, func(db *sql.DB) error {
		_, err := db.ExecContext(ctx,
			"DELETE FROM processes WHERE instance = ? AND name = ?", key.Instance, key.Name)
		return err
	})
}

// ProcessRecords lists the remembered process groups.
func (r *Registry) ProcessRecords(ctx context.Context) ([]core.ProcessRecord, error) {
	var out []core.ProcessRecord
	err := r.read(ctx, func(db *sql.DB) error {
		return each(ctx, db, func(rows *sql.Rows) error {
			var p core.ProcessRecord
			scanErr := rows.Scan(&p.Key.Instance, &p.Key.Name, &p.PGID, &p.Identity.Boot, &p.Identity.Start,
				&p.Identity.Session)
			out = append(out, p)
			return scanErr
		}, "SELECT instance, name, pgid, boot, start, session FROM processes ORDER BY instance, name")
	})
	return out, err
}
