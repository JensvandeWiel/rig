package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// _startedSuffix names the note beside the directory of a shared server.
	_startedSuffix = ".started"
	_startedPerm   = 0o600

	_serviceTimeout = 60 * time.Second
	_listenTimeout  = 60 * time.Second
	_listenPoll     = 100 * time.Millisecond

	_stateDirPerm  = 0o700
	_stateFilePerm = 0o600

	// The record of what `up` has done, and the file direnv watches, both in
	// the git directory of the checkout.
	_stepsFile = "steps.json"
	_stampFile = "stamp"
	// _seedStep is the name under which seeding is recorded.
	_seedStep    = "seed"
	_seedPending = "pending"
)

// Step is a command that sets a checkout up. It runs again only when what it
// depends on changed.
type Step struct {
	Name string
	Args []string
	// Needs is a file without which the step does not apply.
	Needs string
	// Creates is a path whose absence makes the step due.
	Creates string
	// Inputs are files whose content makes the step due when it changes.
	Inputs []string
	// IfUnset runs the step only while the environment file leaves this
	// variable empty.
	IfUnset string
}

// Setup is what a framework needs done before its processes can run.
type Setup struct {
	// EnvFile is made from EnvTemplate when a checkout has none.
	EnvFile, EnvTemplate string
	// Steps run after the dependencies are installed.
	Steps []Step
	// Migrate brings the database up to date; SeedArgs are added the first
	// time.
	Migrate  []string
	SeedArgs []string
	// Reseed empties the database and seeds it, for the user to run.
	Reseed []string
}

// Installer is a runtime whose dependencies `up` installs.
type Installer interface {
	Install(cfg Config) []Step
}

// ProcessPreparer is a framework that some processes need more from than the
// checkout's environment.
type ProcessPreparer interface {
	// PrepareProcess makes what the process needs, and returns the variables
	// that point it there.
	PrepareProcess(request ProcessRequest) ([]string, error)
}

// ProcessRequest is one process of the application that is about to start.
type ProcessRequest struct {
	Config Config
	// Command is the command line of rig.toml.
	Command string
	// Root is the checkout.
	Root string
	// StateDir is the instance's own directory in rig's state.
	StateDir  string
	Toolchain Environment
}

// Supervision is what `up` and `down` ask of the daemon.
type Supervision interface {
	// Processes lists what runs for an instance, or everything when it is empty.
	Processes(ctx context.Context, instance string) ([]ProcessStatus, error)
	// Start starts a process; one that runs already is left alone.
	Start(ctx context.Context, spec ProcessSpec) error
	// Follow copies what is appended to a file into the instance's logs.
	Follow(ctx context.Context, instance string, source LogSource) error
	// Stop stops everything of an instance.
	Stop(ctx context.Context, instance string) error
	// StopProcess stops one process.
	StopProcess(ctx context.Context, key ProcessKey) error
}

// Host runs the commands of `up` in front of the user.
type Host interface {
	// Environ is the whole environment of a process of the checkout.
	Environ(env Resolved) []string
	// Run runs a command with that environment and shows its output.
	Run(ctx context.Context, dir string, args []string, env Resolved) error
}

// UpOptions is what [App.Up] works with.
type UpOptions struct {
	Supervision Supervision
	Host        Host
	// Notify tells the user what happens.
	Notify func(message string)
	// Confirm asks before rig changes lines of a .env file the user wrote.
	Confirm func(question string) bool
}

// Running is a checkout that `up` brought up.
type Running struct {
	Instance Instance `json:"-"`
	Name     string   `json:"name"`
	// Processes are the names of the application's processes.
	Processes []string       `json:"processes"`
	Ports     map[string]int `json:"ports"`
}

// up is one run of [App.Up].
type up struct {
	app      *App
	opts     UpOptions
	project  *Project
	instance Instance
	env      Resolved
	// done maps the name of a step to what it last ran with.
	done map[string]string
	// madeSQLite says that the database file was not there, or empty.
	madeSQLite bool
	// clone says that a worktree without data starts from the default snapshot.
	clone bool
}

