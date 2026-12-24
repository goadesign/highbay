// This file summarizes the project owner's saved change and cached team facts.
package controlplane

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// projectStatusSelection holds the selected card, its build placement, and
// the work roles owe at the same read of project state. readable are the
// owner's cards whose original brief can be read, the cards GetWorkspace
// shows; shown reports whether the selected card is among them. Every status
// decision drawn from cards uses readable, so the status names a next step or
// a role's recovery only when the workspace offers it.
type projectStatusSelection struct {
	record   storedChangeCard
	readable []storedChangeCard
	shown    bool
	build    *buildFile
	merged   bool
	setAside bool
	work     roleAttentionContext
}

// ProjectStatus supplies the management service with the current project's
// saved stage and observed roles. Its caller authorizes management access
// before invoking the callback. For a passed build it also checks whether
// the current branch contains the verified commits. All reads are side-effect-free.
func (c *ControlPlane) ProjectStatus(ctx context.Context) (*genproject.ProjectStatus, error) {
	selected, err := c.projectStatusCard()
	if err != nil {
		return nil, err
	}
	stage, attention, err := c.projectChangeStage(ctx, selected)
	if err != nil {
		return nil, err
	}
	wt, err := c.team.Service.ReadWorkspaceTeam(ctx)
	if err != nil {
		return nil, fmt.Errorf("read project team: %w", err)
	}
	team := wt.Snapshot
	c.retireSettledDesignWorkForRoles(ctx, team, wt.PendingActivities)

	selected.work.restartingWorkers = wt.RestartingWorkers
	status := &genproject.ProjectStatus{
		ProjectName: filepath.Base(c.initialWorkspaceRoot),
		Directory:   c.initialWorkspaceRoot,
		Team:        team.Team,
		Stage:       stage,
		Roles:       make([]*genproject.RoleStatus, 0, len(team.Roles)),
	}
	if record := selected.record; record.card != nil {
		status.ChangeID = record.card.ChangeID
		status.ChangeTitle = record.card.Summary
		// The workspace cannot open a card whose brief is unreadable, so
		// the status names none of its steps; the stage stays.
		if selected.shown {
			status.Attention = attention
			if request := c.projectStatusCardAttention(ctx, selected); request != "" {
				status.Attention = request
			}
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
			Choice:          projectSavedChoice(role.Choice),
			AttachedClient:  role.AttachedClient,
			Launched:        (*genproject.ManagedAgentLaunch)(role.Launched),
			ActiveChangeID:  role.ActiveChangeID,
			Activity:        role.Activity,
		})
		if status.Attention == "" {
			status.Attention = projectStatusRoleAttention(role, selected.work)
		}
	}
	if status.Attention == "" {
		status.Attention = projectStatusPersonQuestionAttention(wt.PersonQuestions)
	}
	return status, nil
}

// projectSavedChoice copies a role's saved choice from the team snapshot into
// the management status, which declares the same SavedAgentChoice shape.
func projectSavedChoice(choice *genhighbay.SavedAgentChoice) *genproject.SavedAgentChoice {
	if choice == nil {
		return nil
	}
	status := &genproject.SavedAgentChoice{
		Client: choice.Client, Program: choice.Program, Model: choice.Model, Thinking: choice.Thinking,
	}
	switch choice.Permission.Kind() {
	case genhighbay.RolePermissionKindProjectDefault:
		status.Permission = genproject.NewRolePermissionProjectDefault(&genproject.ProjectDefaultPermission{})
	case genhighbay.RolePermissionKindChecksOn:
		status.Permission = genproject.NewRolePermissionChecksOn(&genproject.PermissionPrompts{})
	case genhighbay.RolePermissionKindUnattended:
		executable, _ := choice.Permission.AsUnattended()
		status.Permission = genproject.NewRolePermissionUnattended((*genproject.AgentExecutable)(executable))
	}
	return status
}

