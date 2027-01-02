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
// the work roles owe at the same read of project state. While build is set,
// record is its card; otherwise record is newest, the owner's most recently
// saved card. owned are the owner's saved cards, the ones Start build checks
// readiness against, and provenance is the made-from record of the same read.
// readable are the owned cards whose original brief can be read, the cards
// GetWorkspace shows; shown reports whether the selected card is among them.
// Every status step or role recovery is named from readable cards, so the
// status names it only when the workspace can show it.
// builds is the project build record as Highbay saves it once it records a
// merge Git already shows. history is the open build's verification history
// as readBuildRuns returns it, and historyUnknown reports that its newest
// target's latest result could not be read.
type projectStatusSelection struct {
	record         storedChangeCard
	newest         storedChangeCard
	owned          []storedChangeCard
	provenance     madeFromRecord
	readable       []storedChangeCard
	shown          bool
	builds         projectBuilds
	build          *buildFile
	history        []verifyrun.Run
	historyUnknown bool
	merged         bool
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
	if err := c.observeProjectStatusBuild(ctx, &selected); err != nil {
		return nil, err
	}
	stage, attention, err := c.projectChangeStage(ctx, selected)
	if err != nil {
		return nil, err
	}
	team := wt.Snapshot
	c.retireSettledDesignWorkForRoles(ctx, team, wt.PendingActivities)
	if err := c.composeStatusAgentStates(ctx, selected, wt); err != nil {
		return nil, err
	}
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
			if request := c.projectStatusCardAttention(ctx, selected, team); request != "" {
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
			State:           string(role.AgentState.Kind()),
			Assignment:      role.Assignment,
			Choice:          projectSavedChoice(role.Choice),
			AttachedClient:  role.AttachedClient,
			Launched:        (*genproject.ManagedAgentLaunch)(role.Launched),
			ActiveChangeID:  role.ActiveChangeID,
			Activity:        role.Activity,
		})
		if status.Attention == "" {
			status.Attention = projectStatusRoleAttention(role.Role, role.AgentState)
		}
	}
	if status.Attention == "" {
		status.Attention = projectStatusPersonQuestionAttention(wt.PersonQuestions)
	}
	return status, nil
}

// composeStatusAgentStates enriches a team read with the work already selected
// for the project. A failed verification can give a checked Builder new work,
// and a saved drawing refresh can still be owed by an Architect.
func (c *ControlPlane) composeStatusAgentStates(
	ctx context.Context, selected projectStatusSelection, team WorkspaceTeam,
) error {
	if !selected.work.architectOwesWork && architectRecoveryNeedsWork(team) {
		c.mu.RLock()
		refreshes, err := c.pendingDrawingRefreshes(ctx, selected.readable)
		c.mu.RUnlock()
		if err != nil {
			return err
		}
		selected.work.architectOwesWork = slices.ContainsFunc(refreshes, drawingRefreshOwesArchitect)
	}
	if build := selected.work.build; build != nil {
		var repairs []AssignmentGeneration
		if build.TargetSetup.State == "ready" && !build.Paused && !selected.historyUnknown {
			var err error
			repairs, err = c.builderRepairAssignments(selected.builds,
				heldBuild{file: *build, record: selected.record}, selected.history)
			if err != nil {
				return err
			}
		}
		selected.work.assignedWorkers = build.targetProgress(team, false, repairs).AssignedWorkers
	}
	selected.work.restartingWorkers = team.RestartingWorkers
	composeAgentStates(team, selected.work)
	return nil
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

// projectStatusCard reads the project state the status chooses from under
// one lock: the build record, the usable owned open build with its card, the
// owner's most recently saved card (newest), breaking saved-time ties by
// ascending change ID as ListChanges does, and the owed-work facts. newest
// includes cards whose brief is unreadable, as the stage does; the
// Architect's owed work comes only from readable cards, as GetWorkspace
// derives it. Without owned cards there is no record. Whether the open build
// stays open is a Git read, so observeProjectStatusBuild makes the choice
// after the lock is released.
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
	selected := projectStatusSelection{builds: state}
	ownedRecords := make([]storedChangeCard, 0, len(records))
	for _, record := range records {
		if record.owner != c.team.Owner {
			continue
		}
		ownedRecords = append(ownedRecords, record)
		newest := selected.newest
		if newest.card == nil || record.savedAt.After(newest.savedAt) ||
			record.savedAt.Equal(newest.savedAt) && record.card.ChangeID < newest.card.ChangeID {
			selected.newest = record
		}
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, records, unreadable)
	if err != nil {
		return projectStatusSelection{}, err
	}
	selected.owned = ownedRecords
	if selected.provenance, _, err = c.cards.loadMadeFrom(); err != nil {
		return projectStatusSelection{}, err
	}
	selected.record = selected.newest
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
	// The cards GetWorkspace shows are those whose original brief can be read.
	unreadableBrief := func(record storedChangeCard) bool {
		_, err := c.cards.originalBrief(record)
		return err != nil
	}
	selected.readable = slices.DeleteFunc(slices.Clone(ownedRecords), unreadableBrief)
	starts, err := c.migrationAuthorizationsFor(briefs.pending)
	if err != nil {
		return projectStatusSelection{}, err
	}
	selected.work.architectOwesWork = architectOwesWork(briefs.pending, selected.readable, starts)
	selected.work.pendingBriefs = briefs.pending
	return selected, nil
}

