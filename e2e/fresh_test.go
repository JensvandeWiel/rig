//go:build platform

package e2e_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/framework"
	"github.com/JensvandeWiel/rig/internal/git"
	"github.com/JensvandeWiel/rig/internal/lang"
	"github.com/JensvandeWiel/rig/internal/provider/nix"
	"github.com/JensvandeWiel/rig/internal/registry"
)

const (
	// The first `up` of a runner with FrankenPHP compiles PHP.
	_upTimeout   = 30 * time.Minute
	_crashDelay  = 20 * time.Second
	_addUser     = `\App\Models\User::factory()->create(["email" => "kept@example.com"]);`
	_listUsers   = `echo implode(",", \App\Models\User::orderBy("email")->pluck("email")->all());`
	_askXdebug   = `echo extension_loaded("xdebug") ? "on" : "off";`
	_allUsers    = "kept@example.com,test@example.com"
	_artisanFile = "artisan"
)

// machine is a developer's machine with rig on it.
type machine struct {
	rig, root string
	environ   []string
}

// try runs rig and returns everything it printed, and whether it failed.
func (m *machine) try(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), _upTimeout)
	defer cancel()
	var output bytes.Buffer
	err := (execx.Runner{}).Run(ctx, m.root, append([]string{m.rig}, args...), m.environ, &output, &output)
	return output.String(), err
}

// run runs rig in the checkout and returns what it printed.
func (m *machine) run(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), _upTimeout)
	defer cancel()
	var stdout, output bytes.Buffer
	err := (execx.Runner{}).Run(
		ctx, m.root, append([]string{m.rig}, args...), m.environ,
		io.MultiWriter(&stdout, &output), &output,
	)
	if err != nil {
		t.Fatalf("rig %s: %v\n%s", strings.Join(args, " "), err, &output)
	}
	return stdout.String()
}

// A worktree runs beside the main checkout, with data of its own.
func checkWorktree(t *testing.T, m *machine, mainWeb int) {
	t.Helper()
	m.run(t, "wt", "add", "feature/billing")
	other := &machine{rig: m.rig, root: filepath.Join(filepath.Dir(m.root), "shop-billing"), environ: m.environ}
	t.Cleanup(func() {
		if _, err := os.Stat(other.root); err == nil {
			other.run(t, "down")
		}
	})
	var trees []core.Listed
	if err := json.Unmarshal([]byte(m.run(t, "wt", "ls", "--json")), &trees); err != nil {
		t.Fatal(err)
	}
	if len(trees) != 2 || trees[1].Slug != "billing" || trees[1].WebPort == mainWeb {
		t.Fatalf("worktrees %+v", trees)
	}
	m.get(t, trees[1].WebPort)
	m.get(t, mainWeb)
	// Seeded, and without what was added to the main checkout's database.
	if got := other.tinker(t, _listUsers); got != "test@example.com" {
		t.Errorf("users of the worktree %q", got)
	}
	other.run(t, "exec", "php", _artisanFile, "test")
	other.run(t, "exec", "php", _artisanFile, "migrate:fresh")
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after the worktree emptied its database, main has %q", got)
	}
	// The server they share keeps running for the main checkout.
	other.run(t, "down")
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after `down` in the worktree, main has %q", got)
	}
	checkRemoval(t, m, other.root)
}

