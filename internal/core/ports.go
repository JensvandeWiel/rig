package core

import (
	"context"
	"time"
)

// Tool is one thing a toolchain needs. It names no provider's packages.
type Tool struct {
	Name       string   `json:"name"`
	Version    string   `json:"version,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
}

// ConfigSchema is what a runtime accepts in rig.toml.
type ConfigSchema struct {
	// Section is the name of the runtime's own table.
	Section string
	// Tools are the keys of [toolchain] the runtime owns.
	Tools []string
	// ProtectedEnv are variables env.vars may not set.
	ProtectedEnv []string
	// Validate checks the runtime's section and tools.
	Validate func(Config) error
	// ValidateLocal checks the runtime's section of rig.local.toml. Without it
	// the file may not have one.
	ValidateLocal func(Section) error
}

// Runtime is a language toolchain.
type Runtime interface {
	Name() string
	Schema() ConfigSchema
	// Toolchain lists the tools cfg needs.
	Toolchain(cfg Config) ([]Tool, error)
	// Configure fills cfg with what it detects in dir.
	Configure(ctx context.Context, dir string, cfg *Config) error
	// ManagedEnv lists the variables the runtime owns, see [Resolved].
	ManagedEnv() []string
	// Env is what the runtime sets for an instance.
	Env(cfg Config, instance Instance) []EnvVar
}

// ScriptRunner writes the command that runs a package script.
type ScriptRunner interface {
	RunScript(cfg Config, script string, args ...string) string
}

// Framework is a web framework and the runtimes it needs.
type Framework interface {
	Name() string
	Detect(ctx context.Context, dir string) (bool, error)
	Runtimes() []string
	// Configure fills cfg with what it detects in dir, after the runtimes did.
	Configure(ctx context.Context, dir string, cfg *Config, scripts ScriptRunner) error
	// ManagedEnv lists the variables the framework owns, see [Resolved].
	ManagedEnv(cfg Config) []string
	// Env is what the framework sets for an instance.
	Env(cfg Config, instance Instance) []EnvVar
	// Setup says what has to happen before the processes can run.
	Setup(cfg Config) Setup
	// LogSources lists the log files the application writes itself.
	LogSources(instance Instance) []LogSource
	// Tests says how to tell a test run and what keeps it away from
	// development data. An instance that is not provisioned has only a root.
	Tests(cfg Config, instance Instance) TestPlan
}

// Input is a pinned source a provider builds from.
type Input struct {
	Type         string `json:"type"`
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	Rev          string `json:"rev"`
	NarHash      string `json:"narHash"`
	LastModified int64  `json:"lastModified"`
}

// Package is the resolved form of one tool on one system.
type Package struct {
	Version   string `json:"version"`
	StorePath string `json:"storePath"`
}

// ProviderLock is what one provider pins.
type ProviderLock struct {
	Inputs map[string]Input `json:"inputs"`
	Tools  []Tool           `json:"tools"`
	// Systems maps a system to the packages of each tool.
	Systems map[string]map[string]Package `json:"systems"`
}

// Environment is what a locked toolchain adds to a process.
type Environment struct {
	// Path lists directories to put in front of PATH.
	Path []string `json:"path"`
	// Vars are other variables to set.
	Vars map[string]string `json:"vars,omitempty"`
}

// Provider supplies toolchains.
type Provider interface {
	Name() string
	// Lock pins tools. Inputs of previous are kept; without them it pins the latest.
	Lock(ctx context.Context, tools []Tool, previous map[string]Input) (ProviderLock, error)
	// Environment returns the environment of a lock, building it if needed.
	Environment(ctx context.Context, lock ProviderLock) (Environment, error)
}

// Checkout is one checkout of a project.
type Checkout struct {
	// Root is the top directory of the checkout.
	Root string
	// CommonDir is the git directory all checkouts of the project share.
	CommonDir string
	// GitDir is the git directory of this checkout.
	GitDir string
}

// Linked reports whether the checkout is a worktree added to another one.
func (c Checkout) Linked() bool { return c.GitDir != c.CommonDir }

// Repository finds checkouts and names projects.
type Repository interface {
	Find(ctx context.Context, dir string) (Checkout, error)
	// ProjectID returns the ID of the project, or "" when it has none yet.
	ProjectID(ctx context.Context, checkout Checkout) (string, error)
	// EnsureProjectID returns the ID, creating it first when needed.
	EnsureProjectID(ctx context.Context, checkout Checkout) (string, error)
	// InstanceID returns the ID of the checkout, or "" when it has none yet.
	InstanceID(ctx context.Context, checkout Checkout) (string, error)
	// EnsureInstanceID returns the ID, creating it first when needed.
	EnsureInstanceID(ctx context.Context, checkout Checkout) (string, error)
	// Copied reports whether the checkout still has the IDs of one that it was
	// copied from.
	Copied(ctx context.Context, checkout Checkout) (bool, error)
	// SeparateCopy removes the IDs from a checkout that was copied, with them,
	// from one that still exists. It reports whether it did.
	SeparateCopy(ctx context.Context, checkout Checkout) (bool, error)
	// Branch returns the branch of the checkout, or "" for a detached HEAD.
	Branch(ctx context.Context, checkout Checkout) (string, error)
	// Trees lists the working trees of the repository, the main one first.
	Trees(ctx context.Context, checkout Checkout) ([]Tree, error)
	// AddTree makes a working tree at path for branch, which is made from HEAD
	// when neither this repository nor a remote has it.
	AddTree(ctx context.Context, checkout Checkout, path, branch string) error
	// Changes lists the files of the checkout that differ from its commit, and
	// those git does not know and does not ignore.
	Changes(ctx context.Context, checkout Checkout) ([]string, []string, error)
	// RemoveTree removes the working tree at path, with whatever is in it.
	RemoveTree(ctx context.Context, checkout Checkout, path string) error
}

// Approval is configuration a human accepted.
type Approval struct {
	ProjectID string
	Hash      string
	Config    []byte
	Lock      []byte
	At        time.Time
}

// Registry remembers approvals.
type Registry interface {
	Approved(ctx context.Context, projectID, hash string) (bool, error)
	// Latest returns the newest approval of a project; false when there is none.
	Latest(ctx context.Context, projectID string) (Approval, bool, error)
	Approve(ctx context.Context, approval Approval) error
	// Approvals returns every approval of a project.
	Approvals(ctx context.Context, projectID string) ([]Approval, error)
	// RecordEnvrc remembers an .envrc that rig wrote.
	RecordEnvrc(ctx context.Context, projectID, hash string) error
	// Instances returns the records of every instance.
	Instances(ctx context.Context) ([]Record, error)
	// Record returns a project or instance; false when it is not known.
	Record(ctx context.Context, id string) (Record, bool, error)
	ProjectNames(ctx context.Context) ([]string, error)
	UsedPorts(ctx context.Context) (map[int]bool, error)
	// Save stores all records or none. A port or a project name that another
	// record has is an error.
	Save(ctx context.Context, records ...Record) error
	// Delete forgets projects or instances, with their ports and secrets.
	Delete(ctx context.Context, ids ...string) error
}

// Codec reads and writes rig.toml and rig.lock.
type Codec interface {
	DecodeConfig(data []byte) (Config, error)
	EncodeConfig(cfg Config) ([]byte, error)
	DecodeLock(data []byte) (Lock, error)
	EncodeLock(lock Lock) ([]byte, error)
	// DecodeLocal and SetLocal are for rig.local.toml, which has only the
	// sections of runtimes.
	DecodeLocal(data []byte) (map[string]Section, error)
	// SetLocal returns data with values set in a section, and everything else
	// as the user wrote it.
	SetLocal(data []byte, section string, values Section) ([]byte, error)
}
