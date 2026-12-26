//go:build platform

package e2e_test

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/provider/nix"
	"github.com/JensvandeWiel/rig/internal/registry"
	"github.com/JensvandeWiel/rig/internal/service"
	"github.com/JensvandeWiel/rig/internal/supervisor"
)

const _serverTimeout = time.Minute

// servers is what a test of the service drivers works with: the fixture's
// locked toolchain and a supervisor.
type servers struct {
	supervisor *supervisor.Supervisor
	logs       *supervisor.Logs
	toolchain  core.Environment
	dir        string
}

func newServers(t *testing.T) *servers {
	t.Helper()
	dir := t.TempDir()
	runner := execx.Runner{}
	data, err := os.ReadFile(filepath.Join("testdata", "shop", "rig.lock"))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := config.Codec{}.DecodeLock(data)
	if err != nil {
		t.Fatal(err)
	}
	provider := nix.New(nix.Options{
		Runner: runner, StateDir: filepath.Join(dir, "state"), CacheDir: filepath.Join(dir, "cache"),
	})
	toolchain, err := provider.Environment(t.Context(), lock.Providers["nix"])
	if err != nil {
		t.Fatal(err)
	}
	logs := supervisor.NewLogs(supervisor.LogsOptions{Dir: filepath.Join(dir, "logs")})
	s := &servers{
		logs:      logs,
		toolchain: toolchain,
		dir:       dir,
		supervisor: supervisor.New(supervisor.Options{
			Processes: runner,
			Store:     registry.New(filepath.Join(dir, "registry.db")),
			Logs:      logs,
			Logger:    slog.New(slog.DiscardHandler),
		}),
	}
	t.Cleanup(s.supervisor.Close)
	return s
}

// start runs a server and waits until the instance is provisioned in it.
func (s *servers) start(t *testing.T, driver core.ServiceDriver, server core.ServiceInstance, instance core.Instance) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), _serverTimeout)
	defer cancel()
	spec, err := driver.Prepare(ctx, server, instance)
	if err != nil {
		t.Fatal(err)
	}
	spec.Key = core.ProcessKey{Instance: instance.ID, Name: driver.Kind().String()}
	if err = s.supervisor.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err = driver.Provision(ctx, server, instance); err != nil {
		entries, _ := s.logs.Read(instance.ID, nil, 0, 0)
		t.Fatalf("%v\n%v", err, entries)
	}
}

// stop must end the server well before it would be killed.
func (s *servers) stop(t *testing.T, instance core.Instance, kind core.ServiceKind) {
	t.Helper()
	before := time.Now()
	s.supervisor.Stop(core.ProcessKey{Instance: instance.ID, Name: kind.String()})
	if took := time.Since(before); took > 8*time.Second {
		t.Errorf("%s took %v to stop", kind, took)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a TCP address")
	}
	return address.Port
}

// query runs statements as one role on one database. It returns the first value
// of the last, or what went wrong.
func query(t *testing.T, instance core.Instance, role, database string, statements ...string) (string, error) {
	t.Helper()
	address := url.URL{
		Scheme: "postgres", User: url.UserPassword(role, instance.Secrets[role]),
		Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(instance.Ports["postgres"])), Path: database,
	}
	c, err := pgx.Connect(t.Context(), address.String())
	if err != nil {
		return "", fmt.Errorf("connect: %w", err)
	}
	defer func() {
		if closeErr := c.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	var value string
	for i, statement := range statements {
		if i < len(statements)-1 {
			_, err = c.Exec(t.Context(), statement)
		} else {
			err = c.QueryRow(t.Context(), statement).Scan(&value)
		}
		if err != nil {
			return "", err
		}
	}
	return value, nil
}

