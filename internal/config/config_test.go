package config_test

import (
	"reflect"
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
)

const _example = `schema = 1
name = "shop"
framework = "laravel"

[toolchain]
php = "8.4"

[services.postgres]
version = "18"
extensions = ["pg_trgm", "vector"]
[services.postgres.settings]
log_min_duration_statement = 200
[services.mailpit]

[php]
server = "artisan"
[php.ini]
memory_limit = "512M"

[env.vars]
FEATURE_X = "a < b"
`

func TestConfigSurvivesEncoding(t *testing.T) {
	t.Parallel()
	codec := config.Codec{}
	first, err := codec.DecodeConfig([]byte(_example))
	if err != nil {
		t.Fatal(err)
	}
	if first.Env.Mode != core.EnvProcess || first.Test != core.TestService {
		t.Errorf("defaults are missing: %q %q", first.Env.Mode, first.Test)
	}
	if first.Services[core.ServicePostgres].Version != "18" || first.Sections["php"]["server"] != "artisan" {
		t.Errorf("decoded %+v", first)
	}
	data, err := codec.EncodeConfig(first)
	if err != nil {
		t.Fatal(err)
	}
	second, err := codec.DecodeConfig(data)
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	// Maps that are empty are left out, and come back as nil.
	second.Processes, second.Commands = first.Processes, first.Commands
	if !reflect.DeepEqual(first, second) {
		t.Errorf("got %+v\nwant %+v\nfrom\n%s", second, first, data)
	}
}

func TestUnknownKeysAreErrors(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"top level":     `colour = "red"`,
		"in a table":    "[env]\nmod = \"file\"",
		"service":       "[services.redis]",
		"service field": "[services.valkey]\nport = 1",
		"not TOML":      "[",
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Codec{}.DecodeConfig([]byte(data))
			if core.CodeOf(err) != core.CodeConfig {
				t.Errorf("got %v, want a config error", err)
			}
		})
	}
}

func TestLockIsStrict(t *testing.T) {
	t.Parallel()
	for _, data := range []string{`{"version":2}`, `{"version":1,"extra":true}`, `{`} {
		if _, err := (config.Codec{}).DecodeLock([]byte(data)); core.CodeOf(err) != core.CodeConfig {
			t.Errorf("%s: got %v", data, err)
		}
	}
}
