package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	_firstPort = 20000
	_lastPort  = 29999

	_passwordBytes = 24

	// A database name before "__test" leaves room for Laravel's "_test_<n>"
	// within the 63 characters PostgreSQL allows.
	_databaseLength = 48
	_hashLength     = 8
)

// The database roles of a project, and the names of the secrets.
const (
	RoleDev  = "rig_dev"
	RoleTest = "rig_test"
	RoleRead = "rig_read"
	// RoleAdmin is the superuser of a project's server. Only rig uses it.
	RoleAdmin = "rig_admin"
	// SecretValkey is the password of an instance's Valkey.
	SecretValkey = "valkey"
)

// Record is what the registry keeps of a project or of an instance.
type Record struct {
	ID string
	// Project is the ID of the instance's project, and empty for a project.
	Project string
	// Name of a project, unique on this machine.
	Name string
	// Root of an instance's checkout.
	Root string
	// Slug names a worktree within its project; empty for the main checkout.
	Slug    string
	Ports   map[string]int
	Secrets map[string]string
}

// Instance is one provisioned checkout.
type Instance struct {
	ID        string
	ProjectID string
	// Name of the project, unique on this machine.
	Name string
	Root string
	// Slug is empty for the main checkout.
	Slug string
	// OwnDatabase says that the instance does not use the database server the
	// project shares, whose port is SharedPort.
	OwnDatabase bool
	SharedPort  int
	// Ports has the PORT_* variables, and one port for each service.
	Ports map[string]int
	// Secrets has a password for each database role and for Valkey.
	Secrets map[string]string
}

// Database is the name of the instance's development database.
func (i Instance) Database() string { return DatabaseName(i.Name, i.Slug) }

// TestDatabase is the name of the instance's test database.
func (i Instance) TestDatabase() string { return i.Database() + "__test" }

// DatabaseName joins the project's name and the worktree's slug. "-" becomes
// "_", so that "__" only ever separates parts.
func DatabaseName(project, slug string) string {
	name := strings.ReplaceAll(project, "-", "_")
	if slug != "" {
		name += "__" + strings.ReplaceAll(slug, "-", "_")
	}
	if len(name) <= _databaseLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	short := hex.EncodeToString(sum[:])[:_hashLength]
	return strings.TrimRight(name[:_databaseLength-_hashLength-1], "_") + "_" + short
}

var _portReference = regexp.MustCompile(`\$\{(PORT_[A-Z0-9_]+)\}`)

