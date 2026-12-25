package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// LockResult says what [App.Lock] did.
type LockResult struct {
	Changed bool `json:"changed"`
	Lock    Lock `json:"lock"`
}

// Lock writes rig.lock. It keeps the pinned inputs, so that only changed
// settings change the result; update pins the latest ones.
//
// Evaluating an input can run code, so inputs that rig.lock brings along are
// only used when a human approved them before.
func (a *App) Lock(ctx context.Context, dir string, update bool) (LockResult, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return LockResult{}, err
	}
	return a.lock(ctx, project, update)
}

func (a *App) lock(ctx context.Context, project *Project, update bool) (LockResult, error) {
	name := a.deps.Provider.Name()
	var previous map[string]Input
	if project.lockData != nil && !update {
		old, err := a.deps.Codec.DecodeLock(project.lockData)
		if err != nil {
			return LockResult{}, fmt.Errorf("read %s: %w", LockFile, err)
		}
		previous = old.Providers[name].Inputs
		approved, err := a.inputsApproved(ctx, project, previous)
		if err != nil {
			return LockResult{}, err
		}
		if !approved {
			return a.keepUnapproved(project, old)
		}
	}
	settings, err := SettingsHash(project.Tools)
	if err != nil {
		return LockResult{}, err
	}
	pinned, err := a.deps.Provider.Lock(ctx, project.Tools, previous)
	if err != nil {
		return LockResult{}, fmt.Errorf("lock with %s: %w", name, err)
	}
	lock := Lock{
		Version:       LockVersion,
		MinRigVersion: a.deps.Version,
		SettingsHash:  settings,
		Providers:     map[string]ProviderLock{name: pinned},
	}
	data, err := a.deps.Codec.EncodeLock(lock)
	if err != nil {
		return LockResult{}, fmt.Errorf("encode %s: %w", LockFile, err)
	}
	changed := string(data) != string(project.lockData)
	if changed {
		if err = writeFile(project.Checkout.Root, LockFile, data); err != nil {
			return LockResult{}, err
		}
		project.lockData = data
	}
	return LockResult{Changed: changed, Lock: lock}, nil
}

// keepUnapproved is [App.Lock] on a lock whose inputs may not be evaluated. One
// that matches the configuration goes to a human as it is.
func (a *App) keepUnapproved(project *Project, old Lock) (LockResult, error) {
	if _, err := a.currentLock(project); err != nil {
		return LockResult{}, &Error{
			Code:    CodeApprovalNeeded,
			Message: LockFile + " is out of date and pins sources nobody approved on this machine",
			Next: "run `rig update` to pin the latest ones. To keep them, undo the change to " +
				ConfigFile + ", run `rig approve`, and make it again",
		}
	}
	return LockResult{Lock: old}, nil
}

// inputsApproved reports whether a lock with exactly these inputs was approved
// for the project.
func (a *App) inputsApproved(ctx context.Context, project *Project, inputs map[string]Input) (bool, error) {
	if len(inputs) == 0 {
		return true, nil
	}
	id, err := a.deps.Repository.ProjectID(ctx, project.Checkout)
	if err != nil {
		return false, fmt.Errorf("read the project ID: %w", err)
	}
	if id == "" {
		return false, nil
	}
	approvals, err := a.deps.Registry.Approvals(ctx, id)
	if err != nil {
		return false, fmt.Errorf("read the approvals: %w", err)
	}
	return slices.ContainsFunc(approvals, func(approval Approval) bool {
		lock, decodeErr := a.deps.Codec.DecodeLock(approval.Lock)
		// An approval that cannot be read approves nothing.
		return decodeErr == nil && maps.Equal(lock.Providers[a.deps.Provider.Name()].Inputs, inputs)
	}), nil
}

// currentLock returns the lock of the project, and fails when it is missing or
// does not match the configuration.
func (a *App) currentLock(project *Project) (ProviderLock, error) {
	stale := func(message string) *Error {
		return &Error{Code: CodeLockStale, Message: message, Next: "run `rig lock`"}
	}
	if project.lockData == nil {
		return ProviderLock{}, stale("there is no " + LockFile)
	}
	lock, err := a.deps.Codec.DecodeLock(project.lockData)
	if err != nil {
		return ProviderLock{}, fmt.Errorf("read %s: %w", LockFile, err)
	}
	if newerThan(lock.MinRigVersion, a.deps.Version) {
		return ProviderLock{}, &Error{
			Code:    CodeConfig,
			Message: LockFile + " needs rig " + lock.MinRigVersion + " or newer, this is " + a.deps.Version,
			Next:    "upgrade rig",
		}
	}
	settings, err := SettingsHash(project.Tools)
	if err != nil {
		return ProviderLock{}, err
	}
	pinned, ok := lock.Providers[a.deps.Provider.Name()]
	// The tools are what gets built, so the hash alone is not enough.
	sameTool := func(a, b Tool) bool {
		return a.Name == b.Name && a.Version == b.Version && slices.Equal(a.Extensions, b.Extensions)
	}
	if !ok || lock.SettingsHash != settings ||
		!slices.EqualFunc(sortedTools(pinned.Tools), project.Tools, sameTool) {
		return ProviderLock{}, stale(LockFile + " does not match " + ConfigFile)
	}
	return pinned, nil
}
