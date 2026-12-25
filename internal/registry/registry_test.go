package registry_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
	"github.com/JensvandeWiel/rig/internal/registry"
)

func TestReadingCreatesNothing(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", "registry.db")
	r := registry.New(path)
	approved, err := r.Approved(t.Context(), "p", "h")
	if err != nil || approved {
		t.Fatal(approved, err)
	}
	if _, found, latestErr := r.Latest(t.Context(), "p"); latestErr != nil || found {
		t.Fatal(found, latestErr)
	}
	if _, err = os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Errorf("reading created the state directory: %v", err)
	}
}

func TestApprovals(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", "registry.db")
	r := registry.New(path)
	approve := func(hash string, second int64) {
		t.Helper()
		err := r.Approve(t.Context(), core.Approval{
			ProjectID: "p", Hash: hash, Config: []byte("c" + hash), Lock: []byte("l"), At: time.Unix(second, 0),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	approve("one", 1)
	approve("two", 2)
	approve("one", 3)

	for _, hash := range []string{"one", "two"} {
		approved, err := r.Approved(t.Context(), "p", hash)
		if err != nil || !approved {
			t.Errorf("%s: %t %v", hash, approved, err)
		}
	}
	if other, err := r.Approved(t.Context(), "q", "one"); err != nil || other {
		t.Errorf("another project: %t %v", other, err)
	}
	latest, found, err := r.Latest(t.Context(), "p")
	if err != nil || !found || latest.Hash != "one" || string(latest.Config) != "cone" {
		t.Errorf("latest %+v %t %v", latest, found, err)
	}
	if err = r.RecordEnvrc(t.Context(), "p", "h"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != fs.FileMode(0o600) {
		t.Errorf("mode %v", info.Mode())
	}
}