// Up gives the checkout around dir its names, databases and dependencies, and
// starts its services and processes. It can be run again at any time.
func (a *App) Up(ctx context.Context, dir string, opts UpOptions) (Running, error) {
	instance, err := a.Provision(ctx, dir)
	if err != nil {
		return Running{}, err
	}
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Running{}, err
	}
	u := &up{app: a, opts: opts, project: project, instance: instance, clone: instance.Slug != ""}
	if err = u.run(ctx, dir); err != nil {
		return Running{}, err
	}
	out := Running{Instance: instance, Name: instance.Name, Ports: instance.Ports, Processes: []string{}}
	for name := range project.Config.Processes {
		out.Processes = append(out.Processes, name)
	}
	slices.Sort(out.Processes)
	return out, nil
}

func (u *up) run(ctx context.Context, dir string) error {
	if err := u.check(); err != nil {
		return err
	}
	var err error
	// This also writes the guard, which every PHP program below loads.
	if u.env, err = u.app.Environment(ctx, dir); err != nil {
		return err
	}
	if err = u.readSteps(); err != nil {
		return err
	}
	if err = u.stop(ctx); err != nil {
		return err
	}
	setup := u.project.Framework.Setup(u.project.Config)
	if err = u.envFile(setup); err != nil {
		return err
	}
	if err = u.moveDatabase(ctx); err != nil {
		return err
	}
	if err = u.startServices(ctx); err != nil {
		return err
	}
	if err = u.install(ctx, setup); err != nil {
		return err
	}
	if err = u.migrate(ctx, setup); err != nil {
		return err
	}
	if err = u.startProcesses(ctx); err != nil {
		return err
	}
	return u.writeState(_stampFile, []byte(time.Now().Format(time.RFC3339Nano)+"\n"))
}

// restart starts the application's processes of the checkout around dir again,
// without setting anything up. The servers keep running: others may be using
// them. It reports false when no process ran.
func (a *App) restart(ctx context.Context, dir string, opts UpOptions) (bool, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return false, err
	}
	// This writes the guard anew, also when nothing runs.
	env, err := a.Environment(ctx, dir)
	if err != nil {
		return false, err
	}
	instance, ok, err := a.instance(ctx, project)
	if err != nil || !ok {
		return false, err
	}
	running, err := opts.Supervision.Processes(ctx, instance.ID)
	if err != nil {
		return false, fmt.Errorf("list the processes: %w", err)
	}
	stopped, err := a.stopApp(ctx, opts.Supervision, running)
	if err != nil {
		return false, err
	}
	if !stopped {
		return false, nil
	}
	u := &up{app: a, opts: opts, project: project, instance: instance, env: env}
	// Those that run are left alone. A newer rig replaces the daemon, which
	// ends them with it.
	if err = u.startServices(ctx); err != nil {
		return false, err
	}
	if err = u.startProcesses(ctx); err != nil {
		return false, err
	}
	return true, u.writeState(_stampFile, []byte(time.Now().Format(time.RFC3339Nano)+"\n"))
}

// stopApp stops the application's processes of those that run, and leaves the
// servers. It reports whether any ran.
func (a *App) stopApp(ctx context.Context, supervision Supervision, running []ProcessStatus) (bool, error) {
	stopped := false
	// Also what rig.toml no longer names, such as after a change of branch.
	for _, process := range running {
		if a.isService(process.Key.Name) {
			continue
		}
		if err := supervision.StopProcess(ctx, process.Key); err != nil {
			return false, fmt.Errorf("stop %s: %w", process.Key.Name, err)
		}
		stopped = true
	}
	return stopped, nil
}

// isService reports whether a process of an instance is one of its servers.
func (a *App) isService(name string) bool {
	return slices.ContainsFunc(a.deps.Services, func(driver ServiceDriver) bool {
		return driver.Kind().String() == name
	})
}