// portNames lists the PORT_* variables the configuration uses.
func portNames(cfg Config) []string {
	names := map[string]bool{"PORT_WEB": true}
	for _, commands := range []map[string]string{cfg.Processes, cfg.Commands} {
		for _, command := range commands {
			for _, match := range _portReference.FindAllStringSubmatch(command, -1) {
				names[match[1]] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// databaseServer returns the database service of the project, if any.
func databaseServer(cfg Config) (ServiceKind, bool) {
	for _, kind := range []ServiceKind{ServicePostgres, ServiceMySQL} {
		if _, ok := cfg.Services[kind]; ok {
			return kind, true
		}
	}
	return 0, false
}

// serverPortName names the port of a database server. There is one server for
// each project and major version.
func serverPortName(kind ServiceKind, version string) string {
	major, _, _ := strings.Cut(version, ".")
	return kind.String() + "-" + major
}

// instanceOf combines the two records of an instance.
func instanceOf(cfg Config, project, instance Record) Instance {
	out := Instance{
		ID:        instance.ID,
		ProjectID: project.ID,
		Name:      project.Name,
		Root:      instance.Root,
		Slug:      instance.Slug,
		Ports:     map[string]int{},
		Secrets:   map[string]string{},
	}
	maps.Copy(out.Ports, instance.Ports)
	maps.Copy(out.Secrets, project.Secrets)
	maps.Copy(out.Secrets, instance.Secrets)
	if kind, ok := databaseServer(cfg); ok {
		name := serverPortName(kind, cfg.Services[kind].Version)
		out.SharedPort = project.Ports[name]
		out.Ports[kind.String()] = out.SharedPort
		// A port of its own means a server of its own.
		if out.OwnDatabase = hasServerPort(instance.Ports, kind); out.OwnDatabase {
			out.Ports[kind.String()] = instance.Ports[name]
		}
		maps.DeleteFunc(out.Ports, func(port string, _ int) bool { return strings.HasPrefix(port, kind.String()+"-") })
	}
	return out
}

// Provision gives the checkout around dir its names, ports and passwords. What
// it has already stays.
func (a *App) Provision(ctx context.Context, dir string) (Instance, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Instance{}, err
	}
	if _, err = a.currentLock(project); err != nil {
		return Instance{}, err
	}
	if err = a.requireApproval(ctx, project); err != nil {
		return Instance{}, err
	}
	if err = a.separateCopy(ctx, project); err != nil {
		return Instance{}, err
	}
	projectID, err := a.deps.Repository.ProjectID(ctx, project.Checkout)
	if err != nil {
		return Instance{}, fmt.Errorf("read the project ID: %w", err)
	}
	instanceID, err := a.deps.Repository.EnsureInstanceID(ctx, project.Checkout)
	if err != nil {
		return Instance{}, fmt.Errorf("name the instance: %w", err)
	}
	records, err := a.records(ctx, project, projectID, instanceID)
	if err != nil {
		return Instance{}, err
	}
	if err = a.deps.Registry.Save(ctx, records[0], records[1]); err != nil {
		return Instance{}, fmt.Errorf("store the instance: %w", err)
	}
	// Read it back: when another rig stored it first, its values stand.
	instance, ok, err := a.instance(ctx, project)
	if err == nil && !ok {
		err = errors.New("the instance was not stored")
	}
	return instance, err
}

// separateCopy gives a copy of a checkout that still exists IDs of its own, so
// that the two share no database, port or password.
func (a *App) separateCopy(ctx context.Context, p *Project) error {
	copied, err := a.deps.Repository.SeparateCopy(ctx, p.Checkout)
	if err != nil {
		return fmt.Errorf("tell a copy from its original: %w", err)
	}
	if !copied {
		return nil
	}
	// What is about to be approved for the copy was just found approved.
	return a.Approve(ctx, Review{project: p})
}

// records returns the project's and the instance's record, with everything the
// configuration needs filled in.
func (a *App) records(ctx context.Context, p *Project, projectID, instanceID string) ([2]Record, error) {
	var out [2]Record
	for i, id := range []string{projectID, instanceID} {
		record, _, err := a.deps.Registry.Record(ctx, id)
		if err != nil {
			return out, fmt.Errorf("read the registry: %w", err)
		}
		record.ID = id
		if record.Ports == nil {
			record.Ports = map[string]int{}
		}
		if record.Secrets == nil {
			record.Secrets = map[string]string{}
		}
		out[i] = record
	}
	project, instance := &out[0], &out[1]
	instance.Project, instance.Root = projectID, p.Checkout.Root
	if project.Name == "" {
		name, err := a.freeName(ctx, p.Config.Name)
		if err != nil {
			return out, err
		}
		project.Name = name
	}

	// Fixed from here on, whatever branch the worktree has later.
	if p.Checkout.Linked() && instance.Slug == "" {
		slug, err := a.slugFor(ctx, p, projectID, instance.ID)
		if err != nil {
			return out, err
		}
		instance.Slug = slug
	}

	cfg := p.Config
	instancePorts := portNames(cfg)
	projectPorts, own, err := a.databasePorts(ctx, p, project, instance)
	if err != nil {
		return out, err
	}
	instancePorts = append(instancePorts, own...)
	if _, ok := cfg.Services[ServiceValkey]; ok {
		instancePorts = append(instancePorts, ServiceValkey.String())
		addSecret(instance.Secrets, SecretValkey)
	}
	return out, a.addPorts(ctx, map[*Record][]string{project: projectPorts, instance: instancePorts})
}

// databasePorts names the ports of the database server that the project and the
// instance need, and gives the project its roles.
func (a *App) databasePorts(ctx context.Context, p *Project, project, instance *Record) ([]string, []string, error) {
	kind, ok := databaseServer(p.Config)
	if !ok {
		return nil, nil, nil
	}
	for _, role := range []string{RoleAdmin, RoleDev, RoleTest, RoleRead} {
		addSecret(project.Secrets, role)
	}
	name := serverPortName(kind, p.Config.Services[kind].Version)
	differs, err := a.differences(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	// Once its own, it stays so: data does not move back.
	if len(differs) > 0 || hasServerPort(instance.Ports, kind) {
		return []string{name}, []string{name}, nil
	}
	return []string{name}, nil, nil
}

// freeName returns name, with a number when another project has it.
func (a *App) freeName(ctx context.Context, name string) (string, error) {
	taken, err := a.deps.Registry.ProjectNames(ctx)
	if err != nil {
		return "", fmt.Errorf("read the project names: %w", err)
	}
	// Names that differ only in "-" and "_" would share a database name. Every
	// server has databases of its own, which no project may take over.
	reserved := []string{"postgres", "template0", "template1", "mysql", "sys", "information_schema"}
	used := func(candidate string) bool {
		if slices.Contains(reserved, DatabaseName(candidate, "")) {
			return true
		}
		return slices.ContainsFunc(taken, func(other string) bool {
			return DatabaseName(other, "") == DatabaseName(candidate, "")
		})
	}
	candidate := name
	for n := 2; used(candidate); n++ {
		candidate = name + "-" + strconv.Itoa(n)
	}
	return candidate, nil
}

func addSecret(secrets map[string]string, name string) {
	if secrets[name] != "" {
		return
	}
	raw := make([]byte, _passwordBytes)
	// Read never fails, see the documentation of crypto/rand.
	_, _ = rand.Read(raw)
	secrets[name] = hex.EncodeToString(raw)
}

// addPorts gives each record the ports it does not have yet.
func (a *App) addPorts(ctx context.Context, wanted map[*Record][]string) error {
	used, err := a.deps.Registry.UsedPorts(ctx)
	if err != nil {
		return fmt.Errorf("read the used ports: %w", err)
	}
	next := _firstPort
	for record, names := range wanted {
		for _, name := range names {
			if record.Ports[name] != 0 {
				continue
			}
			for next <= _lastPort && (used[next] || !a.portFree(ctx, next)) {
				next++
			}
			if next > _lastPort {
				return errors.New("no free port left between 20000 and 29999")
			}
			record.Ports[name] = next
			used[next] = true
		}
	}
	return nil
}

func (a *App) portFree(ctx context.Context, port int) bool {
	if a.deps.PortFree != nil {
		return a.deps.PortFree(port)
	}
	var config net.ListenConfig
	// macOS lets a loopback listener and one on every address share a port, so
	// both are tried.
	for _, host := range []string{"127.0.0.1", "0.0.0.0"} {
		listener, err := config.Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		if listener.Close() != nil {
			return false
		}
	}
	return true
}

// Instance returns the provisioned instance of the checkout around dir; false
// when it has none.
func (a *App) Instance(ctx context.Context, dir string) (Instance, bool, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Instance{}, false, err
	}
	return a.instance(ctx, project)
}

// Instances lists every provisioned instance on this machine, without the ports
// its project shares.
func (a *App) Instances(ctx context.Context) ([]Instance, error) {
	records, err := a.deps.Registry.Instances(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the registry: %w", err)
	}
	out := make([]Instance, 0, len(records))
	for _, record := range records {
		project, _, readErr := a.deps.Registry.Record(ctx, record.Project)
		if readErr != nil {
			return nil, fmt.Errorf("read the registry: %w", readErr)
		}
		out = append(out, Instance{
			ID: record.ID, ProjectID: record.Project, Name: project.Name, Root: record.Root, Slug: record.Slug,
			Ports: record.Ports,
		})
	}
	return out, nil
}
