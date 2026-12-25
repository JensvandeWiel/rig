package envbuild_test

import (
	"slices"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
)

func env() core.Resolved {
	return core.Resolved{
		Toolchain: core.Environment{Path: []string{"/a", "/b"}},
		Mode:      core.EnvProcess,
		Variables: []core.EnvVar{{Name: "X", Value: "it's $HOME"}},
		Managed:   []string{"DB_*"},
	}
}

func TestMerge(t *testing.T) {
	t.Parallel()
	got := envbuild.Merge([]string{"PATH=/usr/bin", "X=old", "HOME=/h", "DB_HOST=stale"}, env())
	want := []string{"HOME=/h", "PATH=/a:/b:/usr/bin", "X=it's $HOME"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Only process mode injects. In every mode a stale value is taken away.
func TestOtherModesInjectNothing(t *testing.T) {
	t.Parallel()
	for _, mode := range []core.EnvMode{core.EnvFile, core.EnvOff} {
		resolved := env()
		resolved.Mode, resolved.Toolchain = mode, core.Environment{}
		got := envbuild.Merge([]string{"DB_HOST=stale", "HOME=/h"}, resolved)
		if !slices.Equal(got, []string{"HOME=/h"}) {
			t.Errorf("%s: %q", mode, got)
		}
	}
}

func TestExport(t *testing.T) {
	t.Parallel()
	const want = "unset DB_HOST\nexport X='it'\\''s $HOME'\nexport PATH='/a:/b'\"${PATH:+:$PATH}\"\n"
	if got := envbuild.Export([]string{"DB_HOST=stale", "HOME=/h"}, env()); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCleanKeepsNoSecrets(t *testing.T) {
	t.Parallel()
	kept := []string{"HOME=/h", "LC_CTYPE=UTF-8", "TZ=UTC", "https_proxy=http://proxy"}
	got := envbuild.Clean(append([]string{"API_TOKEN=x", "TMPDIR=/t", "DB_PASSWORD=x"}, kept...))
	if !slices.Equal(got, kept) {
		t.Errorf("got %q", got)
	}
}
