package service

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"

	"github.com/jackc/pgx/v5"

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
