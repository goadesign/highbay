// This file derives the project owner's browser workspace from saved project state.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// proposalRequest is what a proposal waiting for confirmation asks of its
	// owner now: the open questions, whether starting the review needs the
	// owner's retry, and whether Agreement can proceed with or without a waiver.
	proposalRequest struct {
		questions      []proposalQuestion
		reviewRecovery *genhighbay.ReviewRecovery
		agreementState string
		// separateRepair is the accepted drawing review and its current step.
		separateRepair genhighbay.SeparateArchitectureRepair
		// architectureChoice is an owner action on a proposal waiting for Agreement.
		architectureChoice string
		// reviewDependencies sends the owner to the proposal to read its comparison.
		reviewDependencies bool
	}

	// proposalQuestion is one open question of a proposal, keyed the way Needs
	// you and a deferred proposal's Work row record it.
	proposalQuestion struct {
		key, prompt string
		// reviewsAgreement marks a review of something the owner chose or
		// agreed to earlier, such as a removed choice, rather than a new
		// decision or ambiguity.
		reviewsAgreement bool
	}
)

// GetWorkspace returns the team's state, saved changes, and current requests
// for the project owner. A card or pending brief that failed to load has a
// warning, whose identity is available only from a readable matching brief.
// If repository inspection proves the project directory was replaced, the
// owner receives the workspace_replaced error to guide reopening.
func (c *ControlPlane) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_workspace")
	defer span.End()
	state, err := c.readProjectChanges(ctx, span, c.team.Owner)
	if err != nil {
		return nil, err
	}
	if count := len(state.unknown); count > 0 {
		span.SetAttributes(attribute.Int("highbay.unreadable_change_count", count))
		span.RecordError(fmt.Errorf("could not read %d saved changes", count))
		span.SetStatus(codes.Error, "read saved changes")
	}
	overview := c.workspaceOverview(ctx, state)
	overview.ConversationActivity = state.workspaceTeam.ConversationActivity
	// reading is the first-use readiness each row's action uses; once first
	// use ends it only says so. The change list already read the held
	// build's evidence, so only an initialization can still end first use
	// here.
	reading := adoptionReading{established: state.landed}
	if state.list.InitializingPhase == nil && !state.landed {
		c.initGate.RLock()
		if c.initPhase.Load() == nil {
			reading, err = c.readUnlandedAdoption(ctx)
			overview.Adoption = reading.adoption
		}
		c.initGate.RUnlock()
	}
	if err == nil {
		overview.HasCurrentDesign, err = c.workspaceHasCurrentDesign(ctx, state, overview, reading.inspection)
	}
	if errors.Is(err, ErrWorkspaceReplaced) {
		return nil, genhighbay.MakeWorkspaceReplaced(err)
	}
	// Each row's action comes from its saved request, as in the request's own view.
	saved := make(map[string]briefRecord, len(state.pendingBriefs))
	for _, brief := range state.pendingBriefs {
		saved[brief.ChangeID] = brief
	}
	for _, row := range overview.Designing {
		if row.State == "proposal" {
			if err == nil && c.initPhase.Load() == nil {
				if rowErr := c.addProposalStart(ctx, row, reading); rowErr != nil {
					span.RecordError(rowErr)
					span.SetStatus(codes.Error, "read proposal request")
				}
			}
			continue
		}
		row.Actions = &genhighbay.BriefActions{Notice: "none"}
		if brief, found := saved[row.ChangeID]; found && err == nil && c.initPhase.Load() == nil {
			var migration *genhighbay.RepositoryMigration
			if overview.Migration != nil && overview.Migration.FeatureChangeID != nil && *overview.Migration.FeatureChangeID == row.ChangeID {
				migration = overview.Migration
			}
			work, proposed, actionErr := c.readArchitectureBriefWork(brief)
			if actionErr == nil {
				var actions *genhighbay.BriefActions
				actions, actionErr = c.architectureAwareBriefActions(ctx, brief, work, proposed, reading, migration)
				if actionErr == nil {
					row.Actions = actions
				}
			}
			if actionErr != nil {
				span.RecordError(actionErr)
				span.SetStatus(codes.Error, "read request actions")
			}
		}
	}
	return overview, err
}