// check refuses what `up` cannot do yet, before it changes anything.
func (u *up) check() error {
	if _, ok := u.project.Config.Services[ServiceMySQL]; ok {
		return ConfigErrorf("services.mysql is not supported yet")
	}
	if _, ok := u.project.Config.Services[ServiceMailpit]; ok {
		u.opts.Notify("Mailpit is not supported yet: mail is not caught.")
	}
	return nil
}

// stop ends what runs for this checkout, so that everything starts with the
// current configuration.
func (u *up) stop(ctx context.Context) error {
	if err := u.opts.Supervision.Stop(ctx, u.instance.ID); err != nil {
		return fmt.Errorf("stop the processes: %w", err)
	}
	return u.app.stopServers(ctx, u.opts.Supervision, u.instance.ProjectID, u.instance.ID)
}

// stopServers stops the servers a project shares, unless another of its
// instances still runs.
func (a *App) stopServers(ctx context.Context, supervision Supervision, projectID, instanceID string) error {
	records, err := a.deps.Registry.Instances(ctx)
	if err != nil {
		return fmt.Errorf("read the registry: %w", err)
	}
	for _, record := range records {
		if record.Project != projectID || record.ID == instanceID {
			continue
		}
		running, listErr := supervision.Processes(ctx, record.ID)
		if listErr != nil {
			return fmt.Errorf("list the processes: %w", listErr)
		}
		if len(running) > 0 {
			return nil
		}
	}
	if err = supervision.Stop(ctx, projectID); err != nil {
		return fmt.Errorf("stop the servers: %w", err)
	}
	return nil
}

// envFile makes the environment file from its template, and keeps rig's block
// in it in file mode only.
func (u *up) envFile(setup Setup) error {
	if setup.EnvFile == "" {
		return nil
	}
	root := u.project.Checkout.Root
	content, err := readProject(root, setup.EnvFile)
	if err != nil {
		return err
	}
	created := false
	// In off mode the file is the user's to make.
	if content == nil && u.env.Mode != EnvOff {
		if content, err = readProject(root, setup.EnvTemplate); err != nil {
			return err
		}
		created = content != nil
	}
	changed := string(content)
	switch {
	case u.env.Mode == EnvFile:
		if changed, err = u.envBlock(setup.EnvFile, changed); err != nil {
			return err
		}
	// What file mode left behind is taken back.
	case strings.Contains(changed, _blockBegin):
		changed = RestoreEnvFile(changed)
	}
	// Unless the file is the user's job, it is written again even unchanged: it
	// holds keys, and nobody else may read it.
	if content == nil || u.env.Mode == EnvOff && !created && changed == string(content) {
		return nil
	}
	return writeSecretFile(root, setup.EnvFile, []byte(changed))
}

// envBlock returns content with rig's variables in it, asking before the first
// time that lines of the user are commented out.
func (u *up) envBlock(name, content string) (string, error) {
	block := WriteEnvBlock(content, u.env.Variables)
	first := !strings.Contains(content, _blockBegin)
	if first && strings.Contains(block, _wasPrefix) && !u.opts.Confirm(
		"rig comments out the lines of "+name+" that set what it manages. Continue?") {
		return "", &Error{
			Code:    CodeUsage,
			Message: name + " sets variables that rig manages",
			Next:    "run `rig up` in a terminal to confirm, or remove those lines",
		}
	}
	return block, nil
}

