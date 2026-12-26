package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// A project has one database server for its main checkout and the worktrees
// that configure the database as it does. Settings and extensions apply to a
// whole server, so a worktree that differs has a server of its own.

// _borrowed is the file in an instance's directory that carries data from the
// shared server to the instance's own.
const _borrowed = "borrowed" + _dumpExt

// differences lists how the database of a worktree differs from that of the
// main checkout; nothing for the main checkout.
func (a *App) differences(ctx context.Context, p *Project) ([]string, error) {
	kind, ok := databaseServer(p.Config)
	if !ok || !p.Checkout.Linked() {
		return nil, nil
	}
	trees, err := a.deps.Repository.Trees(ctx, p.Checkout)
	if err != nil {
		return nil, fmt.Errorf("list the worktrees: %w", err)
	}
	if len(trees) == 0 || trees[0].Root == p.Checkout.Root {
		return nil, nil
	}
	main := trees[0].Root
	data, err := readCommitted(main, ConfigFile)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if data != nil {
		if cfg, err = a.deps.Codec.DecodeConfig(data); err != nil {
			return nil, fmt.Errorf("read %s: %w", filepath.Join(main, ConfigFile), err)
		}
	}
	mine, theirs := p.Config.Services[kind], cfg.Services[kind]
	var out []string
	if serverPortName(kind, mine.Version) != serverPortName(kind, theirs.Version) {
		out = append(out, "version")
	}
	if !slices.Equal(set(mine.Extensions), set(theirs.Extensions)) {
		out = append(out, "extensions")
	}
	if !maps.EqualFunc(mine.Settings, theirs.Settings, reflect.DeepEqual) {
		out = append(out, "settings")
	}
	return out, nil
}

func set(values []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(values)))
}

// hasServerPort reports whether ports has one for a database server of kind, of
// whatever version.
func hasServerPort(ports map[string]int, kind ServiceKind) bool {
	for name := range ports {
		if strings.HasPrefix(name, kind.String()+"-") {
			return true
		}
	}
	return false
}

// mainRoot is where the main checkout of the repository is.
func (a *App) mainRoot(ctx context.Context, checkout Checkout) (string, error) {
	trees, err := a.deps.Repository.Trees(ctx, checkout)
	if err != nil {
		return "", fmt.Errorf("list the worktrees: %w", err)
	}
	if len(trees) == 0 {
		return "", errors.New("git lists no working tree")
	}
	return trees[0].Root, nil
}

// shared is the server of the project, for an instance with its own. It runs without settings and extensions: those are not this checkout's to
// decide, and reading data needs none.
func (u *up) shared(own server) server {
	name := serverPortName(own.driver.Kind(), own.instance.Service.Version)
	instance := u.instance
	instance.Ports = maps.Clone(u.instance.Ports)
	instance.Ports[own.driver.Kind().String()] = u.instance.SharedPort

	s := own
	s.own = false
	s.key = ProcessKey{Instance: u.instance.ProjectID, Name: name}
	s.port = u.instance.SharedPort
	s.instance.Dir = filepath.Join(u.app.deps.StateDir, "projects", u.instance.ProjectID, name)
	s.instance.Service.Extensions, s.instance.Service.Settings = nil, nil
	s.of = instance
	return s
}

// readyFile says that an instance's own server holds its data. Until it is
// there, the data may still be on the shared one.
func readyFile(s server) string { return s.instance.Dir + ".ready" }

// ownDatabase is the database server of the instance's own, if it has one.
func (u *up) ownDatabase() (server, DataKeeper, bool) {
	for _, s := range u.servers() {
		if keeper, ok := s.driver.(DataKeeper); ok && s.own {
			return s, keeper, true
		}
	}
	return server{}, nil, false
}

// moveDatabase brings the data of an instance that has its own server there,
// once. Repeating it after a failure starts over.
func (u *up) moveDatabase(ctx context.Context) error {
	own, keeper, ok := u.ownDatabase()
	if !ok || exists(readyFile(own)) {
		return nil
	}
	if err := u.explainOwnServer(ctx, own); err != nil {
		return err
	}
	// Before the server's directory is made.
	fresh := !exists(own.instance.Dir)
	moved, err := u.fetch(ctx, own, keeper)
	if err != nil {
		return fmt.Errorf("move the database to %s: %w", own.key.Name, err)
	}
	// What was noted as seeded was another server's database.
	if !moved && fresh {
		if err = u.record(_seedStep, ""); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(filepath.Dir(own.instance.Dir), _stateDirPerm); err != nil {
		return fmt.Errorf("note the move: %w", err)
	}
	// Before the shared server's copy goes: a repeat must not load over the data.
	if err = os.WriteFile(readyFile(own), nil, _stateFilePerm); err != nil {
		return fmt.Errorf("note the move: %w", err)
	}
	if moved {
		if err = u.dropMoved(ctx, own, keeper); err != nil {
			return err
		}
	}
	return u.app.stopServers(ctx, u.opts.Supervision, u.instance.ProjectID, u.instance.ID)
}

func (u *up) explainOwnServer(ctx context.Context, own server) error {
	differs, err := u.app.differences(ctx, u.project)
	if err != nil {
		return err
	}
	why := "This worktree keeps a database server of its own"
	if len(differs) > 0 {
		why = "Its database " + strings.Join(differs, " and ") +
			" differ from the main checkout's: this worktree gets a server of its own"
	}
	u.opts.Notify(why + ".")
	others, err := otherVersions(own)
	if len(others) > 0 {
		u.opts.Notify("Its data of the other version stays in " + strings.Join(others, ", ") + ".")
	}
	return err
}

// otherVersions lists the directories of the instance's own servers of other
// major versions, whose data the server binary at hand cannot read.
func otherVersions(own server) ([]string, error) {
	pattern := filepath.Join(filepath.Dir(own.instance.Dir), own.driver.Kind().String()+"-*")
	found, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", pattern, err)
	}
	return slices.DeleteFunc(found, func(dir string) bool {
		return dir == own.instance.Dir || filepath.Ext(dir) != ""
	}), nil
}