// addProposalStart gives a proposal's Work row in first use its request's
// delivery and, when the proposal was drafted on an earlier commit, the
// Start that the request's own page also offers (cardOffersStart).
func (c *ControlPlane) addProposalStart(
	ctx context.Context, row *genhighbay.WorkspaceChange, reading adoptionReading,
) error {
	brief, found, err := c.lookupOwnedBrief(c.team.Owner, row.ChangeID)
	if err != nil || !found {
		return err
	}
	work, proposed, err := c.readArchitectureBriefWork(brief)
	if err != nil || !proposed || reading.adoption == nil && work.state != architectureBriefRefresh {
		return err
	}
	actions, err := c.architectureAwareBriefActions(ctx, brief, work, proposed, reading, nil)
	if err == nil {
		row.Delivery, row.Actions = brief.deliveryResult(), actions
	}
	return err
}

// waitingAgreementDetails exposes required fixes only when their exact
// revisions are already waiting agreements the owner can set aside here.
func (state *projectChanges) waitingAgreementDetails() *genhighbay.WaitingAgreementDetails {
	agreements := make(map[buildAgreement]*genhighbay.BuildAgreement,
		len(state.agreements.Waiting)+len(state.agreements.Preparing))
	for _, group := range [][]*genhighbay.BuildAgreement{state.agreements.Waiting, state.agreements.Preparing} {
		for _, agreement := range group {
			agreements[buildAgreement{ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision}] = agreement
		}
	}
	details := &genhighbay.WaitingAgreementDetails{
		OrderBlocker: state.agreements.Blocker, ApprovalBlockers: []*genhighbay.BuildAgreement{},
	}
	for _, fix := range state.requiredFixes {
		if agreement := agreements[buildAgreement{ChangeID: fix.ChangeID, RequestRevision: fix.RequestRevision}]; agreement != nil {
			details.ApprovalBlockers = append(details.ApprovalBlockers, agreement)
		}
	}
	return details
}