// servers lists the services to run, with the key and directory of each.
func (u *up) servers() []server {
	var out []server
	cfg := u.project.Config
	for _, driver := range u.app.deps.Services {
		service, ok := cfg.Services[driver.Kind()]
		if !ok {
			continue
		}
		owner, name, dir := u.instance.ID, driver.Kind().String(), "instances"
		folder, own, shared := name, false, false
		if kind, isDatabase := databaseServer(cfg); isDatabase && kind == driver.Kind() {
			folder, own = serverPortName(kind, service.Version), u.instance.OwnDatabase
			// One server for each project and major version.
			if shared = !own; shared {
				owner, name, dir = u.instance.ProjectID, folder, "projects"
			}
		}
		out = append(out, server{
			driver: driver,
			own:    own,
			shared: shared,
			of:     u.instance,
			key:    ProcessKey{Instance: owner, Name: name},
			port:   u.instance.Ports[driver.Kind().String()],
			instance: ServiceInstance{
				Service:   service,
				Dir:       filepath.Join(u.app.deps.StateDir, dir, owner, folder),
				Toolchain: u.env.Toolchain,
			},
		})
	}
	return out
}

type server struct {
	driver ServiceDriver
	// own says that it is a database server of one instance.
	own bool
	// shared says that it is the database server of the whole project.
	shared bool
	// of is the instance as this server sees it.
	of       Instance
	key      ProcessKey
	port     int
	instance ServiceInstance
}

func (u *up) startServices(ctx context.Context) error {
	for _, s := range u.servers() {
		u.opts.Notify("Starting " + s.key.Name + " ...")
		if err := u.startService(ctx, s); err != nil {
			return fmt.Errorf("start %s: %w", s.key.Name, err)
		}
	}
	if _, ok := databaseServer(u.project.Config); ok || u.app.deps.CreateSQLite == nil {
		return nil
	}
	err := u.cloneSQLite()
	if err != nil {
		return err
	}
	u.madeSQLite, err = u.app.deps.CreateSQLite(u.project.Checkout.Root)
	return err
}

func (u *up) startService(ctx context.Context, s server) error {
	if err := u.launch(ctx, s); err != nil {
		return err
	}
	ready, cancel := context.WithTimeout(ctx, _serviceTimeout)
	defer cancel()
	if err := u.cloneData(ready, s); err != nil {
		return err
	}
	if err := s.driver.Provision(ready, s.instance, s.of); err != nil {
		log := filepath.Join(u.app.deps.StateDir, "logs", s.key.Instance, s.key.Name+".log")
		return &Error{Code: CodeProvider, Message: err.Error(), Next: "look at " + log}
	}
	return nil
}

// serve runs a database server and waits until it answers, without making
// anything in it.
func (u *up) serve(ctx context.Context, s server) error {
	keeper, ok := s.driver.(DataKeeper)
	if err := u.launch(ctx, s); err != nil || !ok {
		return err
	}
	ready, cancel := context.WithTimeout(ctx, _serviceTimeout)
	defer cancel()
	_, err := keeper.Has(ready, s.instance, s.of)
	return err
}

// launch runs a server, without waiting until it answers.
func (u *up) launch(ctx context.Context, s server) error {
	// A server that another instance keeps running has its port already.
	running, err := u.opts.Supervision.Processes(ctx, s.key.Instance)
	if err != nil {
		return err
	}
	alive := runs(running, s.key)
	if !alive && !u.app.portFree(ctx, s.port) {
		return portTaken(s.port)
	}
	spec, err := s.driver.Prepare(ctx, s.instance, s.of)
	if err != nil {
		return err
	}
	spec.Key = s.key
	if s.shared {
		if err = u.renew(ctx, s, spec, alive); err != nil {
			return err
		}
	}
	return u.opts.Supervision.Start(ctx, spec)
}