// projectStatusCard reads the selected card, its build placement, and owed-work
// facts under the same lock. It selects the usable owned open build's card or
// the owner's most recently saved card, breaking saved-time ties by ascending
// change ID as ListChanges does. Without owned cards it selects no record. The
// selection includes cards whose brief is unreadable, as the stage does; the
// Architect's owed work and the build's pause come only from readable cards,
// as GetWorkspace derives them.
func (c *ControlPlane) projectStatusCard() (projectStatusSelection, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return projectStatusSelection{}, err
	}
	records, unreadable, err := c.cards.scan()
	if err != nil {
		return projectStatusSelection{}, err
	}
	ownedRecords := make([]storedChangeCard, 0, len(records))
	for _, record := range records {
		if record.owner == c.team.Owner {
			ownedRecords = append(ownedRecords, record)
		}
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, records, unreadable)
	if err != nil {
		return projectStatusSelection{}, err
	}
	var selected projectStatusSelection
	if build := state.Current; build != nil {
		active, err := c.activeBuildFound(*build, true)
		if err != nil {
			return projectStatusSelection{}, err
		}
		if active {
			record, found, err := c.cards.loadWorkflow(build.ChangeID)
			if err != nil {
				return projectStatusSelection{}, err
			}
			if !found {
				return projectStatusSelection{}, fmt.Errorf("open build names missing change %q", build.ChangeID)
			}
			if record.owner == c.team.Owner && c.usableBuild(*build) {
				selected.record = record
				selected.build = build
			}
		}
	}

	if selected.build == nil {
		for _, record := range ownedRecords {
			latest := selected.record
			if latest.card == nil || record.savedAt.After(latest.savedAt) ||
				record.savedAt.Equal(latest.savedAt) && record.card.ChangeID < latest.card.ChangeID {
				selected.record = record
			}
		}
	}
	// From here on the owned cards are the ones GetWorkspace shows: those
	// whose original brief can be read. ownedRecords is this read's own copy.
	ownedRecords = slices.DeleteFunc(ownedRecords, func(record storedChangeCard) bool {
		_, err := c.cards.originalBrief(record)
		if err == nil && selected.record.card != nil &&
			record.card.ChangeID == selected.record.card.ChangeID {
			selected.shown = true
		}
		return err != nil
	})
	selected.readable = ownedRecords
	selected.work.architectOwesWork = architectOwesWork(briefs.pending, ownedRecords)
	if record := selected.record; record.card != nil {
		// GetWorkspace shows no open build for an unreadable card, so its
		// pause and target do not quiet the roles there.
		if build := selected.build; build != nil && selected.shown {
			selected.work.buildPaused = build.Paused
			if target := build.newestAcceptedTarget(); target != nil {
				selected.work.activeTargetID = genhighbay.BuildTargetID(target.ID)
			}
		}
		revision := record.agreedRevision()
		selected.setAside = slices.Contains(state.SetAside, buildAgreement{
			ChangeID: record.card.ChangeID, RequestRevision: revision,
		})
		if selected.build == nil && record.proposed == nil {
			landing := state.mergedAgreements()[record.card.ChangeID].change(record)
			selected.merged = landing != nil && landing.RequestRevision == revision
		}
	}
	return selected, nil
}

// projectStatusCardAttention names what the selected card, which GetWorkspace
// shows, asks of its owner in Needs you: first a Design update awaiting the
// owner's decision, then its proposal's questions or agreement from the
// proposalRequest GetWorkspace lists. A deferred proposal waits on its Work
// row and asks nothing, nor does one blocked on the team's work. A failed
// agreement read is recorded on ctx's span, and questions found before it are
// still named, as Needs you lists them.
func (c *ControlPlane) projectStatusCardAttention(
	ctx context.Context, selected projectStatusSelection,
) string {
	record := selected.record
	if len(record.designUpdatesAwaitingOwner()) > 0 {
		return "A design update needs your decision."
	}
	if record.latest().card.Status != StatusNeedsConfirmation || record.proposalDeferred() {
		return ""
	}
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	storyState, _ := c.storyOpStateAt(record.owner, wsDir, wsDev, wsIno)
	request, err := c.proposalRequest(ctx, selected.readable, storyState, record)
	if err != nil {
		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read proposal agreement")
	}
	switch {
	case slices.ContainsFunc(request.questions, func(q proposalQuestion) bool { return !q.reviewsAgreement }):
		return "Answer the proposal’s questions."
	case len(request.questions) > 0:
		return "Review the proposed changes."
	case !request.agreeable:
		return ""
	case record.agreedRevision() == "":
		return "Review and confirm the change."
	default:
		return "Review the proposed revision."
	}
}

// projectChangeStage follows the agreed revision of the selected card. An
// open build stays active while a proposal waits. An exact agreement set
// aside gives the person nothing to start. Only matching verification inputs
// drive Check and Approve. An eligible pass can establish that the branch
// took the build even if the project has since chosen different tests.
func (c *ControlPlane) projectChangeStage(
	ctx context.Context, selected projectStatusSelection,
) (string, string, error) {
	record, build := selected.record, selected.build
	switch {
	case selected.merged:
		return "merged", "", nil
	case record.card == nil:
		return "describe", "", nil
	case record.agreedRevision() == "":
		return "agree", "", nil
	case build == nil || !buildInForce(*build, record):
		if record.proposed != nil {
			return "agree", "", nil
		}
		if selected.setAside {
			return "build", "", nil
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
		if pass && studioRunMatchesBuildIdentity(*build, run.Request) {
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
		merged, err := c.projectBuildMerged(ctx, *build, passed)
		if err != nil {
			return "", "", err
		}
		if merged {
			return "merged", "", nil
		}
		if build.MergeAttempt != nil && stage == "approve" {
			attention = "Review the current branch before trying to merge again."
		}
	}
	return stage, attention, nil
}

// projectBuildMerged checks the current branch against eligible passes.
// One read deadline bounds the branch and commit checks.
func (c *ControlPlane) projectBuildMerged(ctx context.Context, build buildFile, passed []verifyrun.Run) (bool, error) {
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
	merged, err := buildRunTaken(work, repo, strings.TrimSpace(string(head)), build, passed)
	return merged != nil, err
}
