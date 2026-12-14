// This file summarizes the project owner's saved change and cached team facts.
package controlplane

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// ProjectStatus supplies the management service with the current project's
// saved stage and observed roles. Its caller authorizes management access
// before invoking the callback. For a passed build it also checks whether
// the current branch contains the verified commits. All reads are side-effect-free.
func (c *ControlPlane) ProjectStatus(ctx context.Context) (*genproject.ProjectStatus, error) {
	record, build, merged, workCtx, err := c.projectStatusCard()
	if err != nil {
		return nil, err
	}
	stage, attention := "merged", ""
	if !merged {
		stage, attention, err = c.projectChangeStage(ctx, record, build)
		if err != nil {
			return nil, err
		}
	}
	wt, err := c.team.Service.ReadWorkspaceTeam(ctx)
	if err != nil {
		return nil, fmt.Errorf("read project team: %w", err)
	}
	team := wt.Snapshot
	c.retireSettledDesignWorkForRoles(ctx, team, wt.PendingActivities)

	workCtx.restartingWorkers = wt.RestartingWorkers
	status := &genproject.ProjectStatus{
		ProjectName: filepath.Base(c.initialWorkspaceRoot),
		Directory:   c.initialWorkspaceRoot,
		Team:        team.Team,
		Stage:       stage,
		Attention:   attention,
		Roles:       make([]*genproject.RoleStatus, 0, len(team.Roles)),
	}
	if record.card != nil {
		status.ChangeID = record.card.ChangeID
		status.ChangeTitle = record.card.Summary
		if record.proposed != nil {
			status.Attention = "Review the proposed revision."
		}
	}
	for _, role := range team.Roles {
		status.Roles = append(status.Roles, &genproject.RoleStatus{
			Role:            role.Role,
			Handle:          role.Handle,
			ServiceKey:      role.ServiceKey,
			HasTerminal:     role.HasTerminal,
			TerminalManaged: role.TerminalManaged,
			State:           role.State,
			Attention:       role.Attention,
			Assignment:      role.Assignment,
			Choice:          (*genproject.RoleAgentChoice)(role.Choice),
			AttachedClient:  role.AttachedClient,
			Launched:        (*genproject.ManagedAgentLaunch)(role.Launched),
			ActiveChangeID:  role.ActiveChangeID,
			Activity:        role.Activity,
		})
		if status.Attention == "" {
			status.Attention = projectStatusRoleAttention(role, workCtx)
		}
	}
	if status.Attention == "" {
		status.Attention = projectStatusPersonQuestionAttention(wt.PersonQuestions)
	}
	return status, nil
}

// projectStatusCard reads the usable open build, its card, and owed-work facts
// under the same lock. Without an owned open build, it selects the owner's most
// recently saved card, breaking saved-time ties by ascending change ID as
// ListChanges does. The saved merge receipt can show the selected agreement was
// merged after its build closed. A project without owned cards has no selected
// record.
func (c *ControlPlane) projectStatusCard() (storedChangeCard, *buildFile, bool, roleAttentionContext, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return storedChangeCard{}, nil, false, roleAttentionContext{}, err
	}
	records, unreadable, err := c.cards.scan()
	if err != nil {
		return storedChangeCard{}, nil, false, roleAttentionContext{}, err
	}
	ownedRecords := make([]storedChangeCard, 0, len(records))
	for _, record := range records {
		if record.owner == c.team.Owner {
			ownedRecords = append(ownedRecords, record)
		}
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, records, unreadable)
	if err != nil {
		return storedChangeCard{}, nil, false, roleAttentionContext{}, err
	}
	repair, hasRepair, err := c.cards.loadTestRepair()
	if err != nil {
		return storedChangeCard{}, nil, false, roleAttentionContext{}, err
	}
	workCtx := roleAttentionContext{
		architectOwesWork: architectOwesWork(briefs.pending, ownedRecords),
		helperOwesWork:    helperRolesOweWork(hasRepair && repair.State == "working", briefs.pending),
	}
	if build := state.Current; build != nil {
		active, err := c.activeBuildFound(*build, true)
		if err != nil {
			return storedChangeCard{}, nil, false, roleAttentionContext{}, err
		}
		if active {
			record, found, err := c.cards.load(build.ChangeID)
			if err != nil {
				return storedChangeCard{}, nil, false, roleAttentionContext{}, err
			}
			if !found {
				return storedChangeCard{}, nil, false, roleAttentionContext{}, fmt.Errorf("open build names missing change %q", build.ChangeID)
			}
			if record.owner == c.team.Owner && c.usableBuild(*build) {
				workCtx.buildPaused = build.Paused
				if target := build.newestAcceptedTarget(); target != nil {
					workCtx.activeTargetID = genhighbay.BuildTargetID(target.ID)
				}
				return record, build, false, workCtx, nil
			}
		}
	}

	var latest storedChangeCard
	for _, record := range ownedRecords {
		if latest.card == nil || record.savedAt.After(latest.savedAt) ||
			record.savedAt.Equal(latest.savedAt) && record.card.ChangeID < latest.card.ChangeID {
			latest = record
		}
	}
	if latest.card != nil && latest.proposed == nil {
		landing := state.mergedAgreements()[latest.card.ChangeID].change(latest)
		if landing != nil && landing.RequestRevision == latest.agreedRevision() {
			return latest, nil, true, workCtx, nil
		}
	}
	return latest, nil, false, workCtx, nil
}

