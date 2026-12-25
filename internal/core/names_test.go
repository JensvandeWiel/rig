package core_test

import (
	"os"
	"path/filepath"
	"testing"
)

// Every server has a database with these names, which no project may take over.
func TestAProjectMayNotTakeAServersDatabase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.root = filepath.Join(t.TempDir(), "template1")
	w.repository.root = w.root
	if err := os.Mkdir(w.root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := w.app.Init(t.Context(), w.root); err != nil {
		t.Fatal(err)
	}
	w.approve(t)
	instance, err := w.app.Provision(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if instance.Database() != "template1_2" {
		t.Errorf("the database is %q", instance.Database())
	}
}
