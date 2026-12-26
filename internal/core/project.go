package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// The files of a project that rig reads and writes.
const (
	ConfigFile   = "rig.toml"
	LockFile     = "rig.lock"
	LocalFile    = "rig.local.toml"
	_envrcFile   = ".envrc"
	_ignoreFile  = ".gitignore"
	_projectPerm = 0o644
	_secretPerm  = 0o600
)

// Deps are the adapters an [App] works with.
type Deps struct {
	Repository Repository
	Registry   Registry
	Codec      Codec
	Provider   Provider
	Frameworks []Framework
	Runtimes   []Runtime
	Services   []ServiceDriver
	// Version is the version of this rig.
	Version string
	// StateDir holds the data of the services.
	StateDir string
	// CreateSQLite creates the database file of a project without a database
	// service.
	// BackupSQLite copies the database file of a checkout; false without one.
	BackupSQLite func(root, file string) (bool, error)
	CreateSQLite func(root string) (bool, error)
	// RestoreSQLite puts a backup in place of the database file of a checkout,
	// or removes it without one.
	RestoreSQLite func(root, file string) error
	// PortFree reports whether a port can be listened on. Nil tries it.
	PortFree func(port int) bool
	// Listening reports whether something answers on a port. Nil tries it.
	Listening func(port int) bool
}

// App holds the use cases.
type App struct {
	deps Deps
}

// New returns an App.
func New(deps Deps) *App { return &App{deps: deps} }

// Project is a checkout with its configuration.
type Project struct {
	Checkout  Checkout
	Config    Config
	Framework Framework
	Runtimes  []Runtime
	// Tools is what the configuration needs.
	Tools []Tool

	configData []byte
	lockData   []byte
}

// Load reads and validates the configuration of the checkout around dir.
func (a *App) Load(ctx context.Context, dir string) (*Project, error) {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("find the checkout: %w", err)
	}
	data, err := readCommitted(checkout.Root, ConfigFile)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, &Error{
			Code:    CodeNotProject,
			Message: "no " + ConfigFile + " in " + checkout.Root,
			Next:    "run `rig init`",
		}
	}
	cfg, err := a.deps.Codec.DecodeConfig(data)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ConfigFile, err)
	}
	project := &Project{Checkout: checkout, Config: cfg, configData: data}
	if err = a.resolve(project); err != nil {
		return nil, err
	}
	project.lockData, err = readCommitted(checkout.Root, LockFile)
	if err != nil {
		return nil, err
	}
	return project, nil
}

// resolve finds the adapters of the project, validates its configuration and
// collects its tools.
func (a *App) resolve(p *Project) error {
	framework, runtimes, err := a.adapters(p.Config.Framework)
	if err != nil {
		return err
	}
	p.Framework, p.Runtimes = framework, runtimes
	if err = ValidateConfig(p.Config, framework, runtimes); err != nil {
		return err
	}
	if err = a.checkServices(p.Config); err != nil {
		return err
	}
	p.Tools = nil
	for _, runtime := range runtimes {
		tools, toolsErr := runtime.Toolchain(p.Config)
		if toolsErr != nil {
			return fmt.Errorf("%s toolchain: %w", runtime.Name(), toolsErr)
		}
		p.Tools = append(p.Tools, tools...)
	}
	for _, kind := range ServiceKinds() {
		service, ok := p.Config.Services[kind]
		// Mailpit is shared by all projects and is not part of a project's lock.
		if ok && kind != ServiceMailpit {
			p.Tools = append(
				p.Tools,
				Tool{Name: kind.String(), Version: service.Version, Extensions: service.Extensions},
			)
		}
	}
	p.Tools = sortedTools(p.Tools)
	return nil
}

func (a *App) adapters(name string) (Framework, []Runtime, error) {
	i := slices.IndexFunc(a.deps.Frameworks, func(f Framework) bool { return f.Name() == name })
	if i < 0 {
		return nil, nil, ConfigErrorf("unknown framework %q", name)
	}
	framework := a.deps.Frameworks[i]
	var runtimes []Runtime
	for _, runtime := range a.deps.Runtimes {
		if slices.Contains(framework.Runtimes(), runtime.Name()) {
			runtimes = append(runtimes, runtime)
		}
	}
	return framework, runtimes, nil
}

// projectPath returns the path of a file of the checkout that rig reads and
// writes. It may not be a link: the repository decides where its links lead, and
// one could point a write at any file of the user.
func projectPath(root, name string) (string, error) {
	path := filepath.Join(root, name)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("look at %s: %w", path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return "", &Error{Code: CodeConfig, Message: name + " is a link", Next: "replace it with a file"}
	}
	return path, nil
}

// readProject reads a file of the checkout. It returns nil, without an error,
// for a file that does not exist.
func readProject(root, name string) ([]byte, error) {
	path, err := projectPath(root, name)
	if err != nil {
		return nil, err
	}
	return ReadProjectFile(path)
}

// readCommitted reads a file that git checks out, with the line endings it was
// written with: with core.autocrlf a new checkout has others, which is no
// change to approve again. What is hashed is what is used.
func readCommitted(root, name string) ([]byte, error) {
	data, err := readProject(root, name)
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), err
}

// writeFile replaces a project file in one step, so that an interrupted command
// leaves the old or the new content. An existing file keeps its mode.
func writeFile(root, name string, data []byte) error {
	return replaceFile(root, name, data, 0)
}

// writeSecretFile is writeFile for a file with passwords or keys, which only
// the user may read.
func writeSecretFile(root, name string, data []byte) error {
	return replaceFile(root, name, data, _secretPerm)
}

// replaceFile gives the file mode, or without one what it had.
func replaceFile(root, name string, data []byte, mode fs.FileMode) error {
	path, err := projectPath(root, name)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	switch {
	case mode != 0:
	case err == nil:
		mode = info.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read the mode of %s: %w", path, err)
	default:
		mode = _projectPerm
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	err = errors.Join(writeErr, tmp.Chmod(mode), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