// observeProjectStatusBuild reads the open build's disposition as GetWorkspace
// does, then chooses the card the status follows. The disposition is one
// history read through readBuildRuns and, only when it holds an eligible
// pass, one bounded Git read through buildRunTaken. A build the branch took is
// closed for every later step, as recording the take will close it: builds
// becomes the record that save writes, and the selection keeps no build or
// history, so its pause, target and passes quiet no worker and offer no
// approval. The status then follows newest, the card it follows once the take
// is recorded, so its title, stage and next step read the same before and
// after that save. While the newest target's latest result is unknown the
// build stays open, as the workspace shows it, and the stage refuses only for
// the agreed revision's build. A failed Git read fails the status, as it
// fails the workspace.
func (c *ControlPlane) observeProjectStatusBuild(
	ctx context.Context, selected *projectStatusSelection,
) error {
	if build := selected.build; build != nil {
		history, err := c.readBuildRuns(ctx, selected.record.owner, *build)
		switch {
		case errors.Is(err, errBuildRunsUnreadable):
			selected.historyUnknown = true
		case err != nil:
			return err
		default:
			selected.history = history
			if passed := eligibleBuildRuns(*build, history); len(passed) > 0 {
				taken, err := projectBuildTaken(ctx, c.currentWorkspaceDir(), *build, passed)
				if err != nil {
					return err
				}
				if taken != nil {
					selected.builds = selected.builds.withObservedMerge(build.mergeForRun(*taken))
					selected.record, selected.build, selected.history = selected.newest, nil, nil
				}
			}
		}
	}
	record := selected.record
	if record.card == nil {
		return nil
	}
	selected.shown = selected.shows(record.card.ChangeID)
	build := selected.build
	if build == nil {
		// The card is merged only when a landing holds its agreed revision,
		// as the workspace lists merges; a take of an earlier target or
		// revision never labels the newer agreement merged.
		selected.merged = selected.agreedRevisionLanded()
		return nil
	}
	// GetWorkspace shows the pause and target of an open build only for a
	// card whose brief reads, and only once the build has a target.
	if target := build.newestAcceptedTarget(); target != nil && selected.shown {
		selected.work.build = build
		selected.work.buildPaused = build.Paused
		selected.work.targetPreparing = build.TargetSetup.State == "preparing"
		selected.work.activeTargetID = genhighbay.BuildTargetID(target.ID)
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
// owner's decision, then any retry, questions or ready agreement from the
// proposalRequest GetWorkspace lists. A deferred proposal waits on its Work
// row and asks nothing, nor does one blocked on the team's work. A failed
// agreement read is recorded on ctx's span, and questions found before it are
// still named, as Needs you lists them.
func (c *ControlPlane) projectStatusCardAttention(
	ctx context.Context, selected projectStatusSelection, team *genhighbay.TeamSnapshot,
) string {
	record := selected.record
	if len(record.designUpdatesAwaitingOwner()) > 0 {
		return "A design update needs your decision."
	}
	if record.latest().card.Status != StatusNeedsConfirmation || record.proposalDeferred() {
		return ""
	}
	request, err := c.proposalRequest(ctx, selected.readable, record, team)
	if err != nil {
		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read proposal agreement")
	}
	switch {
	case request.reviewRecovery != nil:
		if _, reconnect := request.reviewRecovery.Action.AsReconnect(); reconnect {
			return "Check the Skeptic’s connection from the proposal’s Overview."
		}
		return "Retry the design review from the proposal’s Overview."
	case slices.ContainsFunc(request.questions, func(q proposalQuestion) bool { return !q.reviewsAgreement }):
		return "Answer the proposal’s questions."
	case len(request.questions) > 0:
		return "Review the proposed changes."
	case request.architectureChoice != "":
		return request.architectureChoice
	case request.reviewDependencies:
		return "Review the proposal’s dependency comparison."
	case request.agreementState != "ready":
		return ""
	case record.agreedRevision() == "":
		return "Review and confirm the change."
	default:
		return "Review the proposed revision."
	}
}

// projectChangeStage follows the agreed revision of the selected card. An
// open build stays active while a proposal waits. An agreement no build in
// force holds is at the build step, whose action projectStatusBuildStep
// names from the ready agreements. Only matching verification inputs
// in the build's history drive Check and Approve. A recorded landing, or an
// eligible pass the branch took (observeProjectStatusBuild), makes the agreed
// revision merged even if the project has since chosen different tests.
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
		step, err := c.projectStatusBuildStep(ctx, selected)
		return "build", step, err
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
		pass := run.Passed()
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

// projectStatusBuildStep names the build action the person can take while the
// selected agreement has no build in force. Start build and Add to build
// accept only the leading ready agreements in order (checkReadyAgreements),
// so what can start comes from the same placement over the same owned cards
// and effective build record. The step names only the leading ready
// agreements whose cards the workspace shows: one it cannot show still holds
// the later ones back, and none names no step. The step names the scope of
// the action without suggesting the selected agreement joins it when it does
// not: this agreement, the ready agreements that include it, the earlier
// agreements it waits behind, or the other ready agreements. While the
// selected card's build is still open no new build can start, so the step
// adds to that build, and the workspace offers Add only for a build with a
// target whose verification it can read and whose agreements it can all name.
func (c *ControlPlane) projectStatusBuildStep(
	ctx context.Context, selected projectStatusSelection,
) (string, error) {
	if build := selected.build; build != nil {
		target := build.newestAcceptedTarget()
		if target == nil || selected.historyUnknown || slices.ContainsFunc(target.Agreements,
			func(agreement buildAgreement) bool { return !selected.shows(agreement.ChangeID) }) {
			return "", nil
		}
	}
	placed, err := c.projectAgreements(ctx, selected.owned, selected.builds, selected.provenance)
	if err != nil {
		return "", err
	}
	ready := buildAgreements(placed.Ready)
	shown := 0
	for shown < len(ready) && selected.shows(ready[shown].ChangeID) {
		shown++
	}
	ready = ready[:shown]
	record := selected.record
	current := buildAgreement{ChangeID: record.card.ChangeID, RequestRevision: record.agreedRevision()}
	// agreements names the ready agreements with the kind the selected
	// agreement sees them as: "the earlier agreement", "the 2 ready agreements".
	agreements := func(kind string) string {
		if len(ready) == 1 {
			return "the " + kind + " agreement"
		}
		return fmt.Sprintf("the %d %s agreements", len(ready), kind)
	}
	var scope, order string
	switch {
	case len(ready) == 0:
		return "", nil
	case slices.Equal(ready, []buildAgreement{current}):
		scope = "this agreement"
	case slices.Contains(ready, current):
		scope = agreements("ready")
	case slices.Contains(buildAgreements(placed.Waiting), current):
		scope, order = agreements("earlier"), " first"
	default:
		scope = agreements("other ready")
	}
	if selected.build != nil {
		return "Add " + scope + " to the open build" + order + ".", nil
	}
	return "Start a build for " + scope + order + ".", nil
}

// projectBuildTaken returns the eligible pass the current branch of the
// workspace directory already contains, if any. One read deadline bounds the
// branch and commit checks. It takes no lock.
func projectBuildTaken(
	ctx context.Context, workspace string, build buildFile, passed []verifyrun.Run,
) (*verifyrun.Run, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, err
	}
	head, err := runGitRead(work, repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	return buildRunTaken(work, repo, strings.TrimSpace(string(head)), build, passed)
}

// shows reports whether the workspace shows the owned card with this change
// ID, which it does only when the card's original brief reads.
func (selected projectStatusSelection) shows(changeID string) bool {
	return slices.ContainsFunc(selected.readable, func(record storedChangeCard) bool {
		return record.card.ChangeID == changeID
	})
}
