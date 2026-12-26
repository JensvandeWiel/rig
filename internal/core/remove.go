package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// _backupsKept is how many backups an instance has at most.
	_backupsKept = 5
	_backupTime  = "20060102-150405.000000"
	_dumpExt     = ".dump"
	_sqliteExt   = ".sqlite"
	_mainBackups = "_main"
	// _listedChanges is how many changed files a refusal names.
	_listedChanges = 5
)

// Removed is what became of a worktree.
type Removed struct {
	Root string `json:"root"`
	Slug string `json:"slug,omitempty"`
	// Backup is the file with its development database, or empty when it had
	// none.
	Backup string `json:"backup,omitempty"`
}

// RemoveOptions is what removing works with.
type RemoveOptions struct {
	Supervision Supervision
	// Notify tells the user what happens.
	Notify func(message string)
	// Force removes a worktree with changes that are in no commit.
	Force bool
}

// RemoveWorktree removes a worktree of the project around dir with its data,
// after backing up its development database. It never deletes the branch.
func (a *App) RemoveWorktree(ctx context.Context, dir, name string, opts RemoveOptions) (Removed, error) {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return Removed{}, fmt.Errorf("find the checkout: %w", err)
	}
	tree, err := a.Worktree(ctx, dir, name)
	if err != nil {
		return Removed{}, err
	}
	refuse := func(message, next string) (Removed, error) {
		return Removed{}, &Error{Code: CodeUsage, Message: message, Next: next}
	}
	if tree.Main {
		return refuse("that is the main checkout, which rig does not remove", "see `rig wt ls`")
	}
	if tree.Root == checkout.Root {
		return refuse("you are in that worktree", "run this from another checkout")
	}
	if !exists(tree.Root) {
		return refuse(tree.Root+" is not there", "run `rig wt prune`")
	}
	target, err := a.deps.Repository.Find(ctx, tree.Root)
	if err != nil {
		return Removed{}, fmt.Errorf("find the worktree: %w", err)
	}
	if !opts.Force {
		if err = a.clean(ctx, target); err != nil {
			return Removed{}, err
		}
	}
	removed := Removed{Root: tree.Root}
	data, err := a.dataOf(ctx, target)
	if err != nil && !errors.Is(err, errNoData) {
		return Removed{}, err
	}
	if data != nil {
		removed.Slug = data.instance.Slug
		if err = opts.Supervision.Stop(ctx, data.instance.ID); err != nil {
			return Removed{}, fmt.Errorf("stop the processes: %w", err)
		}
		// Before anything is deleted.
		if removed.Backup, err = data.backUp(ctx, opts); err != nil {
			return Removed{}, fmt.Errorf("back up before removing: %w", err)
		}
	}
	if err = a.deps.Repository.RemoveTree(ctx, checkout, tree.Root); err != nil {
		return Removed{}, &Error{Code: CodeUsage, Message: "git cannot remove the worktree: " + err.Error()}
	}
	if data == nil {
		return removed, nil
	}
	return removed, data.discard(ctx, opts)
}

// Prune removes the data of worktrees of this project whose folder is gone,
// after backing up their development databases.
func (a *App) Prune(ctx context.Context, dir string, opts RemoveOptions) ([]Removed, error) {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("find the checkout: %w", err)
	}
	// The data of a worktree that is gone is on the main checkout's server, or
	// was made with its server binary.
	main, err := a.mainRoot(ctx, checkout)
	if err != nil {
		return nil, err
	}
	project, err := a.Load(ctx, main)
	if err != nil {
		return nil, err
	}
	env, err := a.Environment(ctx, main)
	if err != nil {
		return nil, err
	}
	projectID, err := a.deps.Repository.ProjectID(ctx, project.Checkout)
	if err != nil {
		return nil, fmt.Errorf("read the project ID: %w", err)
	}
	gone, err := a.gone(ctx, project.Checkout, projectID)
	if err != nil {
		return nil, err
	}
	out := []Removed{}
	for _, record := range gone {
		shared, _, readErr := a.deps.Registry.Record(ctx, projectID)
		if readErr != nil {
			return out, fmt.Errorf("read the registry: %w", readErr)
		}
		shared.ID = projectID
		data := &instanceData{u: &up{
			app: a, project: project, env: env, instance: instanceOf(project.Config, shared, record),
		}}
		data.instance = data.u.instance
		// What still runs there would write what the backup does not have.
		if err = opts.Supervision.Stop(ctx, record.ID); err != nil {
			return out, fmt.Errorf("stop the processes: %w", err)
		}
		backup, backupErr := data.backUp(ctx, opts)
		if backupErr != nil {
			return out, fmt.Errorf("back up %s before removing: %w", record.Slug, backupErr)
		}
		if err = data.discard(ctx, opts); err != nil {
			return out, err
		}
		out = append(out, Removed{Root: record.Root, Slug: record.Slug, Backup: backup})
	}
	return out, nil
}

