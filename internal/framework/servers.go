package framework

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.ProcessPreparer = Laravel{}

const (
	_portReverb = "PORT_REVERB"
	_frankenphp = "frankenphp"

	// _caddyfile is the variable that names rig's copy of Octane's Caddyfile.
	_caddyfile = "RIG_CADDYFILE"
	// _octaneCaddyfile is where Octane has the one it would use.
	_octaneCaddyfile = "vendor/laravel/octane/src/Commands/stubs/Caddyfile"

	_octaneCommand = "php artisan octane:start --server=frankenphp --host=127.0.0.1 --port=${PORT_WEB}" +
		" --admin-port=${PORT_SERVER_ADMIN} --caddyfile=\"${" + _caddyfile + "}\" --watch"
	_reverbCommand = "php artisan reverb:start --host=127.0.0.1 --port=${" + _portReverb + "}"

	_dirPerm  = 0o700
	_filePerm = 0o600
)

// reverbNames are where the application, the browser and the server itself
// find a Reverb server. Its app ID, key and secret stay the project's own.
func reverbNames() []string {
	return []string{
		"REVERB_HOST", "REVERB_PORT", "REVERB_SCHEME", "REVERB_SERVER_HOST", "REVERB_SERVER_PORT",
		"VITE_REVERB_HOST", "VITE_REVERB_PORT", "VITE_REVERB_SCHEME",
	}
}

// usesReverb reports whether a command of rig.toml asks for Reverb's port.
func usesReverb(cfg core.Config) bool {
	for _, commands := range []map[string]string{cfg.Processes, cfg.Commands} {
		for _, command := range commands {
			if strings.Contains(command, "${"+_portReverb+"}") {
				return true
			}
		}
	}
	return false
}

func reverbEnv(port int, set func(name, value string)) {
	for _, name := range reverbNames() {
		switch {
		case strings.HasSuffix(name, "_PORT"):
			set(name, strconv.Itoa(port))
		case strings.HasSuffix(name, "_HOST"):
			set(name, "127.0.0.1")
		default:
			// HTTPS comes with the proxy.
			set(name, "http")
		}
	}
}

// servers adds the processes of Octane with FrankenPHP and of Reverb, for a
// project that uses them.
func servers(dir string, env map[string]string, cfg *core.Config) error {
	data, err := readOptional(dir, "composer.json")
	if err != nil || data == nil {
		return err
	}
	var composer struct {
		Require map[string]string `json:"require"`
	}
	if err = json.Unmarshal(data, &composer); err != nil {
		return core.ConfigErrorf("composer.json is not valid JSON: %v", err)
	}
	if _, ok := composer.Require["laravel/reverb"]; ok {
		cfg.Processes["reverb"] = _reverbCommand
	}
	_, octane := composer.Require["laravel/octane"]
	if section := cfg.Sections[_php]; section != nil && octane && env["OCTANE_SERVER"] == _frankenphp {
		section["server"] = _frankenphp
		cfg.Processes["web"] = _octaneCommand
	}
	return nil
}

// PrepareProcess implements [core.ProcessPreparer]. Octane does not restrict
// where FrankenPHP listens, so it gets a copy of its own Caddyfile that does,
// and Caddy gets directories of the instance's own.
func (Laravel) PrepareProcess(request core.ProcessRequest) ([]string, error) {
	served := request.Config.Sections[_php]["server"] == _frankenphp
	if !served || !strings.Contains(request.Command, "octane:") {
		return nil, nil
	}
	if !passesCaddyfile(request.Command) {
		return nil, core.ConfigErrorf("the command %q would let FrankenPHP listen on every address: add"+
			" --caddyfile=\"${%s}\"", request.Command, _caddyfile)
	}
	// Without it on PATH, Octane offers to download one.
	found := slices.ContainsFunc(request.Toolchain.Path, func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, _frankenphp))
		return err == nil
	})
	if !found {
		return nil, errors.New("the toolchain has no frankenphp")
	}
	caddyfile, err := loopbackCaddyfile(request.Root)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(request.StateDir, "caddy")
	config, data := filepath.Join(dir, "config"), filepath.Join(dir, "data")
	for _, made := range []string{config, data} {
		if err = os.MkdirAll(made, _dirPerm); err != nil {
			return nil, fmt.Errorf("create Caddy's directory: %w", err)
		}
	}
	path := filepath.Join(dir, "Caddyfile")
	if err = os.WriteFile(path, caddyfile, _filePerm); err != nil {
		return nil, fmt.Errorf("write the Caddyfile: %w", err)
	}
	return []string{_caddyfile + "=" + path, "XDG_CONFIG_HOME=" + config, "XDG_DATA_HOME=" + data}, nil
}

// passesCaddyfile reports whether the command gives Octane rig's Caddyfile, and
// no other: naming the variable in a comment does not.
func passesCaddyfile(command string) bool {
	code := regexp.MustCompile(`(^|\s)#.*`).ReplaceAllString(command, "")
	given := regexp.MustCompile(`--caddyfile[= ]("\$\{?` + _caddyfile + `\}?"|\$\{?` + _caddyfile + `\}?)(\s|;|$)`)
	return strings.Count(code, "--caddyfile") == 1 && given.MatchString(code)
}

// decidesAddresses reports whether a line of a Caddyfile says where to listen,
// or brings in or writes files, which would undo what rig adds to it.
func decidesAddresses(line string) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "bind", "default_bind", "import", "output":
		return true
	case "admin":
		return strings.Join(fields[1:], " ") != "{$CADDY_SERVER_ADMIN_HOST}:{$CADDY_SERVER_ADMIN_PORT}"
	}
	return false
}

// loopbackCaddyfile is the Caddyfile of the installed Octane, with loopback as
// the only address to listen on.
func loopbackCaddyfile(root string) ([]byte, error) {
	// What a dependency brings: it may be anything.
	data, err := readOptional(root, filepath.FromSlash(_octaneCaddyfile))
	if err != nil {
		return nil, fmt.Errorf("read Octane's Caddyfile: %w", err)
	}
	if data == nil {
		return nil, core.ConfigErrorf("php.server is frankenphp, but Octane is not installed:" +
			" run `composer require laravel/octane`")
	}
	// The global options are the first block, without a name.
	rest, ok := strings.CutPrefix(string(data), "{\n")
	if !ok || slices.ContainsFunc(strings.Split(rest, "\n"), decidesAddresses) {
		return nil, errors.New("rig does not know this version of Octane's Caddyfile: " + _octaneCaddyfile)
	}
	return []byte("{\n\tdefault_bind 127.0.0.1\n" + rest), nil
}