// Snapshots and backups bring data back, and a new worktree starts from the
// default snapshot.
func checkDatabase(t *testing.T, m *machine) {
	t.Helper()
	const (
		addLater = `\App\Models\User::factory()->create(["email" => "later@example.com"]);`
		later    = "kept@example.com,later@example.com,test@example.com"
	)
	users := func(want, after string) {
		t.Helper()
		if got := m.tinker(t, _listUsers); got != want {
			t.Errorf("after %s, users %q", after, got)
		}
	}
	m.run(t, "db", "snapshot")
	m.tinker(t, addLater)
	m.run(t, "db", "reset")
	users("test@example.com", "reset")
	m.run(t, "db", "restore")
	users(later, "restoring the last backup")
	m.run(t, "db", "restore", "default")
	users(_allUsers, "restoring the snapshot")
	got := m.run(t, "db", "shell", "--", "-tAc", "select current_user, count(*) from users")
	if strings.TrimSpace(got) != "rig_dev|2" {
		t.Errorf("shell %q", got)
	}

	// Only rig can open or drop a snapshot.
	got = m.run(t, "db", "shell", "--", "-tAc",
		"select pg_get_userbyid(datdba) from pg_database where datname = 'shop.default'")
	if strings.TrimSpace(got) != "rig_admin" {
		t.Errorf("the snapshot is of %q", got)
	}
	checkConnectedClient(t, m)

	m.run(t, "wt", "add", "copy")
	copied := *m
	copied.root = filepath.Join(filepath.Dir(m.root), "shop-copy")
	if users := copied.tinker(t, _listUsers); users != _allUsers {
		t.Errorf("the new worktree has users %q", users)
	}
	// The tests have no way into it, and its own database is closed to them.
	copied.run(t, "exec", "php", _artisanFile, "test")
	if users := copied.tinker(t, _listUsers); users != _allUsers {
		t.Errorf("after its tests, the new worktree has users %q", users)
	}
	copied.run(t, "down")
	m.run(t, "wt", "rm", "copy")
	users(_allUsers, "removing the copy")
}

// A worktree that configures its database otherwise gets a server of its own,
// with its data.
func checkOwnServer(t *testing.T, m *machine, state, cache string) {
	t.Helper()
	const (
		addOwn = `\App\Models\User::factory()->create(["email" => "own@example.com"]);`
		withIt = "kept@example.com,own@example.com,test@example.com"
		limit  = "show max_connections"
	)
	// differ makes the worktree at root configure its database otherwise.
	differ := func(other *machine) {
		t.Helper()
		file := filepath.Join(other.root, "rig.toml")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, "\n[services.postgres.settings]\nmax_connections = 42\n"...)
		if err = os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		other.run(t, "lock")
		approve(t, other.root, state, cache)
	}
	users := func(on *machine, want, after string) {
		t.Helper()
		if got := on.tinker(t, _listUsers); got != want {
			t.Errorf("after %s, users %q", after, got)
		}
	}
	sql := func(on *machine, query string) string {
		t.Helper()
		return strings.TrimSpace(on.run(t, "db", "shell", "--", "-tAc", query))
	}
	worktree := func(name string) *machine {
		other := *m
		other.root = filepath.Join(filepath.Dir(m.root), "shop-"+name)
		t.Cleanup(func() {
			if _, err := os.Stat(other.root); err == nil {
				other.run(t, "down")
			}
		})
		return &other
	}

	// One that has data already.
	m.run(t, "wt", "add", "moving")
	moving := worktree("moving")
	moving.tinker(t, addOwn)
	differ(moving)
	if output := moving.run(t, "up"); strings.Contains(output, "--seed") {
		t.Errorf("seeded over moved data:\n%s", output)
	}
	users(moving, withIt, "moving to its own server")
	// What kept others out while it moved did not come along.
	if got := sql(moving, "select datconnlimit from pg_database where datname = current_database()"); got != "-1" {
		t.Errorf("connection limit of the moved database %s", got)
	}
	if got := sql(moving, limit); got != "42" {
		t.Errorf("max_connections of the worktree %s", got)
	}
	if got := sql(m, limit); got == "42" {
		t.Error("the main checkout got the worktree's setting")
	}
	if got := sql(m, "select count(*) from pg_database where datname like 'shop__moving%'"); got != "0" {
		t.Errorf("%s databases stayed on the shared server", got)
	}
	moving.run(t, "exec", "php", _artisanFile, "test")
	moving.run(t, "db", "snapshot", "mine")
	// The snapshot of the main checkout comes from the shared server.
	moving.run(t, "db", "restore", "default")
	users(moving, _allUsers, "restoring the snapshot of the main checkout")
	moving.run(t, "db", "restore", "mine")
	users(moving, withIt, "restoring its own snapshot")
	moving.run(t, "down")
	m.run(t, "wt", "rm", "moving", "--force")

	// One that differs before it has any data starts from the default snapshot.
	fresh := worktree("fresh")
	if _, err := (execx.Runner{}).Output(
		t.Context(),
		m.root,
		"git",
		"worktree",
		"add",
		"-b",
		"fresh",
		fresh.root,
	); err != nil {
		t.Fatal(err)
	}
	differ(fresh)
	fresh.run(t, "up")
	users(fresh, _allUsers, "starting on its own server")
	fresh.run(t, "down")
	m.run(t, "wt", "rm", "fresh", "--force")
	users(m, _allUsers, "removing the worktrees")
}

