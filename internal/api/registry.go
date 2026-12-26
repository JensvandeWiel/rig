package api

import (
	"context"

	"github.com/JensvandeWiel/rig/internal/core"
)

var _ core.Registry = (*Registry)(nil)

// Registry is the registry of a client: it reads the database itself, and
// leaves every change to the daemon, which is its only writer.
type Registry struct {
	core.Registry

	client *Client
}

// NewRegistry returns a registry that reads from reads.
func NewRegistry(reads core.Registry, client *Client) *Registry {
	return &Registry{Registry: reads, client: client}
}

// Approve implements [core.Registry].
func (r *Registry) Approve(ctx context.Context, approval core.Approval) error {
	return r.client.post(ctx, _pathApprovals, approval)
}

// RecordEnvrc implements [core.Registry].
func (r *Registry) RecordEnvrc(ctx context.Context, projectID, hash string) error {
	return r.client.post(ctx, _pathEnvrc, envrc{ProjectID: projectID, Hash: hash})
}

// Delete implements [core.Registry].
func (r *Registry) Delete(ctx context.Context, ids ...string) error {
	return r.client.post(ctx, _pathForget, ids)
}

// Save implements [core.Registry].
func (r *Registry) Save(ctx context.Context, records ...core.Record) error {
	return r.client.post(ctx, _pathRecords, records)
}
