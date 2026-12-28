// This file pauses the open build without replacing the target or its work.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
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
	saved, err := c.pauseBuildTarget(ctx, string(p.TargetID))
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
func (c *ControlPlane) pauseBuildTarget(ctx context.Context, targetID string) (buildFile, error) {
	workspace := c.currentWorkspaceDir()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, _, err := c.buildAtTarget(ctx, workspace, targetID)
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

// projectBuildsAtTarget checks an owner action against the latest unmerged
// target and returns the project build record from that same read.
// The caller holds the card lock from the comparison through any write.
func (c *ControlPlane) projectBuildsAtTarget(
	ctx context.Context, workspace, targetID string,
) (projectBuilds, []verifyrun.Run, error) {
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return projectBuilds{}, nil, err
	}
	if state.Current == nil {
		return projectBuilds{}, nil, buildTargetChanged(nil)
	}
	current, _, history, err := c.observeTargetsInProject(ctx, workspace, *state.Current)
	if err != nil && !errors.Is(err, errBuildRunsUnreadable) {
		return projectBuilds{}, nil, err
	}
	if current != nil && current.ID == targetID {
		return state, history, err
	}
	return projectBuilds{}, nil, buildTargetChanged(current)
}

// buildAtTarget checks an owner action against the latest unmerged target.
// When the current target matches but its result is unreadable, the saved
// build and the read error are both returned so verification can recover it.
// The caller holds the card lock from the comparison through any write.
func (c *ControlPlane) buildAtTarget(
	ctx context.Context, workspace, targetID string,
) (buildFile, []verifyrun.Run, error) {
	state, history, err := c.projectBuildsAtTarget(ctx, workspace, targetID)
	if state.Current == nil {
		return buildFile{}, nil, err
	}
	return *state.Current, history, err
}

// observeTargetsInProject returns the open target, or the exact target found
// in Git history if the build was merged outside Highbay. The caller holds the
// card lock. Only an open target accepts more work.
func (c *ControlPlane) observeTargetsInProject(
	ctx context.Context, workspace string, saved buildFile,
) (open, mergedTarget *buildTarget, history []verifyrun.Run, err error) {
	active, err := c.activeBuildFound(saved, true)
	target := saved.newestAcceptedTarget()
	if err != nil || !active || target == nil {
		return nil, nil, nil, err
	}
	history, err = c.readBuildRuns(ctx, c.team.Owner, saved)
	if errors.Is(err, errBuildRunsUnreadable) {
		return target, nil, nil, genhighbay.MakeUnavailable(err)
	}
	if err != nil {
		return nil, nil, nil, genhighbay.MakeUnavailable(err)
	}
	runs := eligibleBuildRuns(saved, history)
	if len(runs) == 0 {
		return target, nil, history, nil
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_target_merge")
	defer span.End()
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, nil, nil, genhighbay.MakeUnavailable(recordBuildError(span, err, "open the project repository"))
	}
	head, err := runGitRead(work, repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, nil, nil, genhighbay.MakeUnavailable(recordBuildError(span, err, "read the project checkout"))
	}
	merged, err := buildRunTaken(work, repo, strings.TrimSpace(string(head)), saved, runs)
	if err != nil {
		return nil, nil, nil, genhighbay.MakeUnavailable(recordBuildError(span, err, "check merged verification runs"))
	}
	if merged != nil {
		// eligibleBuildRuns only admits runs with a matching saved target.
		index := slices.IndexFunc(saved.Targets, func(candidate publishedBuildTarget) bool {
			return candidate.ID == merged.Request.StoryContext.TargetID
		})
		return nil, &saved.Targets[index].buildTarget, nil, nil
	}
	return target, nil, history, nil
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