// A client that rig did not start keeps the database: what it writes would be in
// no backup.
func checkConnectedClient(t *testing.T, m *machine) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.try(t, "db", "shell", "--", "-c", "select pg_sleep(20)")
	}()
	defer func() { <-done }()
	const sleeping = "select count(*) from pg_stat_activity where query = 'select pg_sleep(20)'"
	for range 100 {
		if strings.TrimSpace(m.run(t, "db", "shell", "--", "-tAc", sleeping)) == "1" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if output, err := m.try(t, "db", "reset"); err == nil || !strings.Contains(output, "is connected to shop") {
		t.Errorf("reset with a client: %v\n%s", err, output)
	}
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after the refused reset, users %q", got)
	}
}

// Removing a worktree takes its databases, after a backup, and nothing else.
func checkRemoval(t *testing.T, m *machine, root string) {
	t.Helper()
	const databases = `echo implode(",", array_column(\Illuminate\Support\Facades\DB::select(` +
		`"SELECT datname FROM pg_database WHERE datname LIKE 'shop%' ORDER BY 1"), "datname"));`
	if got := m.tinker(t, databases); got != "shop,shop__billing,shop__billing__test,shop__test" {
		t.Fatalf("databases %q", got)
	}
	var removed core.Removed
	if err := json.Unmarshal([]byte(m.run(t, "wt", "rm", "billing", "--json")), &removed); err != nil {
		t.Fatal(err)
	}
	listed := m.run(t, "exec", "pg_restore", "--list", removed.Backup)
	if !strings.Contains(listed, "TABLE DATA public users") {
		t.Errorf("the backup %s has no users:\n%s", removed.Backup, listed)
	}
	if got := m.tinker(t, databases); got != "shop,shop__test" {
		t.Errorf("databases %q", got)
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("the worktree is still there")
	}
	// One that is removed behind rig's back.
	m.run(t, "wt", "add", "feature/billing")
	// What still runs there would write while the folder is deleted.
	other := *m
	other.root = root
	other.run(t, "down")
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	m.run(t, "wt", "prune")
	if got := m.tinker(t, databases); got != "shop,shop__test" {
		t.Errorf("after prune, databases %q", got)
	}
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after removing, main has %q", got)
	}
}

// servers returns the process IDs of the database and Valkey.
func (m *machine) servers(t *testing.T) map[string]int {
	t.Helper()
	var instances []struct {
		Processes []core.ProcessStatus `json:"processes"`
	}
	if err := json.Unmarshal([]byte(m.run(t, "status", "--json")), &instances); err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, instance := range instances {
		for _, process := range instance.Processes {
			if name := process.Key.Name; name == "valkey" || strings.HasPrefix(name, "postgres") {
				out[name] = process.PID
			}
		}
	}
	return out
}

// tinker runs PHP inside the application.
func (m *machine) tinker(t *testing.T, code string) string {
	t.Helper()
	return strings.TrimSpace(m.run(t, "exec", "php", _artisanFile, "tinker", "--execute="+code))
}

func (*machine) get(t *testing.T, port int) {
	t.Helper()
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Minute}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("the application answered %d:\n%.2000s", response.StatusCode, body)
	}
}