// dropMoved removes from the shared server what the instance's own server has
// now. A client that came after all keeps it there.
func (u *up) dropMoved(ctx context.Context, own server, keeper DataKeeper) error {
	shared := u.shared(own)
	// Not by force, unlike Drop, which then takes the test databases.
	err := keeper.Empty(ctx, shared.instance, shared.of)
	if err == nil {
		err = keeper.Drop(ctx, shared.instance, shared.of)
	}
	if err != nil {
		u.opts.Notify("What was moved is still on the shared server too: " + err.Error())
	}
	return keepNewest(u.app.backupDir(u.instance.ProjectID, u.instance.Slug))
}

// fetch takes the instance's data off the shared server, and reports whether
// there was any. A new worktree's data is the default snapshot.
func (u *up) fetch(ctx context.Context, own server, keeper DataKeeper) (bool, error) {
	shared := u.shared(own)
	instance := shared.of
	// A project whose shared server never ran, or never with this version.
	if !exists(shared.instance.Dir) {
		return false, nil
	}
	if err := u.launch(ctx, shared); err != nil {
		return false, err
	}
	ready, cancel := context.WithTimeout(ctx, _serviceTimeout)
	defer cancel()
	// Only for a new worktree. A database that is here already stays.
	if u.done[_seedStep] == "" {
		if _, err := keeper.Clone(ready, shared.instance, instance, DefaultSnapshot); err != nil {
			return false, err
		}
	}
	has, err := keeper.Has(ready, shared.instance, instance)
	if err != nil || !has {
		return false, err
	}
	// What a client writes during the move would be left behind.
	if err = keeper.Seal(ctx, shared.instance, instance); err != nil {
		return false, err
	}
	if err = keeper.Idle(ctx, shared.instance, instance); err != nil {
		return false, err
	}
	backups := u.app.backupDir(instance.ProjectID, instance.Slug)
	file, err := u.dump(ctx, shared, keeper, backups)
	if err != nil {
		return false, err
	}
	if err = u.launch(ctx, own); err != nil {
		return false, err
	}
	loading, stop := context.WithTimeout(ctx, _serviceTimeout)
	defer stop()
	// An earlier try may have left half of it.
	if err = own.driver.Provision(loading, own.instance, own.of); err != nil {
		return false, err
	}
	if err = keeper.Empty(ctx, own.instance, own.of); err != nil {
		return false, err
	}
	if err = own.driver.Provision(loading, own.instance, own.of); err != nil {
		return false, err
	}
	if err = keeper.Load(ctx, own.instance, own.of, file); err != nil {
		return false, fmt.Errorf("%w (the data is in %s)", err, file)
	}
	// It has its data, so it is not seeded.
	key, err := u.stepKey(Step{Name: _seedStep})
	if err != nil {
		return false, err
	}
	return true, u.record(_seedStep, key)
}

// dump backs the instance's data on a server up into a new file in dir.
func (u *up) dump(ctx context.Context, s server, keeper DataKeeper, dir string) (string, error) {
	if err := os.MkdirAll(dir, _stateDirPerm); err != nil {
		return "", fmt.Errorf("make the backup folder: %w", err)
	}
	file := filepath.Join(dir, backupName()+_dumpExt)
	u.opts.Notify("Backing up " + s.of.Database() + " ...")
	return file, keeper.Backup(ctx, s.instance, s.of, file)
}

// borrow writes a snapshot of the shared server into a file, for an instance
// with its own server. It returns "" when there is no such snapshot.
func (u *up) borrow(ctx context.Context, own server, keeper DataKeeper, name string) (string, error) {
	shared := u.shared(own)
	instance := shared.of
	if !exists(shared.instance.Dir) {
		return "", nil
	}
	if err := u.launch(ctx, shared); err != nil {
		return "", err
	}
	ready, cancel := context.WithTimeout(ctx, _serviceTimeout)
	defer cancel()
	// Has waits until the server answers.
	if _, err := keeper.Has(ready, shared.instance, instance); err != nil {
		return "", err
	}
	has, err := keeper.HasSnapshot(ctx, shared.instance, instance, name)
	if err != nil || !has {
		return "", err
	}
	// The copy is only there to be read: what a broken run left goes first.
	if err = keeper.Drop(ctx, shared.instance, instance); err != nil {
		return "", err
	}
	made, err := keeper.Clone(ready, shared.instance, instance, name)
	if err != nil {
		return "", err
	}
	if !made {
		return "", fmt.Errorf("the snapshot %s was not copied", name)
	}
	file := filepath.Join(u.app.deps.StateDir, "instances", instance.ID, _borrowed)
	err = keeper.Backup(ctx, shared.instance, instance, file)
	return file, errors.Join(err, keeper.Drop(ctx, shared.instance, instance))
}
