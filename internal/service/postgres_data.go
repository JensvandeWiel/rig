package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.DataKeeper = Postgres{}

// adminAddress is how rig connects to a database as the superuser.
func adminAddress(instance core.Instance, database string) (string, error) {
	number, err := port(instance, core.ServicePostgres)
	if err != nil {
		return "", err
	}
	password, err := secret(instance, _admin)
	if err != nil {
		return "", err
	}
	u := url.URL{
		Scheme: "postgres", User: url.UserPassword(_admin, password),
		Host: net.JoinHostPort(_host, number), Path: database, RawQuery: "sslmode=disable",
	}
	return u.String(), nil
}

// Backup implements [core.DataKeeper] with pg_dump's own format.
func (p Postgres) Backup(
	ctx context.Context, server core.ServiceInstance, instance core.Instance, file string,
) error {
	number, err := port(instance, core.ServicePostgres)
	if err != nil {
		return err
	}
	password, err := secret(instance, _admin)
	if err != nil {
		return err
	}
	dump, err := binary(server.Toolchain, "pg_dump")
	if err != nil {
		return err
	}
	// Made first, so that the dump is never readable by others.
	partial := file + ".new"
	if err = os.WriteFile(partial, nil, _filePerm); err != nil {
		return fmt.Errorf("make the backup file: %w", err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(partial)
	var output bytes.Buffer
	args := []string{
		dump, "--format=custom", "--file=" + partial, "--host=" + _host, "--port=" + number,
		"--username=" + _admin, "--no-password", "--dbname=" + instance.Database(),
	}
	env := append(serverEnv(server.Toolchain), "PGPASSWORD="+password, "PGGSSENCMODE=disable")
	if err = p.Runner.Run(ctx, server.Dir, args, env, &output, &output); err != nil {
		return fmt.Errorf("back up %s: %w: %s", instance.Database(), err, output.String())
	}
	if err = os.Rename(partial, file); err != nil {
		return fmt.Errorf("finish the backup: %w", err)
	}
	return nil
}

// Drop implements [core.DataKeeper]: the development database, the test
// database, and those parallel tests made of it.
func (Postgres) Drop(ctx context.Context, _ core.ServiceInstance, instance core.Instance) error {
	address, err := adminAddress(instance, _maintenance)
	if err != nil {
		return err
	}
	own := "^(" + regexp.QuoteMeta(instance.Database()) + "|" +
		regexp.QuoteMeta(instance.TestDatabase()) + "(_test_[0-9]+)?)$"
	return session(ctx, address, func(c *pgx.Conn) error {
		rows, failed := c.Query(ctx, "SELECT datname FROM pg_database WHERE datname ~ $1", own)
		if failed != nil {
			return fmt.Errorf("list the databases: %w", failed)
		}
		names, failed := pgx.CollectRows(rows, pgx.RowTo[string])
		if failed != nil {
			return fmt.Errorf("list the databases: %w", failed)
		}
		for _, name := range names {
			if dropErr := exec(ctx, c, "DROP DATABASE IF EXISTS "+identifier(name)+" WITH (FORCE)"); dropErr != nil {
				return dropErr
			}
		}
		return nil
	})
}

// _leaving is how long a session may take to end.
const _leaving = 5 * time.Second

// _nameLimit is the longest name PostgreSQL takes.
const _nameLimit = 63

// snapshotName is the database that holds a snapshot. No name of an instance
// has a dot.
func snapshotName(instance core.Instance, name string) string {
	full := core.DatabaseName(instance.Name, "") + "." + name
	if len(full) <= _nameLimit {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	return full[:_nameLimit-9] + "." + hex.EncodeToString(sum[:4])
}

// admin runs use as the superuser on the maintenance database.
func admin(ctx context.Context, instance core.Instance, use func(*pgx.Conn) error) error {
	address, err := adminAddress(instance, _maintenance)
	if err != nil {
		return err
	}
	return session(ctx, address, use)
}

func databaseExists(ctx context.Context, c *pgx.Conn, name string) (bool, error) {
	var found bool
	err := c.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look for %s: %w", name, err)
	}
	return found, nil
}

// copyDatabase makes target from source, file by file, which keeps both fast
// and, on macOS, without using disk until they differ.
func copyDatabase(ctx context.Context, c *pgx.Conn, source, target, owner string) error {
	if runtime.GOOS == "darwin" {
		// Servers older than 18 do not know it, and copy all the same.
		_, _ = c.Exec(ctx, "SET file_copy_method = clone")
	}
	err := exec(ctx, c, "CREATE DATABASE "+identifier(target)+" TEMPLATE "+identifier(source)+
		" STRATEGY file_copy OWNER "+identifier(owner))
	if failure, ok := errors.AsType[*pgconn.PgError](err); ok && failure.Code == _objectInUse {
		return inUse(source, failure.Detail)
	}
	return err
}

// Idle implements [core.DataKeeper]. The sessions of the processes rig just
// stopped need a moment to end.
func (Postgres) Idle(ctx context.Context, _ core.ServiceInstance, instance core.Instance) error {
	return admin(ctx, instance, func(c *pgx.Conn) error {
		var clients string
		waiting, cancel := context.WithTimeout(ctx, _leaving)
		defer cancel()
		err := until(waiting, "the database", func(context.Context) error {
			// Not with the context that ends the wait: it would close c.
			err := c.QueryRow(ctx, "SELECT coalesce(string_agg(DISTINCT "+
				"coalesce(nullif(application_name, ''), 'a client') || ' (pid ' || pid || ')', ', '), '') "+
				"FROM pg_stat_activity WHERE datname = $1 AND backend_type = 'client backend'",
				instance.Database()).Scan(&clients)
			if err == nil && clients != "" {
				err = errors.New(clients)
			}
			return err
		})
		if err != nil && clients != "" {
			return inUse(instance.Database(), clients)
		}
		return err
	})
}

// Seal implements [core.DataKeeper]. A connection limit does not hold for a
// superuser.
func (Postgres) Seal(ctx context.Context, _ core.ServiceInstance, instance core.Instance) error {
	return admin(ctx, instance, func(c *pgx.Conn) error {
		return exec(ctx, c, "ALTER DATABASE "+identifier(instance.Database())+" CONNECTION LIMIT 0")
	})
}

// Empty implements [core.DataKeeper]. Not by force: a client that came since
// Idle keeps the database.
func (Postgres) Empty(ctx context.Context, _ core.ServiceInstance, instance core.Instance) error {
	return admin(ctx, instance, func(c *pgx.Conn) error {
		err := exec(ctx, c, "DROP DATABASE IF EXISTS "+identifier(instance.Database()))
		if failure, ok := errors.AsType[*pgconn.PgError](err); ok && failure.Code == _objectInUse {
			return inUse(instance.Database(), failure.Detail)
		}
		return err
	})
}

func inUse(database, detail string) error {
	return &core.Error{
		Code:    core.CodeUsage,
		Message: "another program is connected to " + database + ": " + detail,
		Next:    "close it, such as a database client or tinker, and try again",
	}
}

// Has implements [core.DataKeeper].
func (Postgres) Has(ctx context.Context, _ core.ServiceInstance, instance core.Instance) (bool, error) {
	var found bool
	// The server may have only just started.
	err := until(ctx, "PostgreSQL", func(ctx context.Context) error {
		return admin(ctx, instance, func(c *pgx.Conn) error {
			var failed error
			found, failed = databaseExists(ctx, c, instance.Database())
			return failed
		})
	})
	return found, err
}

// HasSnapshot implements [core.DataKeeper].
func (Postgres) HasSnapshot(
	ctx context.Context, _ core.ServiceInstance, instance core.Instance, name string,
) (bool, error) {
	var found bool
	err := admin(ctx, instance, func(c *pgx.Conn) error {
		var err error
		found, err = databaseExists(ctx, c, snapshotName(instance, name))
		return err
	})
	return found, err
}

// Snapshot implements [core.DataKeeper]. A snapshot is a database nobody may
// connect to.
func (Postgres) Snapshot(
	ctx context.Context, _ core.ServiceInstance, instance core.Instance, name string, replace bool,
) error {
	target := snapshotName(instance, name)
	partial := snapshotName(instance, name+".new")
	return admin(ctx, instance, func(c *pgx.Conn) error {
		if err := exec(ctx, c, "DROP DATABASE IF EXISTS "+identifier(partial)+" WITH (FORCE)"); err != nil {
			return err
		}
		// Made beside the old one, which stays when this fails.
		// Owned by rig: the application's role could otherwise open or drop it.
		if err := copyDatabase(ctx, c, instance.Database(), partial, _admin); err != nil {
			return err
		}
		statements := []string{
			"REVOKE CONNECT, TEMPORARY ON DATABASE " + identifier(partial) + " FROM PUBLIC",
			"ALTER DATABASE " + identifier(partial) + " ALLOW_CONNECTIONS false",
		}
		if replace {
			statements = append(statements, "DROP DATABASE IF EXISTS "+identifier(target)+" WITH (FORCE)")
		}
		statements = append(statements,
			"ALTER DATABASE "+identifier(partial)+" RENAME TO "+identifier(target))
		return exec(ctx, c, statements...)
	})
}

// Clone implements [core.DataKeeper].
func (Postgres) Clone(
	ctx context.Context, _ core.ServiceInstance, instance core.Instance, name string,
) (bool, error) {
	address, err := adminAddress(instance, _maintenance)
	if err != nil {
		return false, err
	}
	// The server may have only just started.
	if err = until(ctx, "PostgreSQL", func(ctx context.Context) error {
		return session(ctx, address, func(c *pgx.Conn) error { return c.Ping(ctx) })
	}); err != nil {
		return false, err
	}
	var made bool
	err = session(ctx, address, func(c *pgx.Conn) error {
		source := snapshotName(instance, name)
		has, failed := databaseExists(ctx, c, source)
		if failed != nil || !has {
			return failed
		}
		if has, failed = databaseExists(ctx, c, instance.Database()); failed != nil || has {
			return failed
		}
		if failed = copyDatabase(ctx, c, source, instance.Database(), core.RoleDev); failed != nil {
			return failed
		}
		made = true
		return nil
	})
	return made, err
}

// Load implements [core.DataKeeper]. It restores as the role that owns the
// data: what a dump holds, such as a function in a check, is not to run as the
// superuser.
func (p Postgres) Load(
	ctx context.Context, server core.ServiceInstance, instance core.Instance, file string,
) error {
	number, err := port(instance, core.ServicePostgres)
	if err != nil {
		return err
	}
	password, err := secret(instance, core.RoleDev)
	if err != nil {
		return err
	}
	restore, err := binary(server.Toolchain, "pg_restore")
	if err != nil {
		return err
	}
	var output bytes.Buffer
	args := []string{
		restore, "--exit-on-error", "--no-owner", "--no-privileges", "--no-comments", "--host=" + _host,
		"--port=" + number, "--username=" + core.RoleDev, "--no-password", "--dbname=" + instance.Database(), file,
	}
	env := append(serverEnv(server.Toolchain), "PGPASSWORD="+password, "PGGSSENCMODE=disable")
	if err = p.Runner.Run(ctx, server.Dir, args, env, &output, &output); err != nil {
		return fmt.Errorf("load %s: %w: %s", file, err, output.String())
	}
	return nil
}

// Shell implements [core.DataKeeper].
func (Postgres) Shell(server core.ServiceInstance, instance core.Instance) ([]string, []string, error) {
	number, err := port(instance, core.ServicePostgres)
	if err != nil {
		return nil, nil, err
	}
	password, err := secret(instance, core.RoleDev)
	if err != nil {
		return nil, nil, err
	}
	psql, err := binary(server.Toolchain, "psql")
	if err != nil {
		return nil, nil, err
	}
	return []string{psql}, []string{
		"PGHOST=" + _host, "PGPORT=" + number, "PGUSER=" + core.RoleDev, "PGPASSWORD=" + password,
		"PGDATABASE=" + instance.Database(), "PGGSSENCMODE=disable",
	}, nil
}
