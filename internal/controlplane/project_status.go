// This file summarizes the project owner's saved change and cached team facts.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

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
// a role's recovery only when the workspace offers it. builds is the project
// build record the selection came from. history is the selected build's
// verification history as readBuildRuns returns it, and historyUnknown
// reports that its newest target's latest result could not be read.
type projectStatusSelection struct {
	record         storedChangeCard
	readable       []storedChangeCard
	shown          bool
	builds         projectBuilds
	build          *buildFile
	history        []verifyrun.Run
	historyUnknown bool
	merged         bool
	setAside       bool
	work           roleAttentionContext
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
	wt, err := c.team.Service.ReadWorkspaceTeam(ctx)
	if err != nil {
		return nil, fmt.Errorf("read project team: %w", err)
	}
	if err := c.observeProjectStatusBuild(ctx, &selected, wt.RestartingWorkers); err != nil {
		return nil, err
	}
	stage, attention, err := c.projectChangeStage(selected)
	if err != nil {
		return nil, err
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
// Architect's owed work comes only from readable cards, as GetWorkspace
// derives it. observeProjectStatusBuild later reads the build's disposition.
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
	selected := projectStatusSelection{builds: state}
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
		revision := record.agreedRevision()
		selected.setAside = slices.Contains(state.SetAside, buildAgreement{
			ChangeID: record.card.ChangeID, RequestRevision: revision,
		})
		if selected.build == nil {
			selected.merged = selected.agreedRevisionLanded()
		}
	}
	return selected, nil
}

// observeProjectStatusBuild reads the selected build's disposition as
// GetWorkspace does: one history read through readBuildRuns, its eligible
// passes, and one bounded Git read through buildRunTaken. A build the branch
// took is closed for every later step, as recording the take will close it:
// the selection keeps no build or history, so its pause, target and passes
// quiet no worker and offer no approval. The selected card is merged only
// when the taken target holds its agreed revision (agreedRevisionLanded), as
// the workspace lists merges; a take of an earlier target or revision never
// labels the newer agreement merged. While the newest target's latest result
// is unknown the build stays open, as the workspace shows it, and the stage
// refuses only for the agreed revision's build. A build of an earlier revision
// is read only when its pause or target could quiet a worker the workspace
// shows; its failed Git read then fails the status, as it fails the workspace.
func (c *ControlPlane) observeProjectStatusBuild(
	ctx context.Context, selected *projectStatusSelection, restarting map[string]genhighbay.BuildTargetID,
) error {
	build, record := selected.build, selected.record
	if build == nil {
		return nil
	}
	// GetWorkspace shows the pause and target of an open build only for a
	// card whose brief reads, and only once the build has a target.
	var target genhighbay.BuildTargetID
	if accepted := build.newestAcceptedTarget(); accepted != nil && selected.shown {
		target = genhighbay.BuildTargetID(accepted.ID)
	}
	canQuiet := target != "" && build.Paused
	for _, restartTarget := range restarting {
		// A closed build leaves no active target, so a worker restarting for
		// another target is quiet only then.
		canQuiet = canQuiet || target != "" && restartTarget != "" && restartTarget != target
	}
	if buildInForce(*build, record) || canQuiet {
		history, err := c.readBuildRuns(ctx, record.owner, *build)
		switch {
		case errors.Is(err, errBuildRunsUnreadable):
			selected.historyUnknown = true
		case err != nil:
			return err
		default:
			if passed := eligibleBuildRuns(*build, history); len(passed) > 0 {
				taken, err := c.projectBuildTaken(ctx, *build, passed)
				if err != nil {
					return err
				}
				if taken != nil {
					selected.builds = selected.builds.withObservedMerge(&buildMerge{
						TargetID: taken.Request.StoryContext.TargetID, RunID: taken.Request.RunID,
					})
					selected.build = nil
					selected.merged = selected.agreedRevisionLanded()
					return nil
				}
			}
			selected.history = history
		}
	}
	if target != "" {
		selected.work.buildPaused = build.Paused
		selected.work.activeTargetID = target
	}
	return nil
}

// agreedRevisionLanded reports whether the selected card's agreed revision is
// its last landing in builds, recorded or observed in Git. A waiting proposal
// is the card's next step, so the card is not merged while one waits.
func (selected projectStatusSelection) agreedRevisionLanded() bool {
	record := selected.record
	if record.proposed != nil {
		return false
	}
	landing := selected.builds.mergedAgreements()[record.card.ChangeID].change(record)
	return landing != nil && landing.RequestRevision == record.agreedRevision()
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
// in the build's history drive Check and Approve. A recorded landing, or an
// eligible pass the branch took (observeProjectStatusBuild), makes the agreed
// revision merged even if the project has since chosen different tests.
func (c *ControlPlane) projectChangeStage(selected projectStatusSelection) (string, string, error) {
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
	case selected.historyUnknown:
		// The newest target's latest result is unknown: it may hide the
		// pass that advances the stage, so refuse rather than silently
		// reporting the build step. readBuildRuns recorded the cause.
		return "", "", errBuildRunsUnreadable
	}

	// Older damaged runs simply do not count as passing below; the stage
	// stays at the build step until a readable run passes.
	stage, attention := "build", ""
	for _, run := range selected.history {
		if run.Request.AcceptedAt.Before(build.StartedAt) ||
			run.Request.Plan.RequestRevision != build.RequestRevision {
			continue
		}
		pass := run.State.Kind == verifyrun.StateCompleted && run.State.Report.Passed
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

	// Approve needs a current pass, which matches the build's identity; a
	// held merge attempt keeps buildRunTaken from reporting a take.
	if build.MergeAttempt != nil && stage == "approve" {
		attention = "Review the current branch before trying to merge again."
	}
	return stage, attention, nil
}

// projectBuildTaken returns the eligible pass the current branch already
// contains, if any. One read deadline bounds the branch and commit checks.
func (c *ControlPlane) projectBuildTaken(
	ctx context.Context, build buildFile, passed []verifyrun.Run,
) (*verifyrun.Run, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, c.currentWorkspaceDir())
	if err != nil {
		return nil, err
	}
	head, err := runGitRead(work, repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	return buildRunTaken(work, repo, strings.TrimSpace(string(head)), build, passed)
}