// workspaceOverview groups the owner's saved changes and exact agreements.
func (c *ControlPlane) workspaceOverview(ctx context.Context, state *projectChanges) *genhighbay.WorkspaceOverview {
	list := state.list
	overview := &genhighbay.WorkspaceOverview{
		Version: list.Version, Team: state.workspaceTeam.Snapshot, Unreadable: state.unknown,
		Activity:            nonNilSlice(state.activity),
		TestRepair:          state.testRepair,
		TesterCheckRecovery: state.testerRecovery,
		WorkingCopyUpdates:  state.copyUpdates,
		DiscardedRepairs:    nonNilSlice(state.discardedRepairs),
		Migration:           state.migration,
		Designing:           []*genhighbay.WorkspaceChange{},
		ReadyProposals:      []*genhighbay.WorkspaceProposal{},
		Merged:              nonNilSlice(state.mergedChanges),
		HasCurrentDesign:    len(state.mergedChanges) > 0,
		CurrentDesignSource: state.currentDesign,
		Waiting:             []*genhighbay.WorkspaceAttention{},
		TargetBranch:        list.TargetBranch, TargetBranchCommit: state.targetBranchCommit, InitializingPhase: list.InitializingPhase,
		ReadyAgreements: state.agreements.Ready, WaitingAgreements: state.agreements.Waiting,
		PreparingAgreements: state.agreements.Preparing, SetAsideAgreements: state.agreements.SetAside,
		CheckableMerges:    nonNilSlice(state.checkableMerges),
		AgreementSummaries: state.agreements.Summaries, WaitingAgreementDetails: state.waitingAgreementDetails(),
	}
	// Pending briefs have no proposed Change Card, and list.Designing holds one
	// row per pending brief.
	stages := make(map[string]genhighbay.ChangeStage, len(state.pendingBriefs))
	for _, brief := range state.pendingBriefs {
		stages[brief.ChangeID] = brief.changeStage(false)
	}
	for _, brief := range list.Designing {
		overview.Designing = append(overview.Designing, &genhighbay.WorkspaceChange{
			ChangeID: brief.ChangeID, Summary: brief.Summary, State: stages[brief.ChangeID], Delivery: brief.Delivery,
			Actions: &genhighbay.BriefActions{Notice: "none"},
		})
	}

	for _, record := range state.records {
		card := record.card
		proposal := record.latest()
		latest := proposal.card
		for _, updateID := range record.designUpdatesAwaitingOwner() {
			overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
				Request: genhighbay.NewWorkspaceRequestDesignUpdate(&genhighbay.WorkspaceDesignUpdate{
					ChangeID: card.ChangeID, RequestRevision: latest.RequestRevision,
					Summary: latest.Summary, UpdateID: updateID,
				}),
			})
		}
		if latest.Status == StatusNeedsConfirmation {
			row := &genhighbay.WorkspaceChange{
				ChangeID: latest.ChangeID, Summary: latest.Summary, State: "proposal",
				RequestRevision: new(latest.RequestRevision), Actions: &genhighbay.BriefActions{Notice: "none"},
			}
			if record.proposalDeferred() {
				row.Deferral = &genhighbay.ProposalDeferral{QuestionKeys: []string{}}
			}
			overview.Designing = append(overview.Designing, row)
			if err := c.appendProposalRequests(ctx, state, overview, record, row); err != nil {
				span := trace.SpanFromContext(ctx)
				span.RecordError(err)
				span.SetStatus(codes.Error, "read proposal agreement")
			}
		}
		if list.OpenBuild != nil && list.OpenBuild.ChangeID == card.ChangeID {
			summary, _ := record.agreementSummary(list.OpenBuild.RequestRevision)
			addWorkspaceBuild(overview, summary, list.OpenBuild, state)
		}
	}
	slices.SortFunc(overview.Designing, func(a, b *genhighbay.WorkspaceChange) int {
		return state.briefSubmissions.compare(a.ChangeID, b.ChangeID)
	})
	for _, request := range state.terminalRequests {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestAgent(request),
		})
	}
	for _, request := range state.workspaceTeam.PersonQuestions {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestPersonQuestion(request),
		})
	}
	return overview
}

// workspaceTerminalRequests selects the terminal requests shared by Needs you and activity.
func workspaceTerminalRequests(state *projectChanges) []*genhighbay.WorkspaceAgentRequest {
	composeAgentStates(state.workspaceTeam, state.agentWorkContext())
	var requests []*genhighbay.WorkspaceAgentRequest
	for _, role := range state.workspaceTeam.Snapshot.Roles {
		kind, summary, ok := workspaceRoleAttention(role.AgentState)
		if !ok {
			continue
		}
		requests = append(requests, &genhighbay.WorkspaceAgentRequest{
			Role: role.Role, Handle: role.Handle, ServiceKey: role.ServiceKey, Kind: kind, Summary: summary,
		})
	}
	return requests
}

// agentWorkContext adds the Architect's saved requests to the work read from
// the build, including assignments whose original brief cannot be shown.
func (state *projectChanges) agentWorkContext() roleAttentionContext {
	work := state.agentWork
	work.architectOwesWork = state.architectOwesWork
	work.pendingBriefs = state.pendingBriefs
	return work
}

