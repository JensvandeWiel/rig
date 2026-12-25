package registry_test

import (
	"database/sql"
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

func TestRecords(t *testing.T) {
	t.Parallel()
	r := registry.New(filepath.Join(t.TempDir(), "registry.db"))
	project := core.Record{ID: "p", Name: "shop", Secrets: map[string]string{"rig_dev": "one"}}
	instance := core.Record{ID: "i", Project: "p", Root: "/a", Ports: map[string]int{"PORT_WEB": 20000}}
	if err := r.Save(t.Context(), project, instance); err != nil {
		t.Fatal(err)
	}
	// Saving again moves the root but never changes a port or a secret.
	project.Secrets["rig_dev"] = "two"
	instance.Root, instance.Ports["PORT_WEB"] = "/b", 20001
	if err := r.Save(t.Context(), project, instance); err != nil {
		t.Fatal(err)
	}
	got, found, err := r.Record(t.Context(), "i")
	if err != nil || !found || got.Root != "/b" || got.Ports["PORT_WEB"] != 20000 || got.Project != "p" {
		t.Errorf("instance %+v %t %v", got, found, err)
	}
	got, _, err = r.Record(t.Context(), "p")
	if err != nil || got.Secrets["rig_dev"] != "one" {
		t.Errorf("project %+v %v", got, err)
	}
	ports, err := r.UsedPorts(t.Context())
	if err != nil || !ports[20000] || len(ports) != 1 {
		t.Errorf("ports %v %v", ports, err)
	}

	// A taken port or project name fails, and stores nothing of the save.
	for name, record := range map[string]core.Record{
		"port": {ID: "j", Project: "p", Ports: map[string]int{"PORT_WEB": 20000}},
		"name": {ID: "q", Name: "shop"},
	} {
		if err = r.Save(t.Context(), record); err == nil {
			t.Errorf("a taken %s was accepted", name)
		}
		if _, stored, readErr := r.Record(t.Context(), record.ID); readErr != nil || stored {
			t.Errorf("%s: stored=%t %v", name, stored, readErr)
		}
	}
	names, err := r.ProjectNames(t.Context())
	if err != nil || len(names) != 1 {
		t.Errorf("names %v %v", names, err)
	}
}

// A registry of an older rig lacks tables that reading needs.
func TestReadingUpgradesAnOlderRegistry(t *testing.T) {
	t.Parallel()
	first, err := os.ReadFile(filepath.Join("migrations", "0001_approvals.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"the first version":       string(first) + "PRAGMA user_version = 1;",
		"an interrupted creation": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := registry.New(olderRegistry(t, script))
			if _, found, readErr := r.Record(t.Context(), "i"); readErr != nil || found {
				t.Errorf("found=%t, %v", found, readErr)
			}
			if _, readErr := r.Approved(t.Context(), "p", "h"); readErr != nil {
				t.Error(readErr)
			}
		})
	}
}

// olderRegistry makes a database with script, or an empty file without one.
func olderRegistry(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "registry.db")
	if script == "" {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := db.ExecContext(t.Context(), script)
	if closeErr := db.Close(); execErr != nil || closeErr != nil {
		t.Fatal(execErr, closeErr)
	}
	return path
}

// Provisioning again saves what is there already.
func TestSavingTheSameTwice(t *testing.T) {
	t.Parallel()
	r := registry.New(filepath.Join(t.TempDir(), "registry.db"))
	records := []core.Record{
		{ID: "p", Name: "shop", Ports: map[string]int{"postgres-18": 20000}, Secrets: map[string]string{"a": "b"}},
		{ID: "i", Project: "p", Root: "/a", Ports: map[string]int{"PORT_WEB": 20001}},
	}
	for range 2 {
		if err := r.Save(t.Context(), records...); err != nil {
			t.Fatal(err)
		}
	}
}
