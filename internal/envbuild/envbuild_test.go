package envbuild_test

import (
	"slices"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/envbuild"
)

func env() core.Environment {
	return core.Environment{Path: []string{"/a", "/b"}, Vars: map[string]string{"X": "it's $HOME"}}
}

func TestMerge(t *testing.T) {
	t.Parallel()
	got := envbuild.Merge([]string{"PATH=/usr/bin", "X=old", "HOME=/h"}, env())
	want := []string{"HOME=/h", "PATH=/a:/b:/usr/bin", "X=it's $HOME"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExport(t *testing.T) {
	t.Parallel()
	const want = "export X='it'\\''s $HOME'\nexport PATH='/a:/b'\"${PATH:+:$PATH}\"\n"
	if got := envbuild.Export(env()); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