// sealed checks that a sealed database takes no client, while rig still works
// with it.
func sealed(t *testing.T, driver service.Postgres, server core.ServiceInstance, instance core.Instance) {
	t.Helper()
	if err := driver.Seal(t.Context(), server, instance); err != nil {
		t.Fatal(err)
	}
	_, err := query(t, instance, core.RoleDev, instance.Database(), "SELECT 1::text")
	if err == nil || !strings.Contains(err.Error(), "too many connections") {
		t.Errorf("a client got into the sealed database: %v", err)
	}
	if err = driver.Backup(t.Context(), server, instance, filepath.Join(t.TempDir(), "sealed.dump")); err != nil {
		t.Errorf("rig cannot back it up: %v", err)
	}
	if _, err = query(t, instance, core.RoleAdmin, instance.Database(),
		"ALTER DATABASE "+instance.Database()+" CONNECTION LIMIT -1", "SELECT 1::text"); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresKeepsTestsAwayFromDevelopmentData(t *testing.T) {
	t.Parallel()
	s := newServers(t)
	driver := service.Postgres{Runner: execx.Runner{}}
	instance := core.Instance{
		ID: "p", Name: "shop", Ports: map[string]int{"postgres": freePort(t)},
		Secrets: map[string]string{
			core.RoleAdmin: "admin-secret", core.RoleDev: "dev-secret",
			core.RoleTest: "test-secret", core.RoleRead: "read-secret",
		},
	}
	server := core.ServiceInstance{
		Dir:       filepath.Join(s.dir, "postgres-18"),
		Toolchain: s.toolchain,
		Service: core.Service{
			Version: "18", Extensions: []string{"pg_trgm"},
			// Even so, no password may reach the logs.
			Settings: map[string]any{"work_mem": "8MB", "log_min_duration_statement": 0},
		},
	}
	s.start(t, driver, server, instance)
	dev, test := instance.Database(), instance.TestDatabase()

	got, err := query(t, instance, core.RoleDev, dev,
		"CREATE TABLE notes (body text)", "INSERT INTO notes VALUES ('kept')", "SHOW work_mem")
	if err != nil || got != "8MB" {
		t.Fatalf("dev: %q %v", got, err)
	}
	if _, err = query(t, instance, core.RoleRead, dev, "SELECT body FROM notes"); err != nil {
		t.Errorf("read cannot read: %v", err)
	}
	// Read-only is only the default of its sessions: without it, too, the role
	// may write nothing.
	for _, write := range []string{
		"INSERT INTO notes VALUES ('no') RETURNING body",
		"CREATE TEMPORARY TABLE scratch (body text)",
		"SELECT lo_from_bytea(0, 'x')::text",
	} {
		_, err = query(t, instance, core.RoleRead, dev, "SET default_transaction_read_only = off", write)
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("read: %q gave %v", write, err)
		}
	}
	if _, err = query(t, instance, core.RoleDev, dev, "SELECT lo_from_bytea(0, 'x')::text"); err != nil {
		t.Errorf("dev cannot create a large object: %v", err)
	}
	noPasswordInLogs(t, s, instance)
	for _, database := range []string{dev, "postgres", "template1"} {
		if _, err = query(t, instance, core.RoleTest, database, "SELECT 1::text"); err == nil {
			t.Errorf("test can connect to %s", database)
		}
	}
	// Parallel tests make databases of their own, with the extensions.
	if _, err = query(t, instance, core.RoleTest, test, "CREATE DATABASE "+test+"_1", "SELECT 1::text"); err != nil {
		t.Errorf("test cannot create a database: %v", err)
	}
	const extension = "SELECT extname::text FROM pg_extension WHERE extname = 'pg_trgm'"
	for _, database := range []string{test, test + "_1"} {
		if _, err = query(t, instance, core.RoleTest, database, extension); err != nil {
			t.Errorf("%s has no extension: %v", database, err)
		}
	}

	closedToDevelopment(t, instance, test, test+"_test_1")
	readerOnlyReads(t, s, driver, server, instance)
	sealed(t, driver, server, instance)

	// A database the test role made before rig did is taken back.
	later := instance
	later.Name = "later"
	if _, err = query(t, instance, core.RoleTest, test, "CREATE DATABASE later", "SELECT 1::text"); err != nil {
		t.Fatal(err)
	}
	if err = driver.Provision(t.Context(), server, later); err != nil {
		t.Fatal(err)
	}
	if _, err = query(t, instance, core.RoleTest, "later", "SELECT 1::text"); err == nil {
		t.Error("test kept a database of another instance")
	}

	// Stopping and provisioning again keeps the data.
	s.stop(t, instance, core.ServicePostgres)
	s.start(t, driver, server, instance)
	got, err = query(t, instance, core.RoleDev, dev, "SELECT body FROM notes")
	if err != nil || got != "kept" {
		t.Errorf("after a restart: %q %v", got, err)
	}
	s.stop(t, instance, core.ServicePostgres)
}