// workspaceHasCurrentDesign reports whether the project has an evaluated design
// to read under Current design: either a merged Highbay change or a committed
// Golden Path design whose services already exist.
func (c *ControlPlane) workspaceHasCurrentDesign(
	ctx context.Context,
	state *projectChanges,
	overview *genhighbay.WorkspaceOverview,
	insp repoclass.Inspection,
) (bool, error) {
	if len(overview.Merged) > 0 {
		return true, nil
	}
	if state.list.InitializingPhase != nil {
		return false, nil
	}
	if insp.Class == "" {
		c.workspaceMu.RLock()
		defer c.workspaceMu.RUnlock()
		var err error
		insp, _, err = c.inspectAdoption(ctx)
		if err != nil {
			return false, err
		}
	}
	return insp.Class == repoclass.ClassGoaGoldenPath &&
		insp.Source == repoclass.SourceCommittedTree && len(insp.Goa.ServiceDesignKeys) > 0, nil
}

// addWorkspaceBuild puts the open build and its current requests on the workspace.
func addWorkspaceBuild(
	overview *genhighbay.WorkspaceOverview, summary string,
	open *genhighbay.OpenBuildSummary, state *projectChanges,
) {
	held, target := state.held, state.target
	build := &genhighbay.WorkspaceOpenBuild{
		ChangeID: open.ChangeID, RequestRevision: open.RequestRevision, StartedAt: open.StartedAt,
		TargetProgress: target,
	}
	overview.OpenBuild = build
	if target != nil {
		for _, blocker := range target.WorkerBlockers {
			if review, ok := blocker.Blocker.AsWorkingCopyReview(); ok {
				overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
					Request: genhighbay.NewWorkspaceRequestWorkingCopyReview(&genhighbay.WorkspaceWorkingCopyReview{
						TargetID: target.Target.ID, ReviewID: review.ID,
					}),
				})
			}
		}
		if startup := workspaceServiceStartup(target); startup != nil {
			overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
				Request: genhighbay.NewWorkspaceRequestServiceStartup(startup),
			})
		}
	}
	if target != nil && target.PreviousTarget != nil {
		return
	}
	if total := len(held.Slices); total > 0 {
		checked := 0
		for _, slice := range held.Slices {
			if slice.State == "checked" {
				checked++
			}
		}
		build.CheckedSlices, build.TotalSlices = &checked, &total
	}
	if passed := state.workspacePassingBuild(); passed != nil {
		var nextFix *genhighbay.WorkspaceProposal
		if len(state.requiredFixes) > 0 {
			nextFix = state.requiredFixes[0]
		}
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestVerdict(&genhighbay.WorkspaceVerdict{
				ChangeID: open.ChangeID, Summary: summary, RequestRevision: open.RequestRevision,
				StartedAt: open.StartedAt, RunID: passed.RunID, TargetID: target.Target.ID,
				EarlyAgreementReview: held.EarlyAgreementReview,
				WaitingEnhancement:   state.waitingEnhancement, BlockingDefectProposal: nextFix,
			}),
		})
	}
}

// workspaceServiceStartup selects the startup action the owner can take on the
// open target. A pending proposal comes before retrying an earlier attempt.
func workspaceServiceStartup(target *genhighbay.BuildTargetProgress) *genhighbay.WorkspaceServiceStartup {
	if target.Paused {
		return nil
	}
	if startup := target.ServiceStartup; startup != nil {
		switch startup.Progress.Kind() {
		case genhighbay.ServiceStartupProgressKindFirstReview, genhighbay.ServiceStartupProgressKindUpdateReview:
			return &genhighbay.WorkspaceServiceStartup{TargetID: target.Target.ID, Action: "review"}
		}
	}
	if target.Phase != "verification_blocked" || target.Verification == nil {
		return nil
	}
	latest := target.Verification.LatestAttempt
	if !latest.InputsCurrent || latest.StartupFailure == nil {
		return nil
	}
	return &genhighbay.WorkspaceServiceStartup{TargetID: target.Target.ID, Action: "retry"}
}

// workspacePassingBuild returns the passing build that needs the owner's verdict.
func (state *projectChanges) workspacePassingBuild() *genhighbay.BuildPassed {
	if state.held == nil || state.target == nil || state.target.PreviousTarget != nil {
		return nil
	}
	passed, _ := state.held.Taking.AsPassed()
	return passed
}

