package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// DefaultSnapshot is the snapshot that new worktrees start from.
const DefaultSnapshot = "default"

// _runUp is what most refusals here need.
const _runUp = "run `rig up`"

var _snapshotName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,39})$`)

// Saved is a snapshot that was made.
type Saved struct {
	Name string `json:"name"`
}

// Replaced is what became of the development database.
type Replaced struct {
	// From is the backup or snapshot it was loaded from; empty after a reset.
	From string `json:"from,omitempty"`
	// Backup is the file with what it held before.
	Backup string `json:"backup,omitempty"`
}

// DatabaseShell is the program that opens the development database.
type DatabaseShell struct {
	Args []string
	// Env is what the program needs beside the environment of the checkout.
	Env      []string
	Resolved Resolved
}

// database is the development database of a checkout that is set up.
type database struct {
	data *instanceData
	// server is nil when the database is a file of the checkout.
	server *server
	keeper DataKeeper
}

// openDatabase does not start anything.
func (a *App) openDatabase(ctx context.Context, dir string, opts UpOptions) (*database, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return nil, err
	}
	env, err := a.Environment(ctx, dir)
	if err != nil {
		return nil, err
	}
	instance, ok, err := a.instance(ctx, project)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &Error{Code: CodeUsage, Message: "this checkout is not set up", Next: _runUp}
	}
	u := &up{app: a, opts: opts, project: project, instance: instance, env: env}
	out := &database{data: &instanceData{u: u, instance: instance}}
	for _, s := range u.servers() {
		if keeper, keeps := s.driver.(DataKeeper); keeps {
			out.server, out.keeper = &s, keeper
		}
	}
	if _, needs := databaseServer(project.Config); needs && out.server == nil {
		return nil, ConfigErrorf("rig cannot work with this database yet")
	}
	// Its data may still be on the shared server.
	if out.server != nil && out.server.own && !exists(readyFile(*out.server)) {
		return nil, &Error{Code: CodeUsage, Message: "this worktree's database has not moved yet", Next: _runUp}
	}
	return out, nil
}

// whileStopped runs change with the application's processes stopped and the
// database server up, and leaves both as they were.
func (a *App) whileStopped(ctx context.Context, d *database, change func() error) (err error) {
	u := d.data.u
	supervision := u.opts.Supervision
	running, err := supervision.Processes(ctx, u.instance.ID)
	if err != nil {
		return fmt.Errorf("list the processes: %w", err)
	}
	stopped, err := a.stopApp(ctx, supervision, running)
	if err != nil {
		return err
	}
	// A server that no checkout uses does not stay.
	defer func() {
		err = errors.Join(err, a.stopServers(ctx, supervision, u.instance.ProjectID, ""))
	}()
	if d.server != nil && d.server.own && !runs(running, d.server.key) {
		defer func() { err = errors.Join(err, supervision.StopProcess(ctx, d.server.key)) }()
	}
	if stopped {
		defer func() {
			err = errors.Join(err, u.startServices(ctx), u.startProcesses(ctx))
		}()
	}
	if d.server != nil {
		if err = u.startService(ctx, *d.server); err != nil {
			return fmt.Errorf("start %s: %w", d.server.key.Name, err)
		}
	}
	return change()
}

// Snapshot copies the development database under a name of the project.
func (a *App) Snapshot(ctx context.Context, dir, name string, replace bool, opts UpOptions) (Saved, error) {
	if !_snapshotName.MatchString(name) {
		return Saved{}, &Error{
			Code:    CodeUsage,
			Message: fmt.Sprintf("%q is not a snapshot name", name),
			Next:    "use lowercase letters, digits and hyphens",
		}
	}
	d, err := a.openDatabase(ctx, dir, opts)
	if err != nil {
		return Saved{}, err
	}
	taken := &Error{
		Code: CodeUsage, Message: "there is a snapshot " + name + " already", Next: "replace it with --force",
	}
	return Saved{Name: name}, a.whileStopped(ctx, d, func() error {
		u := d.data.u
		if d.server == nil {
			file := a.sqliteSnapshot(u.instance.ProjectID, name)
			if !replace && exists(file) {
				return taken
			}
			return a.saveSQLite(u.instance.Root, file)
		}
		if d.server.own {
			u.opts.Notify("This worktree has its own database server, so only it sees the snapshot.")
		}
		has, lookErr := d.keeper.HasSnapshot(ctx, d.server.instance, u.instance, name)
		if lookErr != nil {
			return lookErr
		}
		if has && !replace {
			return taken
		}
		return d.keeper.Snapshot(ctx, d.server.instance, u.instance, name, replace)
	})
}

// Reset backs the development database up, empties it, and migrates and seeds
// it anew.
func (a *App) Reset(ctx context.Context, dir string, opts UpOptions) (Replaced, error) {
	d, err := a.openDatabase(ctx, dir, opts)
	if err != nil {
		return Replaced{}, err
	}
	// Without a migration the database would only be emptied.
	if d.data.u.env.Mode == EnvOff {
		return Replaced{}, &Error{
			Code:    CodeConfig,
			Message: "with env.mode off rig cannot migrate, so a reset would leave an empty database",
			Next:    "set env.mode to process or file",
		}
	}
	var out Replaced
	err = a.whileStopped(ctx, d, func() error {
		var changeErr error
		out.Backup, changeErr = a.replace(ctx, d, "")
		if changeErr != nil {
			return changeErr
		}
		u := d.data.u
		setup := u.project.Framework.Setup(u.project.Config)
		if len(setup.Migrate) == 0 {
			return nil
		}
		if changeErr = u.readSteps(); changeErr != nil {
			return changeErr
		}
		u.madeSQLite = true
		key, changeErr := u.stepKey(Step{Name: _seedStep})
		if changeErr != nil {
			return changeErr
		}
		// `up` finishes what fails here.
		if changeErr = u.record(_seedStep, _seedPending); changeErr != nil {
			return changeErr
		}
		if changeErr = u.runMigrate(
			ctx,
			append(append([]string{}, setup.Migrate...), setup.SeedArgs...),
		); changeErr != nil {
			return changeErr
		}
		return u.record(_seedStep, key)
	})
	return out, err
}

// Restore backs the development database up and loads a snapshot or a backup
// into it: the last backup without a name.
func (a *App) Restore(ctx context.Context, dir, name string, opts UpOptions) (Replaced, error) {
	d, err := a.openDatabase(ctx, dir, opts)
	if err != nil {
		return Replaced{}, err
	}
	var out Replaced
	err = a.whileStopped(ctx, d, func() error {
		var changeErr error
		// Found before anything changes, and before the new backup is the last.
		if out.From, changeErr = a.source(ctx, d, name); changeErr != nil {
			return changeErr
		}
		from := out.From
		// A snapshot of the shared server comes over as a file.
		if d.server != nil && d.server.own && from == name && _snapshotName.MatchString(name) {
			if from, changeErr = a.borrowed(ctx, d, name); changeErr != nil {
				return changeErr
			}
			if from != name {
				defer os.Remove(from)
			}
		}
		out.Backup, changeErr = a.replace(ctx, d, from)
		return changeErr
	})
	return out, err
}

// source is the backup file or the snapshot name that a restore loads.
func (a *App) source(ctx context.Context, d *database, name string) (string, error) {
	instance := d.data.instance
	if from, err := a.snapshot(ctx, d, name); err != nil || from != "" {
		return from, err
	}
	ext := _dumpExt
	if d.server == nil {
		ext = _sqliteExt
	}
	own, err := backups(a.backupDir(instance.ProjectID, instance.Slug))
	if err != nil {
		return "", err
	}
	// A removed worktree's backups are found under its slug.
	if _snapshotName.MatchString(name) {
		theirs, listErr := backups(a.backupDir(instance.ProjectID, name))
		if listErr != nil {
			return "", listErr
		}
		if len(theirs) > 0 {
			own, name = theirs, ""
		}
	}
	for _, file := range slices.Backward(own) {
		base := filepath.Base(file)
		if filepath.Ext(base) == ext && (name == "" || name == base || name+ext == base) {
			return file, nil
		}
	}
	return "", &Error{Code: CodeUsage, Message: strings.TrimSpace("there is no snapshot or backup " + name)}
}

// onShared reports whether the shared server has a snapshot of that name, for
// an instance with its own server.
func (a *App) onShared(ctx context.Context, d *database, name string) (bool, error) {
	u := d.data.u
	shared := u.shared(*d.server)
	instance := shared.of
	if !exists(shared.instance.Dir) {
		return false, nil
	}
	if err := u.launch(ctx, shared); err != nil {
		return false, err
	}
	ready, cancel := context.WithTimeout(ctx, _serviceTimeout)
	defer cancel()
	// This waits until the server answers.
	if _, err := d.keeper.Has(ready, shared.instance, instance); err != nil {
		return false, err
	}
	return d.keeper.HasSnapshot(ctx, shared.instance, instance, name)
}

// borrowed is where a restore of name loads from: the snapshot of the
// instance's own server, or a file made of the one on the shared server.
func (a *App) borrowed(ctx context.Context, d *database, name string) (string, error) {
	u := d.data.u
	has, err := d.keeper.HasSnapshot(ctx, d.server.instance, u.instance, name)
	if err != nil || has {
		return name, err
	}
	file, err := u.borrow(ctx, *d.server, d.keeper, name)
	if err == nil && file == "" {
		err = &Error{Code: CodeUsage, Message: "there is no snapshot " + name}
	}
	return file, err
}

// snapshot is what loads the snapshot of that name, or "" when there is none.
func (a *App) snapshot(ctx context.Context, d *database, name string) (string, error) {
	if !_snapshotName.MatchString(name) {
		return "", nil
	}
	instance := d.data.instance
	if d.server == nil {
		if file := a.sqliteSnapshot(instance.ProjectID, name); exists(file) {
			return file, nil
		}
		return "", nil
	}
	has, err := d.keeper.HasSnapshot(ctx, d.server.instance, instance, name)
	if err == nil && !has && d.server.own {
		has, err = a.onShared(ctx, d, name)
	}
	if err != nil || !has {
		return "", err
	}
	return name, nil
}

// replace backs the development database up and puts from in its place: a
// backup file, a snapshot, or nothing. The server is up.
func (a *App) replace(ctx context.Context, d *database, from string) (string, error) {
	u := d.data.u
	options := RemoveOptions{Supervision: u.opts.Supervision, Notify: u.opts.Notify}
	// What such a client writes from now on would be in no backup.
	if d.server != nil {
		if err := d.keeper.Idle(ctx, d.server.instance, u.instance); err != nil {
			return "", err
		}
	}
	backup, err := d.data.save(ctx, options)
	if err != nil {
		return "", fmt.Errorf("back up first: %w", err)
	}
	if err = a.load(ctx, d, from); err != nil {
		if backup != "" {
			err = fmt.Errorf("%w (what was there is in %s)", err, backup)
		}
		return backup, err
	}
	if backup == "" {
		return "", nil
	}
	// Only now: the oldest one may be what was just loaded.
	return backup, keepNewest(filepath.Dir(backup))
}

func (a *App) load(ctx context.Context, d *database, from string) error {
	u := d.data.u
	if d.server == nil {
		if a.deps.RestoreSQLite == nil || a.deps.CreateSQLite == nil {
			return errors.New("rig cannot work with SQLite")
		}
		if err := a.deps.RestoreSQLite(u.instance.Root, from); err != nil {
			return err
		}
		_, err := a.deps.CreateSQLite(u.instance.Root)
		return err
	}
	driver, instance := d.server.instance, u.instance
	if err := d.keeper.Empty(ctx, driver, instance); err != nil {
		return err
	}
	isFile := filepath.IsAbs(from)
	if from != "" && !isFile {
		made, err := d.keeper.Clone(ctx, driver, instance, from)
		if err != nil {
			return err
		}
		if !made {
			return fmt.Errorf("the snapshot %s was not loaded", from)
		}
	}
	// Makes the database, or gives a copy its privileges.
	if err := d.server.driver.Provision(ctx, driver, instance); err != nil {
		return err
	}
	if isFile {
		return d.keeper.Load(ctx, driver, instance, from)
	}
	return nil
}

// Shell starts nothing: the database server has to run already.
func (a *App) Shell(ctx context.Context, dir string, opts UpOptions) (DatabaseShell, error) {
	d, err := a.openDatabase(ctx, dir, opts)
	if err != nil {
		return DatabaseShell{}, err
	}
	u := d.data.u
	out := DatabaseShell{Resolved: u.env}
	if d.server == nil {
		out.Args = []string{"sqlite3", filepath.Join(u.instance.Root, "database", "database.sqlite")}
		return out, nil
	}
	running, err := opts.Supervision.Processes(ctx, d.server.key.Instance)
	if err != nil {
		return DatabaseShell{}, fmt.Errorf("list the processes: %w", err)
	}
	for _, process := range running {
		if process.Key == d.server.key && process.State == ProcessRunning {
			out.Args, out.Env, err = d.keeper.Shell(d.server.instance, u.instance)
			return out, err
		}
	}
	return DatabaseShell{}, &Error{Code: CodeUsage, Message: "the database server is not running", Next: _runUp}
}

func (a *App) sqliteSnapshot(projectID, name string) string {
	return filepath.Join(a.deps.StateDir, "snapshots", projectID, name+_sqliteExt)
}

// saveSQLite writes the database file of a checkout into a snapshot.
func (a *App) saveSQLite(root, file string) error {
	if a.deps.BackupSQLite == nil {
		return errors.New("rig cannot work with SQLite")
	}
	if err := os.MkdirAll(filepath.Dir(file), _stateDirPerm); err != nil {
		return fmt.Errorf("make the snapshot folder: %w", err)
	}
	// Written beside the old one, which stays when this fails.
	partial := file + ".new"
	suffixes := []string{"", "-wal", "-journal"}
	// What an interrupted run left.
	if err := removeFiles(partial, suffixes); err != nil {
		return err
	}
	made, err := a.deps.BackupSQLite(root, partial)
	if err == nil && !made {
		err = &Error{Code: CodeUsage, Message: "the database is empty", Next: _runUp}
	}
	if err != nil {
		return errors.Join(err, removeFiles(partial, suffixes))
	}
	if err = removeFiles(file, suffixes[1:]); err != nil {
		return err
	}
	// The database itself last.
	for _, suffix := range slices.Backward(suffixes) {
		err = os.Rename(partial+suffix, file+suffix)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("keep the snapshot: %w", err)
		}
	}
	return nil
}

func removeFiles(file string, suffixes []string) error {
	for _, suffix := range suffixes {
		if err := os.Remove(file + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", file+suffix, err)
		}
	}
	return nil
}

// cloneData starts a new worktree's database from the default snapshot, which
// has its data already, so it is not seeded.
func (u *up) cloneData(ctx context.Context, s server) error {
	keeper, ok := s.driver.(DataKeeper)
	if !ok || !u.clone {
		return nil
	}
	made, err := keeper.Clone(ctx, s.instance, s.of, DefaultSnapshot)
	if err != nil || !made {
		return err
	}
	u.opts.Notify("Copied the snapshot " + DefaultSnapshot + ".")
	key, err := u.stepKey(Step{Name: _seedStep})
	if err != nil {
		return err
	}
	return u.record(_seedStep, key)
}

// cloneSQLite does the same for a database that is a file of the checkout.
func (u *up) cloneSQLite() error {
	file := u.app.sqliteSnapshot(u.instance.ProjectID, DefaultSnapshot)
	if !u.clone || u.app.deps.RestoreSQLite == nil || !exists(file) {
		return nil
	}
	info, err := os.Stat(filepath.Join(u.project.Checkout.Root, "database", "database.sqlite"))
	if err == nil && info.Size() > 0 || err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	u.opts.Notify("Copied the snapshot " + DefaultSnapshot + ".")
	return u.app.deps.RestoreSQLite(u.project.Checkout.Root, file)
}
