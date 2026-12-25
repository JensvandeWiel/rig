package core_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
)

// The fakes name neither Nix nor PHP, which shows that core needs neither.
type fakeProvider struct {
	latest  string
	entered int
}

func (*fakeProvider) Name() string { return "fake" }

func (p *fakeProvider) Lock(
	_ context.Context,
	tools []core.Tool,
	previous map[string]core.Input,
) (core.ProviderLock, error) {
	inputs := previous
	if inputs == nil {
		inputs = map[string]core.Input{"source": {Rev: p.latest}}
	}
	return core.ProviderLock{Inputs: inputs, Tools: tools}, nil
}

func (p *fakeProvider) Environment(context.Context, core.ProviderLock) (core.Environment, error) {
	p.entered++
	return core.Environment{Path: []string{"/fake/bin"}}, nil
}

type fakeRepository struct {
	root string
	id   string
}

func (r *fakeRepository) Find(context.Context, string) (core.Checkout, error) {
	return core.Checkout{Root: r.root, CommonDir: r.root}, nil
}

func (r *fakeRepository) ProjectID(context.Context, core.Checkout) (string, error) { return r.id, nil }

func (r *fakeRepository) EnsureProjectID(context.Context, core.Checkout) (string, error) {
	r.id = "project"
	return r.id, nil
}

type fakeRegistry struct {
	approvals []core.Approval
	envrc     []string
}

func (r *fakeRegistry) Approved(_ context.Context, id, hash string) (bool, error) {
	return slices.ContainsFunc(r.approvals, func(a core.Approval) bool {
		return a.ProjectID == id && a.Hash == hash
	}), nil
}

func (r *fakeRegistry) Latest(context.Context, string) (core.Approval, bool, error) {
	if len(r.approvals) == 0 {
		return core.Approval{}, false, nil
	}
	return r.approvals[len(r.approvals)-1], true, nil
}

func (r *fakeRegistry) Approve(_ context.Context, a core.Approval) error {
	r.approvals = append(r.approvals, a)
	return nil
}

func (r *fakeRegistry) RecordEnvrc(_ context.Context, _, hash string) error {
	r.envrc = append(r.envrc, hash)
	return nil
}

type fakeRuntime struct{}

func (fakeRuntime) Name() string { return "lisp" }

func (fakeRuntime) Schema() core.ConfigSchema {
	return core.ConfigSchema{
		Section:      "lisp",
		Tools:        []string{"sbcl"},
		ProtectedEnv: []string{"LISP_HOME"},
		Validate:     func(core.Config) error { return nil },
	}
}

func (fakeRuntime) Toolchain(cfg core.Config) ([]core.Tool, error) {
	return []core.Tool{{Name: "sbcl", Version: cfg.Toolchain["sbcl"]}}, nil
}

func (fakeRuntime) Configure(_ context.Context, _ string, cfg *core.Config) error {
	cfg.Toolchain["sbcl"] = "2"
	return nil
}

type fakeFramework struct{}

func (fakeFramework) Name() string                                 { return "web" }
func (fakeFramework) Detect(context.Context, string) (bool, error) { return true, nil }
func (fakeFramework) Runtimes() []string                           { return []string{"lisp"} }

func (fakeFramework) Configure(context.Context, string, *core.Config, core.ScriptRunner) error {
	return nil
}

type world struct {
	app      *core.App
	provider *fakeProvider
	registry *fakeRegistry
	root     string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		provider: &fakeProvider{latest: "one"},
		registry: &fakeRegistry{},
		root:     filepath.Join(t.TempDir(), "My Shop!"),
	}
	if err := os.Mkdir(w.root, 0o700); err != nil {
		t.Fatal(err)
	}
	w.app = core.New(core.Deps{
		Repository: &fakeRepository{root: w.root},
		Registry:   w.registry,
		Codec:      config.Codec{},
		Provider:   w.provider,
		Frameworks: []core.Framework{fakeFramework{}},
		Runtimes:   []core.Runtime{fakeRuntime{}},
		Version:    "0.2.0",
	})
	return w
}

// initialised returns a world in which init has run.
func initialised(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	if _, err := w.app.Init(t.Context(), w.root); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) approve(t *testing.T) {
	t.Helper()
	review, err := w.app.Review(t.Context(), w.root)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.app.Approve(t.Context(), review); err != nil {
		t.Fatal(err)
	}
}

func (w *world) read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(w.root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (w *world) replace(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(w.root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
