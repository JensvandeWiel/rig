package core_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
	"github.com/JensvandeWiel/rig/internal/core"
)

// The fakes name neither Nix nor PHP, which shows that core needs neither.
type fakeProvider struct {
	latest  string
	entered int
	// evaluated are the inputs Lock was given, each time.
	evaluated []map[string]core.Input
}

func (*fakeProvider) Name() string { return "fake" }

func (p *fakeProvider) Lock(
	_ context.Context,
	tools []core.Tool,
	previous map[string]core.Input,
) (core.ProviderLock, error) {
	p.evaluated = append(p.evaluated, previous)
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
	root     string
	id       string
	instance string
	linked   bool
	branch   string
	// copied marks a checkout as a copy that still has the original's IDs.
	copied bool
	// copies counts the separations, so that new IDs differ.
	copies int
}

func (r *fakeRepository) Find(context.Context, string) (core.Checkout, error) {
	checkout := core.Checkout{Root: r.root, CommonDir: r.root, GitDir: r.root}
	if r.linked {
		checkout.GitDir = r.root + "/worktree"
	}
	return checkout, nil
}

func (r *fakeRepository) ProjectID(context.Context, core.Checkout) (string, error) { return r.id, nil }

func (r *fakeRepository) Copied(context.Context, core.Checkout) (bool, error) { return r.copied, nil }

func (r *fakeRepository) SeparateCopy(context.Context, core.Checkout) (bool, error) {
	if !r.copied {
		return false, nil
	}
	r.id, r.instance, r.copied, r.copies = "", "", false, r.copies+1
	return true, nil
}

func (r *fakeRepository) EnsureProjectID(context.Context, core.Checkout) (string, error) {
	r.id = "project" + strings.Repeat("-copy", r.copies)
	return r.id, nil
}

func (r *fakeRepository) InstanceID(context.Context, core.Checkout) (string, error) {
	return r.instance, nil
}

func (r *fakeRepository) EnsureInstanceID(context.Context, core.Checkout) (string, error) {
	r.instance = "instance" + strings.Repeat("-copy", r.copies)
	return r.instance, nil
}

func (r *fakeRepository) Branch(context.Context, core.Checkout) (string, error) { return r.branch, nil }

func (r *fakeRepository) Trees(context.Context, core.Checkout) ([]core.Tree, error) {
	return []core.Tree{{Root: r.root, Branch: "main"}}, nil
}

func (r *fakeRepository) AddTree(_ context.Context, _ core.Checkout, path, _ string) error {
	return os.MkdirAll(path, 0o700)
}

func (r *fakeRepository) Changes(context.Context, core.Checkout) ([]string, []string, error) {
	return nil, nil, nil
}

func (r *fakeRepository) RemoveTree(context.Context, core.Checkout, string) error { return nil }

type fakeRegistry struct {
	records   map[string]core.Record
	approvals []core.Approval
	envrc     []string
	// beforeSave runs as another rig would, between a read and a save.
	beforeSave func()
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

func (r *fakeRegistry) Approvals(_ context.Context, id string) ([]core.Approval, error) {
	return slices.DeleteFunc(slices.Clone(r.approvals), func(a core.Approval) bool { return a.ProjectID != id }), nil
}

func (r *fakeRegistry) RecordEnvrc(_ context.Context, _, hash string) error {
	r.envrc = append(r.envrc, hash)
	return nil
}

func (r *fakeRegistry) Record(_ context.Context, id string) (core.Record, bool, error) {
	record, ok := r.records[id]
	return record, ok, nil
}

func (r *fakeRegistry) Delete(_ context.Context, ids ...string) error {
	for _, id := range ids {
		delete(r.records, id)
	}
	return nil
}

func (r *fakeRegistry) Instances(context.Context) ([]core.Record, error) {
	var out []core.Record
	for _, record := range r.records {
		if record.Project != "" {
			out = append(out, record)
		}
	}
	return out, nil
}

func (r *fakeRegistry) ProjectNames(context.Context) ([]string, error) {
	var names []string
	for _, record := range r.records {
		if record.Project == "" {
			names = append(names, record.Name)
		}
	}
	return names, nil
}

func (r *fakeRegistry) UsedPorts(context.Context) (map[int]bool, error) {
	used := map[int]bool{}
	for _, record := range r.records {
		for _, port := range record.Ports {
			used[port] = true
		}
	}
	return used, nil
}

func (r *fakeRegistry) Save(_ context.Context, records ...core.Record) error {
	if r.beforeSave != nil {
		r.beforeSave()
		r.beforeSave = nil
	}
	if r.records == nil {
		r.records = map[string]core.Record{}
	}
	for _, record := range records {
		// As the real one: only the root of a record that exists changes.
		if old, ok := r.records[record.ID]; ok {
			old.Root = record.Root
			record = old
		}
		r.records[record.ID] = record
	}
	return nil
}

type fakeRuntime struct{}

func (fakeRuntime) ManagedEnv() []string                         { return []string{"LISP_PORT"} }
func (fakeRuntime) Env(core.Config, core.Instance) []core.EnvVar { return nil }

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

func (fakeFramework) ManagedEnv(core.Config) []string { return []string{"DB_*"} }

func (fakeFramework) Env(_ core.Config, instance core.Instance) []core.EnvVar {
	return []core.EnvVar{{Name: "DB_DATABASE", Value: instance.Database(), Source: "web"}}
}

func (fakeFramework) Setup(core.Config) core.Setup { return core.Setup{} }

func (fakeFramework) LogSources(core.Instance) []core.LogSource { return nil }

func (fakeFramework) Tests(_ core.Config, instance core.Instance) core.TestPlan {
	return core.TestPlan{Env: []core.EnvVar{{Name: "DB_DATABASE", Value: instance.Root}}}
}

type world struct {
	app        *core.App
	provider   *fakeProvider
	repository *fakeRepository
	registry   *fakeRegistry
	root       string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		provider: &fakeProvider{latest: "one"},
		registry: &fakeRegistry{},
		root:     filepath.Join(t.TempDir(), "My Shop!"),
	}
	w.repository = &fakeRepository{root: w.root}
	if err := os.Mkdir(w.root, 0o700); err != nil {
		t.Fatal(err)
	}
	w.app = core.New(core.Deps{
		Repository: w.repository,
		Registry:   w.registry,
		Codec:      config.Codec{},
		Provider:   w.provider,
		Frameworks: []core.Framework{fakeFramework{}},
		Runtimes:   []core.Runtime{fakeRuntime{}},
		Version:    "0.2.0",
		// Every other port is taken by someone else.
		PortFree: func(port int) bool { return port%2 == 0 },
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