// renew notes what a shared server is started with. The main checkout decides
// how it runs, and stops one that others kept running with something else.
func (u *up) renew(ctx context.Context, s server, spec ProcessSpec, alive bool) error {
	// Not the whole toolchain: another Node is no reason to restart.
	// Not the whole toolchain: another Node is no reason to restart. Maps print
	// with their keys in order.
	data := fmt.Appendf(nil, "%q\n%v\n", spec.Args, s.instance.Service)
	file := s.instance.Dir + _startedSuffix
	if alive {
		if u.instance.Slug != "" {
			return nil
		}
		old, readErr := os.ReadFile(file)
		// Without a note there is nothing to compare with.
		if errors.Is(readErr, fs.ErrNotExist) || bytes.Equal(old, data) {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("read what %s runs with: %w", s.key.Name, readErr)
		}
		u.opts.Notify("Restarting " + s.key.Name + ": it changed. Other checkouts lose their connections to it.")
		if err := u.opts.Supervision.StopProcess(ctx, s.key); err != nil {
			return fmt.Errorf("stop %s: %w", s.key.Name, err)
		}
	}
	if err := os.WriteFile(file, data, _startedPerm); err != nil {
		return fmt.Errorf("note what %s runs with: %w", s.key.Name, err)
	}
	return nil
}

func runs(running []ProcessStatus, key ProcessKey) bool {
	return slices.ContainsFunc(running, func(p ProcessStatus) bool { return p.Key == key })
}

func portTaken(port int) error {
	return &Error{
		Code:    CodeConfig,
		Message: "port " + strconv.Itoa(port) + " of this checkout is used by another program",
		Next:    "stop that program",
	}
}

// install installs the dependencies and runs the framework's own steps.
func (u *up) install(ctx context.Context, setup Setup) error {
	var steps []Step
	for _, runtime := range u.project.Runtimes {
		if installer, ok := runtime.(Installer); ok {
			steps = append(steps, installer.Install(u.project.Config)...)
		}
	}
	for _, step := range append(steps, setup.Steps...) {
		if err := u.step(ctx, setup, step); err != nil {
			return err
		}
	}
	return nil
}

func (u *up) step(ctx context.Context, setup Setup, step Step) error {
	root := u.project.Checkout.Root
	if step.Needs != "" && !exists(filepath.Join(root, step.Needs)) {
		return nil
	}
	if step.IfUnset != "" {
		// Such a step writes the environment file.
		if u.env.Mode == EnvOff {
			return nil
		}
		unset, err := unsetIn(root, setup.EnvFile, step.IfUnset)
		if err != nil || !unset {
			return err
		}
	}
	key, err := u.stepKey(step)
	if err != nil {
		return err
	}
	missing := step.Creates != "" && !exists(filepath.Join(root, step.Creates))
	if step.IfUnset == "" && !missing && u.done[step.Name] == key {
		return nil
	}
	u.opts.Notify("Running " + strings.Join(step.Args, " ") + " ...")
	if err = u.opts.Host.Run(ctx, root, step.Args, u.env); err != nil {
		return fmt.Errorf("%s: %w", step.Name, err)
	}
	// Installing may rewrite a lock file, which is not a change to install.
	if key, err = u.stepKey(step); err != nil {
		return err
	}
	return u.record(step.Name, key)
}

// stepKey changes when a step has to run again: with its command, its files, or
// another database behind the checkout.
func (u *up) stepKey(step Step) (string, error) {
	parts := [][]byte{[]byte(u.instance.ID), []byte(u.instance.Secrets[RoleDev])}
	for _, arg := range step.Args {
		parts = append(parts, []byte(arg))
	}
	for _, name := range step.Inputs {
		data, err := readProject(u.project.Checkout.Root, name)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		parts = append(parts, sum[:])
	}
	return hashParts(parts...), nil
}

// unsetIn reports whether the environment file has the variable with no value.
func unsetIn(root, file, name string) (bool, error) {
	data, err := readProject(root, file)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(splitLines(string(data)), func(line string) bool {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), name+"=")
		return ok && strings.Trim(value, `"' `) == ""
	}), nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// migrate brings the database up to date, and seeds it the first time.