// gone lists the records of worktrees that are not there anymore, including
// those whose path another worktree has taken.
func (a *App) gone(ctx context.Context, checkout Checkout, projectID string) ([]Record, error) {
	trees, err := a.deps.Repository.Trees(ctx, checkout)
	if err != nil {
		return nil, fmt.Errorf("list the worktrees: %w", err)
	}
	// A worktree that was moved keeps its ID, and a locked one may be on a
	// disk that is away.
	present, locked, occupied := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, tree := range trees {
		locked[tree.Root] = tree.Locked
		if !exists(tree.Root) {
			continue
		}
		found, findErr := a.deps.Repository.Find(ctx, tree.Root)
		if findErr != nil {
			return nil, fmt.Errorf("find %s: %w", tree.Root, findErr)
		}
		id, idErr := a.deps.Repository.InstanceID(ctx, found)
		if idErr != nil {
			return nil, fmt.Errorf("read the instance ID: %w", idErr)
		}
		present[id], occupied[tree.Root] = true, true
	}
	records, err := a.deps.Registry.Instances(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the registry: %w", err)
	}
	var out []Record
	for _, listed := range records {
		// The main checkout has no slug, and is never pruned.
		if listed.Project != projectID || listed.Slug == "" || present[listed.ID] || locked[listed.Root] {
			continue
		}
		if _, statErr := os.Lstat(listed.Root); !occupied[listed.Root] && !errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		record, found, readErr := a.deps.Registry.Record(ctx, listed.ID)
		if readErr != nil {
			return nil, fmt.Errorf("read the registry: %w", readErr)
		}
		if found {
			out = append(out, record)
		}
	}
	return out, nil
}

// clean refuses a worktree with work that removing it would lose. What rig
// copied there does not count.
func (a *App) clean(ctx context.Context, checkout Checkout) error {
	changed, untracked, err := a.deps.Repository.Changes(ctx, checkout)
	if err != nil {
		return fmt.Errorf("look for changes: %w", err)
	}
	project, err := a.Load(ctx, checkout.Root)
	if err == nil {
		untracked = slices.DeleteFunc(untracked, func(path string) bool {
			return slices.ContainsFunc(project.Config.Worktree.Copy, func(copied string) bool {
				return filepath.Clean(copied) == path
			})
		})
	}
	lost := slices.Concat(changed, untracked)
	if len(lost) == 0 {
		return nil
	}
	return &Error{
		Code: CodeUsage,
		Message: "the worktree has changes that are in no commit: " +
			strings.Join(lost[:min(len(lost), _listedChanges)], ", "),
		Next: "commit them, or remove it all the same with --force",
	}
}

// instanceData is what an instance has outside its checkout.
type instanceData struct {
	u        *up
	instance Instance
}

// errNoData says that a checkout was never set up.
var errNoData = errors.New("the checkout has no data")