// designUpdatesAwaitingOwner lists the IDs of the card's Design updates that
// stopped for the owner's decision: a conflict, a reopened Decision, or an
// edit the Architect cannot apply. Needs you lists each one, even while the
// proposal's review is postponed, and ProjectStatus names them before the
// proposal. A pending or applying update waits on the Architect instead.
func (r storedChangeCard) designUpdatesAwaitingOwner() []string {
	var ids []string
	revision := r.latest().card.RequestRevision
	for _, update := range r.designUpdates {
		if update.overlapStatusFor(revision).Kind() == genhighbay.DesignUpdateStateKindNeedsAttention {
			ids = append(ids, update.Item.UpdateID)
		}
	}
	return ids
}

// appendProposalRequests exposes the proposal's saved recovery on Work and
// puts currently required actions in Needs you unless the owner deferred it.
// The proposal remains available for Agreement when a waiver is possible.
func (c *ControlPlane) appendProposalRequests(
	ctx context.Context,
	state *projectChanges,
	overview *genhighbay.WorkspaceOverview,
	record storedChangeCard,
	row *genhighbay.WorkspaceChange,
) error {
	card := record.latest().card
	request, err := c.proposalRequest(ctx, state.records, record, overview.Team)
	row.ReviewRecovery = request.reviewRecovery
	row.SeparateRepair = request.separateRepair
	deferral := row.Deferral
	if deferral != nil {
		deferral.AgreementReady = request.agreementState == "ready"
	}
	proposal := &genhighbay.WorkspaceProposal{ChangeID: card.ChangeID, Summary: card.Summary, RequestRevision: card.RequestRevision}
	if request.reviewRecovery != nil && deferral == nil {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestReviewRecovery(proposal),
		})
	}
	for _, question := range request.questions {
		if deferral != nil {
			deferral.QuestionKeys = append(deferral.QuestionKeys, question.key)
			continue
		}
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestQuestion(&genhighbay.WorkspaceQuestion{
				ChangeID: card.ChangeID, Summary: card.Summary, RequestRevision: card.RequestRevision,
				DecisionKey: question.key, Prompt: question.prompt,
			}),
		})
	}
	if (request.architectureChoice != "" || request.reviewDependencies) && deferral == nil {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestProposal(proposal),
		})
	}
	if err != nil || (request.agreementState != "ready" && request.agreementState != "skeptic_running") {
		return err
	}
	overview.ReadyProposals = append(overview.ReadyProposals, proposal)
	// A waiver stays reachable on the proposal while the Skeptic owns the next step.
	if request.agreementState == "ready" && len(request.questions) == 0 && deferral == nil {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestProposal(proposal),
		})
	}
	return nil
}

