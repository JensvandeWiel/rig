package service_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/execx"
	"github.com/JensvandeWiel/rig/internal/service"
)

// toolchain stands for a locked one, with tools that are never run.
func toolchain(t *testing.T, tools ...string) core.Environment {
	t.Helper()
	dir := t.TempDir()
	for _, name := range tools {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return core.Environment{Path: []string{dir}}
}

func instance() core.Instance {
	return core.Instance{
		Name:    "shop",
		Ports:   map[string]int{"postgres": 20000, "valkey": 20001},
		Secrets: map[string]string{core.RoleAdmin: "a", core.SecretValkey: "v"},
	}
}

func TestProtectedSettingsAreRefused(t *testing.T) {
	t.Parallel()
	tests := map[core.ServiceDriver][]string{
		service.Postgres{}: {
			"port", "Listen_Addresses", "data_directory", "hba_file", "ssl_cert_file", "archive_command",
			"shared_preload_libraries", "unix_socket_directories", "include", "log_directory", "a = 1\nport",
		},
		service.Valkey{}: {
			"port", "bind", "dir", "requirepass", "loadmodule", "rename-command", "logfile", "tls-port",
			"appenddirname", "enable-module-command", "Include", "maxmemory 1\nloadmodule",
		},
	}
	for driver, names := range tests {
		for _, name := range names {
			if err := driver.CheckSettings(map[string]any{name: "x"}); core.CodeOf(err) != core.CodeConfig {
				t.Errorf("%s %q: got %v", driver.Kind(), name, err)
			}
		}
		for _, value := range []any{"a\nb", []any{"a"}} {
			err := driver.CheckSettings(map[string]any{"fine": value})
			if core.CodeOf(err) != core.CodeConfig {
				t.Errorf("%s %q: got %v", driver.Kind(), value, err)
			}
		}
	}
	for driver, names := range map[core.ServiceDriver][]string{
		service.Postgres{}: {"log_min_duration_statement", "work_mem", "log_statement"},
		service.Valkey{}:   {"maxmemory", "maxmemory-policy", "appendonly", "loglevel", "save"},
	} {
		for _, name := range names {
			if err := driver.CheckSettings(map[string]any{name: 1}); err != nil {
				t.Errorf("%s %q: %v", driver.Kind(), name, err)
			}
		}
	}
}

func TestConfigurationEndsWithWhatRigDecides(t *testing.T) {
	t.Parallel()
	server := core.ServiceInstance{
		Dir:       filepath.Join(t.TempDir(), "valkey"),
		Service:   core.Service{Settings: map[string]any{"maxmemory": "256mb", "appendonly": true}},
		Toolchain: toolchain(t, "valkey-server"),
	}
	spec, err := service.Valkey{}.Prepare(t.Context(), server, instance())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(server.Dir, "valkey.conf")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"appendonly yes\nmaxmemory 256mb\nrename-command ", "rename-command CONFIG \"\"\n",
		"bind 127.0.0.1\nport 20001\n", "requirepass v\n",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("lacks %q:\n%s", want, data)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the password can be read: %v %v", info, err)
	}
	if len(spec.Args) != 2 || spec.Args[1] != path {
		t.Errorf("runs %v", spec.Args)
	}
}

func TestOnlyTheToolchainsServersRun(t *testing.T) {
	t.Parallel()
	server := core.ServiceInstance{Dir: t.TempDir(), Toolchain: toolchain(t)}
	for _, driver := range []core.ServiceDriver{service.Postgres{Runner: execx.Runner{}}, service.Valkey{}} {
		_, err := driver.Prepare(t.Context(), server, instance())
		if err == nil || !strings.Contains(err.Error(), "toolchain has no") {
			t.Errorf("%s: got %v", driver.Kind(), err)
		}
		if _, err = driver.Prepare(t.Context(), server, core.Instance{}); err == nil {
			t.Errorf("%s: an instance without a port was accepted", driver.Kind())
		}
	}
}

func TestCreateSQLite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// An empty file counts as a new one; one with data does not.
	for _, step := range []struct {
		write string
		want  bool
	}{{want: true}, {want: true}, {write: "data", want: false}} {
		if step.write != "" {
			path := filepath.Join(root, "database", "database.sqlite")
			if err := os.WriteFile(path, []byte(step.write), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		empty, err := service.CreateSQLite(root)
		if err != nil || empty != step.want {
			t.Errorf("after %q: empty=%t, want %t, %v", step.write, empty, step.want, err)
		}
	}
	// A link must not lead the file out of the project.
	outside, linked := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(linked, "database")); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateSQLite(linked); err == nil {
		t.Error("a file was made outside the project")
	}
}