// projectChangeStage follows the agreed revision of the selected card. An
// open build stays active while a proposal waits. Only matching verification
// inputs drive Check and Approve. An eligible pass can establish that the
// branch took the build even if the project has since chosen different tests.
func (c *ControlPlane) projectChangeStage(
	ctx context.Context, record storedChangeCard, build *buildFile,
) (string, string, error) {
	switch {
	case record.card == nil:
		return "describe", "", nil
	case record.agreedRevision() == "":
		return "agree", "Review and confirm the change.", nil
	case build == nil || !buildInForce(*build, record):
		if record.proposed != nil {
			return "agree", "", nil
		}
		return "build", "Start a build for the current agreement.", nil
	case c.runsDir == "":
		return "build", "", nil
	}

	runs, damaged, err := verifyrun.List(c.runsDir, record.owner, record.card.ChangeID)
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_project_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", record.card.ChangeID)),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read project verification runs")
		span.End()
		return "", "", errBuildRunsUnreadable
	}
	if targetLatestUnknown(runs, damaged, *build) {
		// The newest target's latest result is unknown: it may hide the
		// pass that advances the stage, so refuse rather than silently
		// reporting the build step.
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_project_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", record.card.ChangeID)),
		)
		target := build.newestAcceptedTarget()
		for _, d := range damaged {
			if target != nil && d.TargetID == target.ID {
				span.RecordError(d.Err)
				break
			}
		}
		span.SetStatus(codes.Error, "read project verification runs")
		span.End()
		return "", "", errBuildRunsUnreadable
	}
	// Older damaged runs simply do not count as passing below; the stage
	// stays at the build step until a readable run passes.
	c.recordDamagedRuns(ctx, "highbay.controlplane.read_project_runs", record.card.ChangeID, damaged)
	stage, attention := "build", ""
	var passed []verifyrun.Run
	for _, run := range runs {
		if run.Request.AcceptedAt.Before(build.StartedAt) ||
			run.Request.Plan.RequestRevision != build.RequestRevision {
			continue
		}
		pass := run.State.Kind == verifyrun.StateCompleted && run.State.Report.Passed
		if pass && (!build.StudioBuild || studioRunMatchesBuildIdentity(*build, run.Request)) {
			passed = append(passed, run)
		}
		if !c.verificationInputsCurrent(record, *build, true, run.Request) {
			continue
		}
		switch {
		case pass && stage != "approve":
			stage, attention = "approve", "Review the passing check for approval."
		case !pass && stage == "build":
			stage = "check"
			if run.State.Kind != verifyrun.StateRunning {
				attention = "Review the latest check."
			}
		}
		if approval := record.card.Approval; pass && approval != nil && approval.ReportDigest == run.State.Report.Digest {
			attention = "Review the saved approval before merging."
		}
	}

	if len(passed) > 0 {
		merged, err := c.projectBuildMerged(ctx, passed)
		if err != nil {
			return "", "", err
		}
		if merged {
			return "merged", "", nil
		}
	}
	return stage, attention, nil
}

// projectBuildMerged checks the current branch against eligible passes.
// One read deadline bounds the branch and commit checks.
func (c *ControlPlane) projectBuildMerged(ctx context.Context, passed []verifyrun.Run) (bool, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, c.currentWorkspaceDir())
	if err != nil {
		return false, err
	}
	head, err := runGitRead(work, repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return false, err
	}
	merged, err := buildRunTaken(work, repo, strings.TrimSpace(string(head)), passed)
	return merged != nil, err
}
