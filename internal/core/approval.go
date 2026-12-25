package core

import (
	"context"
	"fmt"
	"time"
)

// Review is what a human has to look at before approving.
type Review struct {
	Approved bool `json:"approved"`
	// Diff compares rig.toml and rig.lock with the latest approval.
	Diff string `json:"diff,omitempty"`

	project *Project
}

// Review compares the configuration around dir with what was approved.
func (a *App) Review(ctx context.Context, dir string) (Review, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Review{}, err
	}
	// A lock that does not match the configuration is not worth approving.
	if _, err = a.currentLock(project); err != nil {
		return Review{}, err
	}
	return a.review(ctx, project)
}

func (a *App) review(ctx context.Context, project *Project) (Review, error) {
	id, err := a.deps.Repository.ProjectID(ctx, project.Checkout)
	if err != nil {
		return Review{}, fmt.Errorf("read the project ID: %w", err)
	}
	var latest Approval
	if id != "" {
		approved, lookupErr := a.deps.Registry.Approved(ctx, id, ApprovalHash(project.configData, project.lockData))
		if lookupErr != nil {
			return Review{}, fmt.Errorf("look up the approval: %w", lookupErr)
		}
		if approved {
			return Review{Approved: true, project: project}, nil
		}
		latest, _, err = a.deps.Registry.Latest(ctx, id)
		if err != nil {
			return Review{}, fmt.Errorf("look up the last approval: %w", err)
		}
	}
	diff := Diff(ConfigFile, string(latest.Config), string(project.configData)) +
		Diff(LockFile, string(latest.Lock), string(project.lockData))
	return Review{Diff: diff, project: project}, nil
}

// Approve records exactly what the review showed. The caller has asked a human.
func (a *App) Approve(ctx context.Context, review Review) error {
	project := review.project
	id, err := a.deps.Repository.EnsureProjectID(ctx, project.Checkout)
	if err != nil {
		return fmt.Errorf("name the project: %w", err)
	}
	err = a.deps.Registry.Approve(ctx, Approval{
		ProjectID: id,
		Hash:      ApprovalHash(project.configData, project.lockData),
		Config:    project.configData,
		Lock:      project.lockData,
		At:        time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("store the approval: %w", err)
	}
	return nil
}

// Toolchain returns the environment of the checkout around dir. Nothing of an
// unapproved configuration is built or returned.
func (a *App) Toolchain(ctx context.Context, dir string) (Environment, error) {
	project, err := a.Load(ctx, dir)
	if err != nil {
		return Environment{}, err
	}
	lock, err := a.currentLock(project)
	if err != nil {
		return Environment{}, err
	}
	if err = a.requireApproval(ctx, project); err != nil {
		return Environment{}, err
	}
	env, err := a.deps.Provider.Environment(ctx, lock)
	if err != nil {
		return Environment{}, fmt.Errorf("prepare the toolchain: %w", err)
	}
	return env, nil
}

func (a *App) requireApproval(ctx context.Context, project *Project) error {
	review, err := a.review(ctx, project)
	if err != nil {
		return err
	}
	if !review.Approved {
		return &Error{
			Code:    CodeApprovalNeeded,
			Message: ConfigFile + " or " + LockFile + " is not approved\n" + review.Diff,
			Next:    "read the changes and run `rig approve` in a terminal",
		}
	}
	return nil
}