func (u *up) migrate(ctx context.Context, setup Setup) error {
	// In off mode the program would use whatever .env says.
	if len(setup.Migrate) == 0 || u.env.Mode == EnvOff {
		return nil
	}
	seed := Step{Name: _seedStep}
	key, err := u.stepKey(seed)
	if err != nil {
		return err
	}
	seeding := u.unseeded(key)
	again := u.done[_seedStep] == _seedPending
	// Noted first: what fails now is tried again, although the database is no
	// longer empty then.
	if seeding {
		if err = u.record(seed.Name, _seedPending); err != nil {
			return err
		}
	}
	if err = u.runMigrate(ctx, setup.Migrate); err != nil {
		return err
	}
	if seeding {
		if err = u.runMigrate(ctx, slices.Concat(setup.Migrate, setup.SeedArgs)); err != nil {
			return u.seedFailed(err, key, again, setup)
		}
	}
	return u.record(seed.Name, key)
}

func (u *up) runMigrate(ctx context.Context, args []string) error {
	u.opts.Notify("Running " + strings.Join(args, " ") + " ...")
	if err := u.opts.Host.Run(ctx, u.project.Checkout.Root, args, u.env); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// seedFailed gives seeding up the second time: a seeder that stopped halfway
// may never succeed on what it left, and `up` would stay stuck on it.
func (u *up) seedFailed(failure error, key string, again bool, setup Setup) error {
	if !again || len(setup.Reseed) == 0 {
		return failure
	}
	if err := u.record(_seedStep, key); err != nil {
		return errors.Join(failure, err)
	}
	return &Error{
		Code:    CodeProvider,
		Message: "seeding failed twice, and `rig up` will not try again: " + failure.Error(),
		Next: "run `rig up`, and to start the database over `rig exec " +
			strings.Join(setup.Reseed, " ") + "`, which empties it",
	}
}

// unseeded reports whether the database still has to be seeded. A server has a
// new one for new names or passwords. A SQLite file travels with a copy of the
// checkout, with its data, and one that has data is left as it is.
func (u *up) unseeded(key string) bool {
	if _, server := databaseServer(u.project.Config); server {
		return u.done[_seedStep] != key
	}
	return u.madeSQLite || u.done[_seedStep] == _seedPending
}

func (u *up) startProcesses(ctx context.Context) error {
	// The ports are for the commands of rig.toml in every env.mode.
	environ := u.opts.Host.Environ(u.env)
	for _, name := range portNames(u.project.Config) {
		environ = append(environ, name+"="+strconv.Itoa(u.instance.Ports[name]))
		if !u.app.portFree(ctx, u.instance.Ports[name]) {
			return portTaken(u.instance.Ports[name])
		}
	}
	for _, source := range u.project.Framework.LogSources(u.instance) {
		if err := u.opts.Supervision.Follow(ctx, u.instance.ID, source); err != nil {
			return fmt.Errorf("follow %s: %w", source.Path, err)
		}
	}
	for name, command := range u.project.Config.Processes {
		env, err := u.processEnv(command, environ)
		if err != nil {
			return fmt.Errorf("prepare %s: %w", name, err)
		}
		err = u.opts.Supervision.Start(ctx, ProcessSpec{
			Key:   ProcessKey{Instance: u.instance.ID, Name: name},
			Shell: command, Dir: u.project.Checkout.Root, Env: env,
		})
		if err != nil {
			return fmt.Errorf("start %s: %w", name, err)
		}
	}
	return u.awaitPorts(ctx)
}

// processEnv adds to environ what the framework has for this command.
func (u *up) processEnv(command string, environ []string) ([]string, error) {
	preparer, ok := u.project.Framework.(ProcessPreparer)
	if !ok {
		return environ, nil
	}
	added, err := preparer.PrepareProcess(ProcessRequest{
		Config:    u.project.Config,
		Command:   command,
		Root:      u.project.Checkout.Root,
		StateDir:  filepath.Join(u.app.deps.StateDir, "instances", u.instance.ID),
		Toolchain: u.env.Toolchain,
	})
	return append(slices.Clip(environ), added...), err
}

// awaitPorts waits until every process listens on the ports its command names.
func (u *up) awaitPorts(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, _listenTimeout)
	defer cancel()
	ticker := time.NewTicker(_listenPoll)
	defer ticker.Stop()
	for name, command := range u.project.Config.Processes {
		for _, match := range _portReference.FindAllStringSubmatch(command, -1) {
			port := u.instance.Ports[match[1]]
			for !u.app.listening(ctx, port) {
				if err := u.alive(ctx, name); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return processFailed(name, "does not listen on port "+strconv.Itoa(port))
				case <-ticker.C:
				}
			}
		}
	}
	return nil
}