// readerOnlyReads checks what the read role sees, and that what it did to its
// own settings does not last.
func readerOnlyReads(
	t *testing.T, s *servers, driver core.ServiceDriver, server core.ServiceInstance, instance core.Instance,
) {
	t.Helper()
	dev := instance.Database()
	_, err := query(t, instance, core.RoleDev, dev, "CREATE SCHEMA app",
		"CREATE TABLE app.later (id serial)", "SELECT 1::text")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = query(t, instance, core.RoleRead, dev, "SELECT count(*)::text FROM app.later"); err != nil {
		t.Errorf("read cannot read a new schema: %v", err)
	}
	for _, secret := range []string{
		"SELECT rolpassword FROM pg_authid LIMIT 1", "SELECT count(*)::text FROM pg_largeobject",
	} {
		if _, err = query(t, instance, core.RoleRead, dev, secret); err == nil {
			t.Errorf("read may run %q", secret)
		}
	}
	_, err = query(t, instance, core.RoleRead, dev,
		"SET default_transaction_read_only = off",
		"ALTER ROLE rig_read SET default_transaction_read_only = off", "SELECT 1::text")
	if err != nil {
		t.Fatal(err)
	}
	if err = driver.Provision(t.Context(), server, instance); err != nil {
		entries, _ := s.logs.Read(instance.ID, nil, 0, 0)
		t.Fatalf("%v\n%v", err, entries)
	}
	got, err := query(t, instance, core.RoleRead, dev, "SHOW default_transaction_read_only")
	if err != nil || got != "on" {
		t.Errorf("read-only is %q after provisioning again, %v", got, err)
	}
	// A registry that was lost makes up new passwords, which is told at once.
	other := instance
	other.Secrets = maps.Clone(instance.Secrets)
	other.Secrets[core.RoleAdmin] = "another"
	err = driver.Provision(t.Context(), server, other)
	if err == nil || !strings.Contains(err.Error(), "start empty") {
		t.Errorf("another password: %v", err)
	}
}

// closedToDevelopment checks the test database and one that parallel tests make.
func closedToDevelopment(t *testing.T, instance core.Instance, test, parallel string) {
	t.Helper()
	_, err := query(t, instance, core.RoleTest, test, "CREATE DATABASE "+parallel, "SELECT 1::text")
	if err != nil {
		t.Fatal(err)
	}
	for _, database := range []string{test, parallel} {
		for _, role := range []string{core.RoleDev, core.RoleRead} {
			if _, err = query(t, instance, role, database, "SELECT 1::text"); err == nil {
				t.Errorf("%s can connect to %s", role, database)
			}
		}
		if _, err = query(t, instance, core.RoleTest, database, "SELECT 1::text"); err != nil {
			t.Errorf("test cannot connect to %s: %v", database, err)
		}
	}
}

// valkeyCommand logs in, sends one command and returns the first line of the
// answer to it.
func valkeyCommand(t *testing.T, port int, password, command string) string {
	t.Helper()
	var dialer net.Dialer
	connection, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err = connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(connection, "AUTH %s\r\n%s\r\n", password, command); err != nil {
		t.Fatal(err)
	}
	replies := bufio.NewReader(connection)
	if _, err = replies.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	reply, err := replies.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

// noPasswordInLogs looks through what the server wrote, with statement logging on.
func noPasswordInLogs(t *testing.T, s *servers, instance core.Instance) {
	t.Helper()
	entries, err := s.logs.Read(instance.ID, nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("the server logged nothing")
	}
	for _, entry := range entries {
		for _, password := range instance.Secrets {
			if strings.Contains(entry.Text, password) {
				t.Errorf("a password is logged: %s", entry.Text)
			}
		}
	}
}

func TestValkeyAsksForItsPassword(t *testing.T) {
	t.Parallel()
	s := newServers(t)
	instance := core.Instance{
		ID: "i", Name: "shop", Ports: map[string]int{"valkey": freePort(t)},
		Secrets: map[string]string{core.SecretValkey: "secret"},
	}
	server := core.ServiceInstance{
		Dir:       filepath.Join(s.dir, "valkey"),
		Toolchain: s.toolchain,
		Service:   core.Service{Version: "9", Settings: map[string]any{"maxmemory": "64mb"}},
	}
	s.start(t, service.Valkey{}, server, instance)

	wrong := instance
	wrong.Secrets = map[string]string{core.SecretValkey: "guess"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := (service.Valkey{}).Provision(ctx, server, wrong); err == nil {
		t.Error("a wrong password was accepted")
	}
	for _, command := range []string{
		"CONFIG SET bind 0.0.0.0", "ACL LIST", "SHUTDOWN NOSAVE", "FLUSHALL", "SWAPDB 0 2",
	} {
		reply := valkeyCommand(t, instance.Ports["valkey"], "secret", command)
		if !strings.HasPrefix(reply, "-ERR unknown command") {
			t.Errorf("%s answered %q", command, reply)
		}
	}
	s.stop(t, instance, core.ServiceValkey)
}