// crashReports returns what macOS says about programs that crashed just now: a
// PHP worker that does leaves no line in any log.
func crashReports(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return ""
	}
	// macOS writes them a while after the crash.
	time.Sleep(_crashDelay)
	home, err := os.UserHomeDir()
	if err != nil {
		return err.Error()
	}
	paths, err := filepath.Glob(filepath.Join(home, "Library", "Logs", "DiagnosticReports", "php*.ips"))
	if err != nil {
		return err.Error()
	}
	var out strings.Builder
	for _, path := range paths {
		stack, readErr := crashStack(path)
		if readErr != nil {
			stack = readErr.Error()
		}
		out.WriteString(path + "\n" + stack)
	}
	return cmp.Or(out.String(), "no crash reports")
}

// crashStack returns the frames of the thread that crashed. A report is a line
// of JSON about it, followed by the report as JSON.
func crashStack(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	_, body, _ := bytes.Cut(data, []byte("\n"))
	var report struct {
		FaultingThread int `json:"faultingThread"`
		Threads        []struct {
			Frames []struct {
				Symbol     string `json:"symbol"`
				ImageIndex int    `json:"imageIndex"`
			} `json:"frames"`
		} `json:"threads"`
		UsedImages []struct {
			Name string `json:"name"`
		} `json:"usedImages"`
	}
	if err = json.Unmarshal(body, &report); err != nil {
		return "", err
	}
	if report.FaultingThread >= len(report.Threads) {
		return "", errors.New("the report has no crashed thread")
	}
	var out strings.Builder
	for _, frame := range report.Threads[report.FaultingThread].Frames {
		image := "?"
		if frame.ImageIndex < len(report.UsedImages) {
			image = report.UsedImages[frame.ImageIndex].Name
		}
		fmt.Fprintf(&out, "  %s  %s\n", image, frame.Symbol)
	}
	return out.String(), nil
}