// proposalRequest derives what record's latest revision, a proposal waiting
// for confirmation, asks of its owner now. GetWorkspace lists the result in
// Needs you and ready proposals, and ProjectStatus names it. records are the
// owner's cards whose original brief can be read, the cards GetWorkspace
// shows. The proposal reads the evaluation for its own draft source. When an agreement read
// fails, the questions found before it come back with the error. The caller
// must not hold c.mu.
func (c *ControlPlane) proposalRequest(
	ctx context.Context, records []storedChangeCard, record storedChangeCard,
	team *genhighbay.TeamSnapshot,
) (proposalRequest, error) {
	var request proposalRequest
	revision := record.latest()
	request.reviewRecovery = reviewRecovery(revision.attemptedReviewID(), team)
	card := revision.card
	workflow, err := record.revisionWorkflow(revision)
	if err != nil {
		return request, err
	}
	// A queued choice already records the user's response. An update's open
	// question has its own request in Needs you.
	handled := make(map[string]bool)
	for _, update := range record.designUpdates {
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
		default:
			continue
		}
		for answer := range answersForUpdate(update) {
			handled[answer.DecisionKey] = true
		}
		if key := earlierChoiceKey(update.Item.Input); key != "" {
			handled[key] = true
		}
		if waiting, ok := update.Item.Status.AsNeedsAttention(); ok {
			if question, ok := waiting.Attention.AsOpenedQuestion(); ok {
				handled[question.QuestionID] = true
			}
		}
	}
	question := func(key, prompt string, reviewsAgreement bool) {
		if !handled[key] {
			request.questions = append(request.questions, proposalQuestion{
				key: key, prompt: prompt, reviewsAgreement: reviewsAgreement,
			})
		}
	}
	c.mu.RLock()
	assessment, err := c.assessWorkflowDecisions(record, revision, workflow)
	c.mu.RUnlock()
	if err != nil {
		return request, err
	}
	questionBlocksAgreement := false
	if workflow != nil {
		for _, decision := range workflow.Decisions {
			if decision == nil {
				continue
			}
			questionBlocksAgreement = questionBlocksAgreement || assessment.blocks(decision)
			if assessment.question(decision.Key) {
				question(decision.Key, decision.Prompt, false)
			}
		}
	}
	for _, removal := range assessment.removals {
		questionBlocksAgreement = true
		if assessment.question(removal.DecisionKey) {
			question(removal.DecisionKey, fmt.Sprintf("Keep the earlier choice or remove this Decision? %s", removal.Prompt), true)
		}
	}
	for _, review := range record.earlierAnswerReviews() {
		if review.Change == "removed" {
			questionBlocksAgreement = true
			question(review.Previous.QuestionID, "Keep the earlier choice or remove this question? "+review.Previous.Question, true)
		}
	}
	if record.agreedObligationCount() > 0 {
		questionBlocksAgreement = true
	}
	// One Needs-you entry per proposed revision for every example and
	// preserved-behavior review it carries, keyed to the one step that
	// lists them all. Answers save per row, so the entry leaves once every
	// row has a saved choice, even before the Architect applies them.
	exampleReviews := record.earlierExampleReviews()
	preservedReviews := record.earlierPreservedReviews()
	if obligations := len(exampleReviews) + len(preservedReviews); obligations > 0 {
		settled := true
		for _, review := range exampleReviews {
			settled = settled && handled[review.Previous.ExampleID]
		}
		for _, review := range preservedReviews {
			settled = settled && handled[review.Previous.Text]
		}
		if !settled {
			thing := "things"
			if obligations == 1 {
				thing = "thing"
			}
			question("earlier-agreements", fmt.Sprintf("This revision changes %d %s you agreed to", obligations, thing), true)
		}
	}
	accepted, pending := record.answers.views(card.Ambiguities)
	for _, ambiguity := range card.Ambiguities {
		if _, answered := accepted[ambiguity.ID]; answered {
			continue
		}
		questionBlocksAgreement = true
		if _, waiting := pending[ambiguity.ID]; !waiting {
			question(ambiguity.ID, ambiguity.Question, false)
		}
	}
	if len(pending) != 0 {
		questionBlocksAgreement = true
	}
	c.mu.RLock()
	architectureBlocker, err := c.architectureAgreementBlocker(ctx, record)
	if err == nil && architectureBlocker != nil && record.drawingReviewForProposal() != nil {
		request.separateRepair, err = c.separateArchitectureRepair(ctx, record, revision, true)
		switch request.separateRepair.Kind() {
		case genhighbay.SeparateArchitectureRepairKindReadyToContinue:
			request.architectureChoice = "Continue this feature on the current commit."
		case genhighbay.SeparateArchitectureRepairKindExternalMerge:
			request.architectureChoice = "The drawing review merged outside Highbay. Refresh the feature on the current commit."
		case genhighbay.SeparateArchitectureRepairKindNewCheckout:
			request.architectureChoice = "Review the current checkout and ask for a fresh proposal."
		case genhighbay.SeparateArchitectureRepairKindCheckoutChanged:
			request.architectureChoice = "Open the feature proposal to see the branch and commit the drawing review needs."
		case genhighbay.SeparateArchitectureRepairKindCheckoutRequired:
			request.architectureChoice = "Check out a local branch to continue this feature."
		case genhighbay.SeparateArchitectureRepairKindLandingUnavailable:
			request.architectureChoice = "Highbay couldn’t read the drawing review status. Open the feature to refresh it."
		case genhighbay.SeparateArchitectureRepairKindRevisingFeature:
			refresh, _ := request.separateRepair.AsRevisingFeature()
			if refresh.Notice != "none" {
				request.architectureChoice = "Open the feature to send the Architect its refresh notice."
			} else if team != nil && slices.ContainsFunc(team.Roles, func(role *genhighbay.TeamRoleState) bool {
				if role == nil || role.Role != "guide" || role.Availability != "stopped" {
					return false
				}
				return role.LaunchAction.Kind() == genhighbay.AgentLaunchActionKindStart
			}) {
				request.architectureChoice = "Open the feature and start the Architect from Models."
			}
		}
	} else if err == nil && architectureBlocker != nil && architectureBlocker.TargetKey == nil {
		request.architectureChoice = architectureBlocker.Message
	}
	c.mu.RUnlock()
	if err != nil {
		return request, err
	}
	if questionBlocksAgreement || architectureBlocker != nil || record.designUpdateAgreementBlocker() != nil {
		return request, nil
	}
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	opState, _ := c.proposalOpState(records, record.owner, card.ChangeID, wsDir, wsDev, wsIno)
	if opState == storyRefreshStateRunning || opState == storyRefreshStateFailed {
		return request, nil
	}
	c.mu.RLock()
	programs, err := c.bindAgreementPrograms(record.owner, revision, workflow)
	c.mu.RUnlock()
	if err != nil {
		return request, err
	}
	programs, err = c.checkAgreementPrograms(ctx, programs, revision)
	if err != nil {
		return request, err
	}
	if workflow != nil {
		refreshState, diagnostics := effectiveWorkflowRefreshState(workflow, revision.designCommit != "", "", nil)
		revision.evaluation.workflow = workflow
		c.mu.RLock()
		baseline, err := c.studioAgreementBaseline(ctx, record, revision, record.proposed != nil)
		c.mu.RUnlock()
		if err != nil {
			return request, err
		}
		serviceChanges, err := c.agreementServiceChanges(ctx, &baseline, revision, workflow)
		if err != nil {
			return request, err
		}
		diagnostics = agreementDesignDiagnostics(baseline, workflow, serviceChanges, diagnostics)
		revision.skepticFindings = record.skepticFindingsOnRevision(revision, revision.skepticFindings)
		var dependencyBlocker *genhighbay.StudioAgreementBlocker
		if revision.needsDependencyComparison() {
			dependencyBlocker = dependencyComparisonBlocker(
				dependencyComparisonFailure(revision, errProposalDependencyBasis).current,
			)
		}
		readiness := computeAgreementFromWorkflow(
			revision, workflow, assessment, baseline, serviceChanges,
			refreshState, diagnostics, programs.blocker(), dependencyBlocker,
		)
		request.agreementState = readiness.State
		// An existing program holds Agree whatever the owner chooses about the
		// architecture, so its step replaces that choice.
		if programs.refusal != "" {
			request.architectureChoice = programs.ownerStep(readiness)
		} else {
			for _, blocker := range readiness.Blockers {
				if blocker.Kind == "architecture_choice" {
					request.architectureChoice = blocker.Message
					break
				}
			}
		}
		request.reviewDependencies = dependencyBlocker != nil && len(request.questions) == 0 &&
			request.reviewRecovery == nil && request.architectureChoice == ""
		return request, nil
	}
	request.agreementState = "ready"
	return request, nil
}
