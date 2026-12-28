//go:build platform

package e2e_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
)

const (
	_octaneWeb = `php artisan octane:start --server=frankenphp --host=127.0.0.1 --port=${PORT_WEB}` +
		` --admin-port=${PORT_SERVER_ADMIN} --caddyfile="${RIG_CADDYFILE}" --watch`
	// The route says what a worker of the server sees.
	_route = "\nRoute::get('/rig', fn () => (PHP_ZTS ? 'zts ' : 'nts ')." +
		"config('database.connections.pgsql.database'));\n"
	_broadcast = `\Illuminate\Support\Facades\Broadcast::driver("reverb")` +
		`->broadcast(["rig"], "ping", []); echo "sent";`
)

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

// listensOnLoopbackOnly asks the machine where the port is listened on. A
// request from outside is not enough: a firewall can hide the problem.
func listensOnLoopbackOnly(t *testing.T, port int) {
	t.Helper()
	var addresses []string
	if runtime.GOOS == "darwin" {
		out, err := (execx.Runner{}).Output(t.Context(), ".",
			"lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fn")
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(out)) {
			if name, ok := strings.CutPrefix(strings.TrimSpace(line), "n"); ok {
				addresses = append(addresses, name[:strings.LastIndex(name, ":")])
			}
		}
	} else {
		addresses = listeningInProc(t, port)
	}
	if len(addresses) == 0 {
		t.Errorf("nothing listens on port %d", port)
	}
	for _, address := range addresses {
		switch address {
		case "127.0.0.1", "[::1]":
		default:
			t.Errorf("port %d is listened on at %s", port, address)
		}
	}
}

// listeningInProc reads the listening sockets of Linux, where addresses are
// hexadecimal.
func listeningInProc(t *testing.T, port int) []string {
	t.Helper()
	const listen = "0A"
	suffix := ":" + strings.ToUpper(strconv.FormatInt(int64(port), 16))
	for len(suffix) < len(":0000") {
		suffix = ":0" + suffix[1:]
	}
	var out []string
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		file, err := os.Open(table)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) < 4 || fields[3] != listen {
				continue
			}
			address, ok := strings.CutSuffix(fields[1], suffix)
			if !ok {
				continue
			}
			switch address {
			case "0100007F", "0000000000000000FFFF00000100007F":
				address = "127.0.0.1"
			case "00000000000000000000000001000000":
				address = "[::1]"
			}
			out = append(out, address)
		}
		if err = file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// ask returns what the application answers on a path.
func ask(t *testing.T, port int, path string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil,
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
	return string(body)
}

// frankenPHPProject is a clone of the fixture that is served by Octane with
// FrankenPHP and has a Reverb server, locked and approved.
func frankenPHPProject(t *testing.T, dir string) (*machine, core.Instance) {
	t.Helper()
	state, cache := filepath.Join(dir, "state"), filepath.Join(dir, "cache")
	root := clone(t, dir)
	m := &machine{
		rig:     binary(t, dir),
		root:    root,
		environ: append(os.Environ(), "XDG_STATE_HOME="+state, "XDG_CACHE_HOME="+cache),
	}
	// Approved as it is first, so that its locked inputs may be evaluated.
	approve(t, root, filepath.Join(state, "rig"), filepath.Join(cache, "rig"))
	change(t, root, "rig.toml", `server = "artisan"`, `server = "frankenphp"`)
	change(t, root, "rig.toml", `web = "php artisan serve --no-reload --host=127.0.0.1 --port=${PORT_WEB}"`,
		"web = '"+_octaneWeb+"'\nreverb = \"php artisan reverb:start --host=127.0.0.1 --port=${PORT_REVERB}\"")
	change(t, root, "routes/web.php", "", _route)
	change(t, root, ".env.example", "BROADCAST_CONNECTION=log",
		"BROADCAST_CONNECTION=reverb\nREVERB_APP_ID=1\nREVERB_APP_KEY=key\nREVERB_APP_SECRET=secret")
	// As `octane:install` would.
	change(t, root, ".gitignore", "", "\n/public/frankenphp-worker.php\n")
	m.run(t, "lock")
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=rig", "-c", "user.email=rig@localhost", "commit", "-q", "-m", "frankenphp"},
	} {
		if _, err := (execx.Runner{}).Output(t.Context(), root, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	return m, approve(t, root, filepath.Join(state, "rig"), filepath.Join(cache, "rig"))
}

// With FrankenPHP, two instances run at once, each with its own data, and
// listen on loopback only.
func TestFrankenPHPServesEachCheckoutItsOwnData(t *testing.T) {
	// Not parallel: it needs the machine for minutes.
	dir, err := os.MkdirTemp("/tmp", "rig-franken-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			t.Log(removeErr)
		}
	})
	m, instance := frankenPHPProject(t, dir)
	t.Cleanup(func() { m.run(t, "down") })
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(m.run(t, "status"))
			t.Log(m.run(t, "logs", "-n", "200"))
		}
	})

	m.run(t, "up")
	web := instance.Ports["PORT_WEB"]
	m.get(t, web)
	if got := ask(t, web, "/rig"); got != "zts shop" {
		t.Errorf("the main checkout answers %.500q", got)
	}
	for _, name := range []string{"PORT_WEB", "PORT_SERVER_ADMIN", "PORT_REVERB"} {
		listensOnLoopbackOnly(t, instance.Ports[name])
	}
	if got := m.tinker(t, _broadcast); got != "sent" {
		t.Errorf("broadcasting: %q", got)
	}
	if got := m.tinker(t, `echo PHP_ZTS ? "zts" : "nts";`); got != "zts" {
		t.Errorf("the CLI is %s", got)
	}

	m.run(t, "wt", "add", "feature/billing")
	other := &machine{rig: m.rig, root: filepath.Join(filepath.Dir(m.root), "shop-billing"), environ: m.environ}
	t.Cleanup(func() {
		if _, statErr := os.Stat(other.root); statErr == nil {
			other.run(t, "down")
		}
	})
	listed := m.run(t, "wt", "ls", "--json")
	otherWeb := webPort(t, listed, "billing")
	if got := ask(t, otherWeb, "/rig"); got != "zts shop__billing" {
		t.Errorf("the worktree answers %.500q", got)
	}
	if got := ask(t, web, "/rig"); got != "zts shop" {
		t.Errorf("beside the worktree, the main checkout answers %.500q", got)
	}

	m.tinker(t, _addUser)
	m.run(t, "exec", "php", _artisanFile, "test")
	if got := m.tinker(t, _listUsers); got != _allUsers {
		t.Errorf("after the tests, development users %q", got)
	}
	// The worker script that Octane made does not count as a change.
	other.run(t, "down")
	m.run(t, "wt", "rm", "billing")
}

// webPort reads the port of a worktree from what `wt ls --json` says.
func webPort(t *testing.T, listed, slug string) int {
	t.Helper()
	var trees []core.Listed
	if err := json.Unmarshal([]byte(listed), &trees); err != nil {
		t.Fatal(err)
	}
	for _, tree := range trees {
		if tree.Slug == slug {
			return tree.WebPort
		}
	}
	t.Fatalf("no worktree %q in %s", slug, listed)
	return 0
}