// dataOf returns errNoData for a checkout without data of its own.
func (a *App) dataOf(ctx context.Context, checkout Checkout) (*instanceData, error) {
	id, err := a.deps.Repository.InstanceID(ctx, checkout)
	if err != nil {
		return nil, fmt.Errorf("read the instance ID: %w", err)
	}
	_, found, err := a.deps.Registry.Record(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read the registry: %w", err)
	}
	if id == "" || !found {
		return nil, errNoData
	}
	project, err := a.Load(ctx, checkout.Root)
	if err != nil {
		return nil, err
	}
	env, err := a.Environment(ctx, checkout.Root)
	if err != nil {
		return nil, err
	}
	instance, ok, err := a.instance(ctx, project)
	// A copy has the IDs of a checkout whose data this is not.
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errNoData
	}
	out := &instanceData{u: &up{app: a, project: project, instance: instance, env: env}, instance: instance}
	if instance.OwnDatabase {
		return out, nil
	}
	return out, out.onMainServer(ctx, checkout)
}

// onMainServer looks at the data of a worktree that shares the database server
// as the main checkout configures it, whatever the worktree says by now.
func (d *instanceData) onMainServer(ctx context.Context, checkout Checkout) error {
	a := d.u.app
	if _, ok := databaseServer(d.u.project.Config); !ok {
		return nil
	}
	main, err := a.mainRoot(ctx, checkout)
	if err != nil || main == checkout.Root {
		return err
	}
	project, err := a.Load(ctx, main)
	if err != nil {
		return err
	}
	if _, ok := databaseServer(project.Config); !ok {
		return nil
	}
	env, err := a.Environment(ctx, main)
	if err != nil {
		return err
	}
	record, _, err := a.deps.Registry.Record(ctx, d.instance.ID)
	if err != nil {
		return fmt.Errorf("read the registry: %w", err)
	}
	shared, _, err := a.deps.Registry.Record(ctx, d.instance.ProjectID)
	if err != nil {
		return fmt.Errorf("read the registry: %w", err)
	}
	shared.ID = d.instance.ProjectID
	d.instance = instanceOf(project.Config, shared, record)
	d.u.project, d.u.env, d.u.instance = project, env, d.instance
	return nil
}

