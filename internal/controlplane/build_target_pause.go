// This file pauses the open build without replacing the target or its work.
package controlplane

import (
	"context"
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// PauseBuild accepts a pause before asking the team to stop managed workers.
// Repeating the request for that target tries the same stop again.
func (c *ControlPlane) PauseBuild(
	ctx context.Context, p *genhighbay.PauseBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	saved, err := c.pauseBuildTarget(string(p.TargetID))
	if err != nil {
		return nil, err
	}
	identity := BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}
	if err := team.StopWorkers(ctx, identity); err != nil {
		return nil, genhighbay.MakeUnavailable(fmt.Errorf("the build is paused but its managed workers could not be stopped; retry Pause: %w", err))
	}
	return c.readBuildTarget(ctx, team, string(p.TargetID))
}

// pauseBuildTarget compares the newest accepted target, including pending
// work, before pausing the numbered build. It changes no Git state.
func (c *ControlPlane) pauseBuildTarget(targetID string) (buildFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.buildAtTarget(targetID)
	if err != nil {
		return buildFile{}, err
	}
	if !saved.Paused {
		saved.Paused = true
		if err := c.cards.saveOpenBuild(saved); err != nil {
			return buildFile{}, genhighbay.MakeUnavailable(fmt.Errorf("save build pause: %w", err))
		}
	}
	return saved, nil
}

// buildAtTarget checks an owner action against the latest accepted target.
// The caller holds the card lock from this comparison through any write.
func (c *ControlPlane) buildAtTarget(targetID string) (buildFile, error) {
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return buildFile{}, err
	}
	active, err := c.activeBuildFound(saved, found)
	if err != nil {
		return buildFile{}, err
	}
	current := saved.newestAcceptedTarget()
	if active && current != nil && current.ID == targetID {
		return saved, nil
	}
	if !active {
		current = nil
	}
	return buildFile{}, buildTargetChanged(current)
}

// buildTargetChanged returns the target the owner can review after a stale action.
func buildTargetChanged(current *buildTarget) *genhighbay.BuildTargetChanged {
	refusal := &genhighbay.BuildTargetChanged{
		Name: "target_changed", Message: "Review the current build before trying this action again.",
	}
	if current != nil {
		refusal.Target = buildTargetResult(current)
	}
	return refusal
}

// pausedBuildWork names the owner's next action when an assigned worker
// tries to take work on its saved paused build.
func pausedBuildWork() error {
	return genhighbay.MakeNoBuild(errors.New("The owner paused this build. Keep your working copy and wait for Resume build."))
}