// change replaces old in a file of the checkout, or appends without one.
func change(t *testing.T, root, name, old, replacement string) {
	t.Helper()
	path := filepath.Join(root, name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data) + replacement
	if old != "" {
		if !strings.Contains(string(data), old) {
			t.Fatalf("%s has no %q:\n%s", name, old, data)
		}
		content = strings.Replace(string(data), old, replacement, 1)
	}
	if err = os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// binary is rig as a user has it: RIG_BIN, or built from this repository.
func binary(t *testing.T, dir string) string {
	t.Helper()
	if path := os.Getenv("RIG_BIN"); path != "" {
		return path
	}
	path := filepath.Join(dir, "rig")
	_, err := (execx.Runner{}).Output(t.Context(), "..", "go", "build", "-o", path, "./cmd/rig")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// clone commits the fixture and returns a fresh clone of it.
func clone(t *testing.T, dir string) string {
	t.Helper()
	origin, root := filepath.Join(dir, "origin"), filepath.Join(dir, "shop")
	if err := os.CopyFS(origin, os.DirFS(filepath.Join("testdata", "laravel"))); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=rig", "-c", "user.email=rig@localhost", "commit", "-q", "-m", "fixture"},
		{"clone", "-q", origin, root},
	} {
		if _, err := (execx.Runner{}).Output(t.Context(), origin, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// approve does what `rig approve` does; that wants a terminal.
func approve(t *testing.T, root, state, cache string) core.Instance {
	t.Helper()
	runner := execx.Runner{}
	app := core.New(core.Deps{
		Repository: git.New(runner),
		Registry:   registry.New(filepath.Join(state, "registry.db")),
		Codec:      config.Codec{},
		Provider:   nix.New(nix.Options{Runner: runner, StateDir: state, CacheDir: cache}),
		Frameworks: []core.Framework{framework.Laravel{}},
		Runtimes:   []core.Runtime{lang.PHP{}, lang.JavaScript{}},
		Version:    "0.1.0-dev",
	})
	review, err := app.Review(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.Approve(t.Context(), review); err != nil {
		t.Fatal(err)
	}
	// The ports, which `up` keeps.
	instance, err := app.Provision(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return instance
}

// Milestone 2: a fresh clone runs with `rig up`, and tests leave the
// development data intact.
func TestAFreshCloneRunsAndTestsLeaveItsData(t *testing.T) {
	// Not parallel: it needs the machine for minutes.
	// A socket's path has to be short, which the usual temporary one is not on
	// macOS.
	dir, err := os.MkdirTemp("/tmp", "rig-fresh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			t.Log(removeErr)
		}
	})
	state, cache := filepath.Join(dir, "state"), filepath.Join(dir, "cache")
	root := clone(t, dir)
	m := &machine{
		rig:  binary(t, dir),
		root: root,
		// The daemon ends when its state directory is removed.
		environ: append(os.Environ(), "XDG_STATE_HOME="+state, "XDG_CACHE_HOME="+cache),
	}
	instance := approve(t, root, filepath.Join(state, "rig"), filepath.Join(cache, "rig"))
	// Registered after the removal, so that it runs before it.
	t.Cleanup(func() { m.run(t, "down") })
	// What the processes said is what explains a failure, on a machine nobody
	// can log in to.
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(m.run(t, "status"))
			t.Log(m.run(t, "logs", "-n", "200"))
			t.Log(crashReports(t))
		}
	})

	m.run(t, "up")
	web := instance.Ports["PORT_WEB"]
	m.get(t, web)

	m.tinker(t, _addUser)
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Fatalf("development users %q", got)
	}
	// The tests of the application empty the database they run in.
	m.run(t, "exec", "php", _artisanFile, "test")
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after the tests, development users %q", got)
	}

	if got := m.tinker(t, _askXdebug); got != "off" {
		t.Errorf("Xdebug is %s from the start", got)
	}
	before := m.servers(t)
	m.run(t, "php", "xdebug", "on")
	// Others may be using them.
	if after := m.servers(t); !maps.Equal(before, after) || len(before) != 2 {
		t.Errorf("turning Xdebug on took the servers from %v to %v", before, after)
	}
	if got := m.tinker(t, _askXdebug); got != "on" {
		t.Errorf("Xdebug is %s after turning it on", got)
	}
	m.get(t, web)

	// A project with its own flake gets the guard all the same.
	exports := m.run(t, "env", "--export", "bash", "--no-toolchain")
	for _, want := range []string{"export PHP_INI_SCAN_DIR=", "export RIG_ROOT=", "export RIG_MANAGED="} {
		if !strings.Contains(exports, want) {
			t.Errorf("--no-toolchain lacks %q", want)
		}
	}
	if strings.Contains(exports, "export PATH=") {
		t.Error("--no-toolchain exports a PATH")
	}

	checkWorktree(t, m, web)
	checkDatabase(t, m)
	checkOwnServer(t, m, filepath.Join(state, "rig"), filepath.Join(cache, "rig"))

	// Again: nothing is seeded over what is there.
	m.run(t, "up")
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after another up, development users %q", got)
	}
	checkRestart(t, m, filepath.Join(state, "rig"), filepath.Join(cache, "rig"))
}

// The main checkout's new settings restart the server it shares, also while a
// worktree keeps that one running.
func checkRestart(t *testing.T, m *machine, state, cache string) {
	t.Helper()
	m.run(t, "wt", "add", "beside")
	other := *m
	other.root = filepath.Join(filepath.Dir(m.root), "shop-beside")
	t.Cleanup(func() { other.run(t, "down") })
	change(t, m.root, "rig.toml", "", "\n[services.postgres.settings]\nmax_connections = 43\n")
	m.run(t, "lock")
	approve(t, m.root, state, cache)
	if output := m.run(t, "up"); strings.Contains(output, "--seed") {
		t.Errorf("seeded again:\n%s", output)
	}
	got := m.run(t, "db", "shell", "--", "-tAc", "show max_connections")
	if strings.TrimSpace(got) != "43" {
		t.Errorf("max_connections %q", got)
	}
}