// keepers starts the servers that hold data of the instance.
func (d *instanceData) keepers(ctx context.Context, opts RemoveOptions) ([]server, error) {
	d.u.opts.Supervision, d.u.opts.Notify = opts.Supervision, opts.Notify
	var out []server
	for _, s := range d.u.servers() {
		if _, ok := s.driver.(DataKeeper); !ok {
			continue
		}
		// Data that has not moved to the instance's own server yet is still on
		// the shared one.
		if s.own && !exists(readyFile(s)) && exists(d.u.shared(s).instance.Dir) {
			s = d.u.shared(s)
		}
		// A backup needs no settings or extensions, and the shared server's are
		// the main checkout's.
		s.instance.Service.Extensions, s.instance.Service.Settings = nil, nil
		// Nothing was ever made here.
		if !exists(s.instance.Dir) {
			continue
		}
		if err := d.u.serve(ctx, s); err != nil {
			return nil, fmt.Errorf("start %s: %w", s.key.Name, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// backupDir is where the backups of an instance are. The main checkout has no
// slug, and no slug has an underscore.
func (a *App) backupDir(projectID, slug string) string {
	if slug == "" {
		slug = _mainBackups
	}
	return filepath.Join(a.deps.StateDir, "backups", projectID, slug)
}

// backUp saves the development database, and forgets the oldest backups.
func (d *instanceData) backUp(ctx context.Context, opts RemoveOptions) (string, error) {
	file, err := d.save(ctx, opts)
	if err != nil || file == "" {
		return "", err
	}
	return file, keepNewest(filepath.Dir(file))
}

// save writes the development database to a file, and returns its path, or ""
// when there is none.
func (d *instanceData) save(ctx context.Context, opts RemoveOptions) (string, error) {
	a := d.u.app
	dir := a.backupDir(d.instance.ProjectID, d.instance.Slug)
	if err := os.MkdirAll(dir, _stateDirPerm); err != nil {
		return "", fmt.Errorf("make the backup folder: %w", err)
	}
	file := filepath.Join(dir, backupName())
	servers, err := d.keepers(ctx, opts)
	if err != nil {
		return "", err
	}
	for _, s := range servers {
		keeper, ok := s.driver.(DataKeeper)
		if !ok {
			continue
		}
		has, hasErr := keeper.Has(ctx, s.instance, s.of)
		if hasErr != nil || !has {
			if hasErr == nil {
				opts.Notify("There is no database " + s.of.Database() + " to back up.")
			}
			return "", hasErr
		}
		file += _dumpExt
		opts.Notify("Backing up " + d.instance.Database() + " ...")
		if err = keeper.Backup(ctx, s.instance, s.of, file); err != nil {
			return "", err
		}
		return file, nil
	}
	// Without a database server the data is a file of the checkout.
	if _, ok := databaseServer(d.u.project.Config); ok || a.deps.BackupSQLite == nil {
		return "", nil
	}
	file += _sqliteExt
	made, err := a.deps.BackupSQLite(d.instance.Root, file)
	if err != nil || !made {
		return "", err
	}
	return file, nil
}

func backupName() string { return time.Now().UTC().Format(_backupTime) }

// keepOtherVersions moves the data of the instance's own servers of other major
// versions to its backups.
func (d *instanceData) keepOtherVersions(opts RemoveOptions) error {
	own, _, ok := d.u.ownDatabase()
	if !ok {
		return nil
	}
	others, err := otherVersions(own)
	if err != nil {
		return err
	}
	dir := d.u.app.backupDir(d.instance.ProjectID, d.instance.Slug)
	for _, data := range others {
		kept := filepath.Join(dir, filepath.Base(data)+"-"+backupName())
		if err = os.MkdirAll(dir, _stateDirPerm); err != nil {
			return fmt.Errorf("make the backup folder: %w", err)
		}
		if err = os.Rename(data, kept); err != nil {
			return fmt.Errorf("keep %s: %w", data, err)
		}
		opts.Notify("Kept the data of another version in " + kept + ".")
	}
	return nil
}

// backups lists the backups in a folder, oldest first. What SQLite kept beside
// a database is not one of its own.
func backups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the backups: %w", err)
	}
	var out []string
	for _, entry := range entries {
		if ext := filepath.Ext(entry.Name()); ext == _dumpExt || ext == _sqliteExt {
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	return out, nil
}

// keepNewest removes all but the newest backups; their names sort by time.
func keepNewest(dir string) error {
	all, err := backups(dir)
	if err != nil {
		return err
	}
	if len(all) <= _backupsKept {
		return nil
	}
	for _, file := range all[:len(all)-_backupsKept] {
		for _, suffix := range []string{"", "-wal", "-journal"} {
			if err = os.Remove(file + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove an old backup: %w", err)
			}
		}
	}
	return nil
}

// discard deletes the data and forgets the instance.
func (d *instanceData) discard(ctx context.Context, opts RemoveOptions) error {
	// The main checkout's databases are never dropped.
	if d.instance.Slug == "" {
		return errors.New("only a worktree's data is removed")
	}
	a := d.u.app
	servers, err := d.keepers(ctx, opts)
	if err != nil {
		return err
	}
	for _, s := range servers {
		keeper, ok := s.driver.(DataKeeper)
		if !ok {
			continue
		}
		if err = keeper.Drop(ctx, s.instance, s.of); err != nil {
			return fmt.Errorf("drop the data of %s: %w", d.instance.Slug, err)
		}
	}
	if err = opts.Supervision.Stop(ctx, d.instance.ID); err != nil {
		return fmt.Errorf("stop the processes: %w", err)
	}
	// What no backup has is not deleted.
	if err = d.keepOtherVersions(opts); err != nil {
		return err
	}
	for _, kind := range []string{"instances", "logs"} {
		if err = os.RemoveAll(filepath.Join(a.deps.StateDir, kind, d.instance.ID)); err != nil {
			return fmt.Errorf("remove the %s of %s: %w", kind, d.instance.Slug, err)
		}
	}
	if err = a.deps.Registry.Delete(ctx, d.instance.ID); err != nil {
		return fmt.Errorf("forget the instance: %w", err)
	}
	return a.stopServers(ctx, opts.Supervision, d.instance.ProjectID, d.instance.ID)
}
