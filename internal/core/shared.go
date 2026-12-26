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
	differs, err := u.app.differences(ctx, u.project)
	if err != nil {
		return err
	}
	why := "Its database is not that of the main checkout"
	if len(differs) > 0 {
		why = "Its database " + strings.Join(differs, " and ") + " differ from the main checkout's"
	}
	u.opts.Notify(why + ": this worktree gets a server of its own.")
	// Before the server's directory is made.
	fresh := !exists(own.instance.Dir)
	moved, err := u.fetch(ctx, own, keeper)
	if err != nil {
		return fmt.Errorf("move the database to %s: %w", own.key.Name, err)
	}
	// What was noted as seeded was another server's database.
	if !moved && fresh {
		delete(u.done, _seedStep)
	}
	if err = os.MkdirAll(filepath.Dir(own.instance.Dir), _stateDirPerm); err != nil {
		return fmt.Errorf("note the move: %w", err)
	}
	if err = os.WriteFile(readyFile(own), nil, _stateFilePerm); err != nil {
		return fmt.Errorf("note the move: %w", err)
	}
	return u.app.stopServers(ctx, u.opts.Supervision, u.instance.ProjectID, u.instance.ID)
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
	// Before anything there is made: a database that is here already stays.
	if _, err := keeper.Clone(ready, shared.instance, instance, DefaultSnapshot); err != nil {
		return false, err
	}
	has, err := keeper.Has(ready, shared.instance, instance)
	if err != nil || !has {
		return false, err
	}
	// What such a client writes from now on would be left behind.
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
	if err = u.record(_seedStep, key); err != nil {
		return false, err
	}
	if err = keeper.Drop(ctx, shared.instance, instance); err != nil {
		return false, fmt.Errorf("drop what was moved: %w", err)
	}
	return true, keepNewest(backups)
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
