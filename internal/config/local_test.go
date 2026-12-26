package config_test

import (
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
)

func TestSetLocalKeepsWhatTheUserWrote(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ before, after string }{
		{"", "[php]\nxdebug = true\n"},
		{"# mine\n", "# mine\n\n[php]\nxdebug = true\n"},
		{"# mine\n[php] # php\n  xdebug = false # off\n", "# mine\n[php] # php\n  xdebug = true # off\n"},
		{"[php]\n# nothing yet\n", "[php]\nxdebug = true\n# nothing yet\n"},
	} {
		got, err := config.Codec{}.SetLocal([]byte(test.before), "php", core.Section{"xdebug": true})
		if err != nil || string(got) != test.after {
			t.Errorf("%q became %q, %v, want %q", test.before, got, err, test.after)
		}
	}
	// Written so that changing one line would not do.
	for _, before := range []string{"php.xdebug = false\n", "php = { xdebug = false }\n"} {
		got, err := config.Codec{}.SetLocal([]byte(before), "php", core.Section{"xdebug": true})
		if core.CodeOf(err) != core.CodeConfig {
			t.Errorf("%q became %q, %v", before, got, err)
		}
	}
}