// alive fails for a process that ended and is not simply starting.
func (u *up) alive(ctx context.Context, name string) error {
	running, err := u.opts.Supervision.Processes(ctx, u.instance.ID)
	if err != nil {
		return fmt.Errorf("list the processes: %w", err)
	}
	if slices.ContainsFunc(running, func(p ProcessStatus) bool {
		return p.Key.Name == name && p.State != ProcessRunning
	}) {
		return processFailed(name, "stopped right after it started")
	}
	return nil
}

func processFailed(name, what string) error {
	return &Error{Code: CodeProvider, Message: name + " " + what, Next: "look at `rig logs " + name + "`"}
}

func (a *App) listening(ctx context.Context, port int) bool {
	if a.deps.Listening != nil {
		return a.deps.Listening(port)
	}
	var dialer net.Dialer
	connection, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	return connection.Close() == nil
}

func stateFile(checkout Checkout, name string) string {
	return filepath.Join(checkout.GitDir, "rig", name)
}

func (u *up) readSteps() error {
	u.done = map[string]string{}
	data, err := os.ReadFile(stateFile(u.project.Checkout, _stepsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read what was set up: %w", err)
	}
	// A damaged record only means that the steps run again.
	if json.Unmarshal(data, &u.done) != nil || u.done == nil {
		u.done = map[string]string{}
	}
	return nil
}

func (u *up) record(step, key string) error {
	u.done[step] = key
	data, err := json.Marshal(u.done)
	if err != nil {
		return fmt.Errorf("record %s: %w", step, err)
	}
	return u.writeState(_stepsFile, data)
}

func (u *up) writeState(name string, data []byte) error {
	path := stateFile(u.project.Checkout, name)
	if err := os.MkdirAll(filepath.Dir(path), _stateDirPerm); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// In one step: half a record would seed the database again.
	tmp, err := os.CreateTemp(filepath.Dir(path), name+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// After the rename there is nothing left to remove.
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err = errors.Join(writeErr, tmp.Chmod(_stateFilePerm), tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// Down stops what runs for the checkout around dir. It needs no approved
// configuration: stopping is always allowed. It reports whether anything ran.
func (a *App) Down(ctx context.Context, dir string, supervision Supervision) (bool, error) {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return false, fmt.Errorf("find the checkout: %w", err)
	}
	projectID, err := a.deps.Repository.ProjectID(ctx, checkout)
	if err != nil {
		return false, fmt.Errorf("read the project ID: %w", err)
	}
	instanceID, err := a.deps.Repository.InstanceID(ctx, checkout)
	if err != nil {
		return false, fmt.Errorf("read the instance ID: %w", err)
	}
	_, found, err := a.deps.Registry.Record(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("read the registry: %w", err)
	}
	if instanceID == "" || !found {
		return false, nil
	}
	// A copied repository keeps its IDs: its `down` stops nothing of the
	// original. A moved one is still the same.
	copied, err := a.deps.Repository.Copied(ctx, checkout)
	if err != nil {
		return false, fmt.Errorf("tell a copy from its original: %w", err)
	}
	if copied {
		return false, nil
	}
	running, err := supervision.Processes(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("list the processes: %w", err)
	}
	if err = supervision.Stop(ctx, instanceID); err != nil {
		return false, fmt.Errorf("stop the processes: %w", err)
	}
	return len(running) > 0, a.stopServers(ctx, supervision, projectID, instanceID)
}
