// This file binds the project-owned team to user operations and read-only assignment facts.
package controlplane

import (
	"context"
	"errors"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/agentstate"
	"go.opentelemetry.io/otel/codes"
)

type (
	// SkepticQueueRead records delivery for the sampled result actually served.
	// Assignment serves the first owed review. NoWork names the exact archived
	// reviews excluded by landing and reports whether the team should recheck work.
	SkepticQueueRead struct {
		Assignment func(AssignmentGeneration)
		NoWork     func([]AssignmentGeneration) bool
	}

	// Team owns the project's in-memory team. Generated endpoint policy owns authorization.
	// BindAssignments installs the owner's read-only assignment reader before the
	// server listens. Supervise returns nil when either of its owning lifetimes
	// ends; a non-nil error means unexpected failure and permits a bounded retry.
	//
	// ReadTeam and ReadConversation return what the owner last observed and
	// start no call to herdr-core or Chorus, so the change list may read both
	// on every poll. SendMessage posts the user's message to the project's
	// Chorus channel and starts a missing guide first when the message is for
	// the guide or the whole team; answers are the recorded answers of a
	// revise_answers context in question order, nil for every other message,
	// and the message names them by question text. RestartRole ends and replaces
	// a role's managed terminal while refusing sessions Highbay did not start.
	// CreateTerminalTicket mints the single-use value AttachTerminal consumes;
	// AttachTerminal relays one viewer's frames until either side ends the
	// stream. The owner returns the generated errors each operation declares.
	Team interface {
		BindAssignments(AssignmentReader)
		ReadTeam(context.Context) (*genhighbay.TeamSnapshot, error)
		ReadWorkspaceTeam(context.Context) (WorkspaceTeam, error)
		// RecordRoleActivity publishes one authenticated work step. caller names
		// the registered handle, program, and relay terminal. Each Builder tracks
		// independent activity. build identifies the worker's current build and
		// is nil for the Architect and Skeptic. The returned callback ends the
		// call as end says. A refusal only ends the call. An accepted result
		// replaces the role's last result, unless a call that started later
		// already replaced it, so an earlier call never changes newer work.
		// savedChangeID and completedActivity apply only to RoleStepRetain. It
		// is nil when the owner publishes no step, for example for a program
		// that no longer runs the role.
		RecordRoleActivity(
			ctx context.Context, caller Principal, changeID, activity string, build *BuildIdentity,
		) (finish func(end RoleStepEnd, savedChangeID, completedActivity string))
		// RecordRoleProgress publishes an authenticated agent's current plain-English
		// work headline and checklist. program and terminal are the caller's
		// Principal.Program and Principal.Terminal. Builder and Tester reports
		// belong to the saved assignment that was current when they were
		// accepted. The owner sets the report's time upon acceptance. A failure
		// leaves the prior accepted report in place; the owner refuses a report
		// from a program that no longer runs the role with architect_replaced.
		RecordRoleProgress(
			role, callerID, program, terminal string, progress *genhighbay.TeamRoleProgress, work *BuildWork,
		) error
		ReadConversation(ctx context.Context) (*genhighbay.TeamConversation, error)
		SendMessage(
			ctx context.Context, p *genhighbay.SendTeamMessagePayload, answers []RequestedAnswer,
		) (*genhighbay.TeamMessage, error)
		// SendVerificationReply resolves the check at dispatch and posts to its
		// one registered Builder using the same Project channel send as other messages.
		SendVerificationReply(
			context.Context, *genhighbay.SendTeamMessagePayload, VerificationReplySourceReader,
		) (*genhighbay.TeamMessage, error)
		// AskPersonQuestion saves one agent's question to the person, posts it
		// to Project channel as a service message, and returns every answer to
		// this agent's earlier questions that no earlier result delivered.
		AskPersonQuestion(
			ctx context.Context, role, handle, question, context string,
			subject *genhighbay.PersonQuestionSubject,
		) (*genhighbay.AskPersonResult, error)
		// WithdrawPersonQuestion withdraws the calling agent's own open
		// question and returns the agent's undelivered answers.
		WithdrawPersonQuestion(
			ctx context.Context, role, handle, questionID, reason string,
		) (*genhighbay.WithdrawQuestionResult, error)
		// PendingPersonAnswers returns one handle's undelivered answers
		// without deleting them, so a waiting work read can end when an
		// answer arrives.
		PendingPersonAnswers(
			ctx context.Context, handle string,
		) ([]*genhighbay.PersonQuestionAnswer, error)
		// TakePersonAnswers deletes and returns one handle's undelivered
		// answers in the same save that delivers them; a failed save
		// delivers nothing. Work reads drain through it at finalize,
		// beside ask_person and withdraw_question.
		TakePersonAnswers(
			ctx context.Context, handle string,
		) ([]*genhighbay.PersonQuestionAnswer, error)
		// DismissPersonQuestion silently dismisses one open person question
		// from Needs you without posting to Chorus or waking any agent.
		DismissPersonQuestion(context.Context, string) error
		// WakeArchitect delivers a saved task through a new terminal's
		// first instruction or a notice in Project channel.
		WakeArchitect(context.Context, ArchitectNotice) error
		// StartTestRepairWorker binds and starts a credential for one isolated repair.
		StartTestRepairWorker(ctx context.Context, handle, folder string, reason genhighbay.RepairReasonKind) error
		// RepositoryWorkerNeedsResume observes whether an exact repair or cleanup worker stopped.
		RepositoryWorkerNeedsResume(kind CallerKind, handle string) bool
		// StopTestRepairWorker removes only the terminal and credential for this repair.
		StopTestRepairWorker(ctx context.Context, handle string) error
		// StartLegacyCleanupWorker launches the dedicated cleanup worker in its isolated module.
		StartLegacyCleanupWorker(ctx context.Context, handle, folder string) error
		// StopLegacyCleanupWorker stops one cleanup worker and revokes its credential.
		StopLegacyCleanupWorker(ctx context.Context, handle string) error
		// PrepareAgentModels validates model preferences against installed clients.
		// The returned write saves them without probing processes or reading
		// assignments, so the caller can commit them under the change lock.
		PrepareAgentModels(context.Context, map[string]*genhighbay.RoleAgentModel) (func() error, error)
		// SetAgentPermissions saves an explicit permission edit for the selected executable.
		SetAgentPermissions(context.Context, string, *genhighbay.RoleAgentModel, bool) error
		// StartRole starts only the selected eligible role. A stale call
		// cannot replace a running or attached terminal.
		StartRole(context.Context, *genhighbay.StartTeamRolePayload) error
		// SaveParallelBuilderLimit sets the cap future build plans read.
		SaveParallelBuilderLimit(context.Context, int) error
		StartAgents(context.Context, map[string]*genhighbay.RoleAgentChoice) (*genhighbay.ProjectTeam, error)
		// StartBuildWorkers starts missing workers only for the specified ready target.
		StartBuildWorkers(context.Context, genhighbay.BuildTargetID) error
		// AssignmentNotified reports whether Chorus accepted a notice for this generation.
		AssignmentNotified(AssignmentGeneration) bool
		// SkepticQueueReadBlocked records a served failure on the historical
		// queue so a later successful assignment observation can wake the agent.
		SkepticQueueReadBlocked()
		// BeginSkepticQueueRead captures delivery state before sampling work.
		// Record only the selected result when it reaches a live caller.
		BeginSkepticQueueRead() SkepticQueueRead
		// EnsureSkeptic holds the project's role launch lock while the Change Card
		// owner checks its review, calls start, and records the outcome. Start
		// makes one read-only Skeptic available to receive the project's queue.
		EnsureSkeptic(ctx context.Context, review func(ctx context.Context, start func() error) error) error
		// RestartRole replaces the managed terminal the owner saw, or starts
		// the role if it has stopped. A newer terminal remains running.
		RestartRole(context.Context, *genhighbay.RestartTeamRolePayload) (*genhighbay.RestartTeamRoleResult, error)
		// CreateTerminalTicket links one browser session to the selected agent's terminal.
		CreateTerminalTicket(context.Context, *genhighbay.CreateTerminalTicketPayload) (*genhighbay.TerminalTicketResult, error)
		AttachTerminal(context.Context, *genhighbay.AttachRoleTerminalPayload, genhighbay.AttachRoleTerminalServerStream) error
		ListAgentOptions(context.Context) (*genhighbay.ListTeamAgentOptionsResult, error)

		// ListInstalledAgents returns presence and role choices without probing clients.
		ListInstalledAgents(context.Context) (*genhighbay.ListTeamInstalledAgentsResult, error)

		// ListInstalledAgentClients reads families for independence checks.
		ListInstalledAgentClients(context.Context) ([]string, error)
		DismissNotice(context.Context, string) error
		StopWorkers(context.Context, BuildIdentity) error
		Close() error
		RegisterBuildRoles(context.Context, BuildFolders) error
		Supervise(context.Context, AssignmentReader, chan struct{}) error
	}
	// WorkspaceTeam pairs the roles, pending in-flight operation keys, and
	// open person questions so the owner sees one current attention list.
	WorkspaceTeam struct {
		// Snapshot contains the roles and history version for the project read.
		Snapshot *genhighbay.TeamSnapshot
		// ConversationActivity records readable incoming positions from the same
		// Chorus observation as Snapshot. It is nil without a connected view.
		ConversationActivity *genhighbay.ConversationActivity
		// PendingActivities marks role slots (keyed by RoleActivityKey) whose
		// exposed Activity is an in-flight Highbay operation that has not
		// completed yet.
		PendingActivities map[string]bool
		// ObservedWork pairs a role's observed assignment or managed initial
		// task with its snapshot. It is internal to workspace activity selection.
		ObservedWork map[string]ObservedWorkspaceWork
		// EndedManagedWorkers identifies workers with one ended managed
		// terminal. A zero attempt means no automatic start has been tried.
		EndedManagedWorkers map[string]WorkerRestartAttempt
		// PersonQuestions holds each open person question once, in the order asked.
		PersonQuestions []*genhighbay.PersonQuestionRequest
	}
	// WorkerRestartAttempt records one automatic start for a saved assignment.
	WorkerRestartAttempt struct {
		// TargetID identifies the accepted target the attempt was made for.
		TargetID genhighbay.BuildTargetID
		// Generation identifies the specific unread assignment attempted.
		Generation string
		// AwaitingTerminal means the start succeeded and the observation
		// still shows the ended terminal it replaced.
		AwaitingTerminal bool
	}
	// ObservedWorkspaceWork records which saved work the observed role owns.
	ObservedWorkspaceWork struct {
		AssignedTarget genhighbay.BuildTargetID
		// BoundBuild tracks registration while no assignment is served, such as during pause.
		BoundBuild BuildIdentity
		LaunchTask ArchitectTask
		// Observation carries session signals that do not belong on the wire.
		Observation agentstate.Observation
		// LastReport is the saved report Activity shows as dated history for
		// a role Highbay does not see working. Nil when the role has none, or
		// when a new program, assignment or completed turn ended it.
		LastReport *genhighbay.AgentReport
	}
	// BuildFolders selects the roles a build adds to the project-owned team.
	// Its cases carry only working folders and initial service-slice bindings:
	// admission cannot name the guide, duplicate a folder, or supply credentials
	// or first messages. Registration saves these exact worker roles and folders,
	// revoking unused worker credentials from earlier builds. It starts no
	// terminal; StartAgents owns that phase.
	BuildFolders interface {
		buildFolders()
	}
	// BuilderWorkerSlot binds one Builder working copy slot (0 for a single
	// builder copy, 1..4 for parallel slice copies) to its initial service key.
	BuilderWorkerSlot struct {
		Slot       int
		Folder     string
		ServiceKey string
	}
	// SliceBuilders admits 1..4 Studio service-slice Builder worker copies and,
	// when TestWriterFolder is non-empty, the independent Tester copy.
	SliceBuilders struct {
		Builders         []BuilderWorkerSlot
		TestWriterFolder string
	}
	// TestWriterOnly admits only the Tester copy when a 4-layer Studio change
	// updates Flows or Concrete Examples without modifying any service contract.
	TestWriterOnly struct {
		TestWriterFolder string
	}
	// TestWriterForTarget adds the Tester copy after a target with checked
	// service work switches to replacement tests.
	TestWriterForTarget struct {
		TargetID         genhighbay.BuildTargetID
		TestWriterFolder string
	}
	// TeamBinding associates the one team owner with its immutable resource owner.
	// The composition root binds it once before New; it never creates user credentials.
	TeamBinding struct {
		Owner   string
		Service Team
	}
	// TeamAssignments reports which workers have work and the exact work or
	// outcomes that can be announced to them.
	TeamAssignments struct {
		// BuildIdentity selects the currently observed saved build, including a dropped one.
		BuildIdentity *BuildIdentity
		// Target is the latest accepted build target, with its saved setup and pause.
		Target *genhighbay.BuildTarget
		// TargetReady means the saved target's preparation has finished.
		TargetReady bool
		// Merged and Dropped end workers only for the exact observed build.
		Merged  bool
		Dropped bool
		// Paused means the user stopped new work on the saved build.
		Paused bool
		// WorkerWorkBlocked means the current build temporarily cannot serve
		// material. Its delivery history still belongs to the same build.
		WorkerWorkBlocked bool
		// ReportCheckInFlight prevents another test-writer invocation while its report is checked.
		ReportCheckInFlight bool
		// VerificationInFlight prevents a builder invocation while verification runs.
		VerificationInFlight bool
		// LatestCompletedRunID identifies the latest finished run, including a run
		// that could not produce a report. LatestRunPassed is false for that failure.
		LatestCompletedRunID string
		LatestRunPassed      bool
		// SkepticHasWork reports whether at least one design review is known to be owed.
		SkepticHasWork bool
		// UnresolvedSkeptic contains exact reviews that still need build evidence.
		// Keep any existing delivery history for them without posting a notice.
		UnresolvedSkeptic []AssignmentGeneration
		// BuilderHasWork reports whether at least one builder currently has work on the open build.
		BuilderHasWork bool
		// TestWriterHasWork reports whether the test writer currently has work on the open build.
		TestWriterHasWork bool
		// WorkerHasWork maps each registered Builder handle to whether that worker slot currently has work;
		// nil on single-service non-Studio builds where BuilderHasWork governs the sole builder.
		WorkerHasWork map[string]bool
		// WorkerSlices maps each registered Builder handle to its currently assigned service_key.
		WorkerSlices map[string]string
		// WorkerTasks identifies current work by the same role or Builder slot
		// key used to store a worker's reported checklist.
		WorkerTasks map[string]BuildWork
		// Unread holds outcomes and work not yet read.
		Unread []AssignmentGeneration
		// Opened holds unfinished work already read. Each generation belongs
		// to only one of these lists.
		Opened []AssignmentGeneration
	}
	// BuildIdentity distinguishes the numbered builds of one change without
	// exposing work content.
	BuildIdentity struct {
		ChangeID  string
		StartedAt time.Time
	}
	// BuildWork identifies a Builder's slice or a Tester's report cycle. The
	// same work can span multiple turns, and a slot can take different work
	// without starting a new build or terminal.
	BuildWork struct {
		BuildIdentity
		// TargetID names the accepted target whose work the actor can read.
		TargetID string
		// BaseGeneration distinguishes a slice before and after it adopts a new base.
		BaseGeneration int
		// ServiceKey pins a Builder slot's checklist to the assigned service.
		ServiceKey string
		// RepairRunID distinguishes repair of a service from its original work.
		RepairRunID string
		// ReportNumber distinguishes cycles of the Tester's assignment.
		ReportNumber int
	}
	// AssignmentGeneration names one work item or outcome. Handle is non-empty
	// when a specific Studio Builder worker slot owes the read. Generation is
	// opaque to the team owner and contains no work text, identifiers or findings.
	// NoticeKind selects the fixed wakeup wording for the kind of work owed.
	AssignmentGeneration struct {
		Role       string
		Handle     string
		Generation string
		NoticeKind string
		// Delivery says whether an initial notice or unfinished action remains.
		Delivery AssignmentDelivery
		// ChangeID identifies the change whose review needs the Architect.
		ChangeID string
		// ArchitectTask names the Architect's wake task when this generation
		// belongs to saved Architect work: a Design update or a brief correction.
		ArchitectTask *ArchitectTask
	}
	// AssignmentDelivery describes what the owning read still expects.
	AssignmentDelivery uint8
	// AssignmentReader returns the bound owner's current worker work and
	// assignment generations. An error means unknown, neither no_work nor an
	// empty owed set. Reading never marks work read.
	AssignmentReader func(context.Context) (TeamAssignments, error)
)

const (
	// AssignmentNoticeOnly is an unread outcome that requires no further action.
	AssignmentNoticeOnly AssignmentDelivery = iota
	// AssignmentUnreadWork can be announced and still needs the agent to act.
	AssignmentUnreadWork
	// AssignmentOpenedWork was already opened and still needs the agent to act.
	AssignmentOpenedWork
)

const (
	// NoticeAssignment selects the standard unread-assignment wakeup sentence.
	NoticeAssignment = ""
	// NoticeSkepticFollowup wakes the Architect for a review note without a Decision.
	NoticeSkepticFollowup = "skeptic_followup"
	// NoticeVerificationRepair selects the fixed wakeup sentence directing one
	// or more Studio Builders to inspect public verification findings and repair.
	NoticeVerificationRepair = "verification_repair"
	// NoticeVerificationHoldout selects the fixed build-level wakeup sentence
	// sent identically to every Studio Builder when only holdout checks failed.
	NoticeVerificationHoldout = "verification_holdout"
	// NoticeBuilderCopyReady wakes a Builder whose copy passed the owner's recheck.
	NoticeBuilderCopyReady = "builder_copy_ready"
	// NoticeBuilderBuildEnded wakes the exact Builder who owes a closure read.
	NoticeBuilderBuildEnded = "builder_build_ended"
)

// Unread reports whether the generation can be announced for the first time.
func (g AssignmentGeneration) Unread() bool {
	return g.Delivery != AssignmentOpenedWork
}

// Owed reports whether the agent still needs to act on the generation.
func (g AssignmentGeneration) Owed() bool {
	return g.Delivery == AssignmentUnreadWork || g.Delivery == AssignmentOpenedWork
}

// NextGeneration selects the first unread assignment that can start this
// ended worker once its target can serve work. An attempt settles that
// generation for the life of the target.
func (attempt WorkerRestartAttempt) NextGeneration(
	target genhighbay.BuildTargetID, role, handle string, work []AssignmentGeneration,
) string {
	for _, current := range work {
		if current.Delivery != AssignmentUnreadWork || current.Role != role ||
			current.Handle != "" && current.Handle != handle {
			continue
		}
		if attempt.TargetID == target && attempt.Generation == current.Generation {
			return ""
		}
		return current.Generation
	}
	return ""
}

// Generations visits every currently deliverable generation. Reading this
// projection does not change whether the owning agent has opened the work.
func (a TeamAssignments) Generations(yield func(AssignmentGeneration) bool) {
	for _, group := range [2][]AssignmentGeneration{a.Unread, a.Opened} {
		for _, generation := range group {
			if !yield(generation) {
				return
			}
		}
	}
}

// addGeneration keeps the initial notice and already opened work disjoint.
func (a *TeamAssignments) addGeneration(g AssignmentGeneration) {
	if g.Unread() {
		a.Unread = append(a.Unread, g)
	} else {
		a.Opened = append(a.Opened, g)
	}
}

// HasWork reports whether the named team role ("skeptic", "builder", or
// "test_writer") currently has pending work.
func (a TeamAssignments) HasWork(role string) bool {
	switch role {
	case "skeptic":
		return a.SkepticHasWork
	case "builder":
		return a.BuilderHasWork
	case "test_writer":
		return a.TestWriterHasWork
	default:
		return false
	}
}

// HasWorkForWorker reports whether a specific registered worker handle has
// pending work, checking per-slot WorkerHasWork on Studio slice builds before
// falling back to role-level HasWork.
func (a TeamAssignments) HasWorkForWorker(role, handle string) bool {
	if role == "builder" && len(a.WorkerHasWork) > 0 && handle != "" {
		return a.WorkerHasWork[handle]
	}
	return a.HasWork(role)
}

// RoleActivityKey identifies one role slot inside WorkspaceTeam.PendingActivities.
func RoleActivityKey(role, handle string) string {
	return role + "\x00" + handle
}

// GetTeam reads only the project owner's current snapshot and creates no team.
func (c *ControlPlane) GetTeam(ctx context.Context) (*genhighbay.TeamSnapshot, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	wt, err := team.ReadWorkspaceTeam(ctx)
	if err != nil {
		return nil, err
	}
	selected, err := c.projectStatusCard()
	if err != nil {
		return nil, err
	}
	if err := c.observeProjectStatusBuild(ctx, &selected); err != nil {
		return nil, err
	}
	c.retireSettledDesignWorkForRoles(ctx, wt.Snapshot, wt.PendingActivities)
	c.composeProgressMilestonesForSnapshot(ctx, wt)
	if err := c.composeStatusAgentStates(ctx, selected, wt); err != nil {
		return nil, err
	}
	return wt.Snapshot, nil
}

// GetTeamConversation returns the project's Chorus conversation as the team
// owner last read it.
func (c *ControlPlane) GetTeamConversation(ctx context.Context) (*genhighbay.TeamConversation, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	return team.ReadConversation(ctx)
}

// SendTeamMessage posts the user's message through the team owner, which
// starts a missing guide first, and turns a client-policy refusal of that
// start into the user's next step.
//
// It first checks p against the design's rules with the generated
// genhighbay.ValidateSendTeamMessagePayloadValue, so a Go caller gets the
// checks the HTTP decoder applies and no blank answer is ever recorded.
//
// A revise_answers context has its answers checked against the change's
// latest revision before the message is posted and recorded on it afterwards
// (requestedAnswers, recordAnswers), one such message at a time. A message
// that cannot be posted, or whose server stops while posting it, therefore
// records nothing, and no read reports answers as waiting for a guide who
// never heard of them.
func (c *ControlPlane) SendTeamMessage(
	ctx context.Context, p *genhighbay.SendTeamMessagePayload,
) (*genhighbay.TeamMessage, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	if err := genhighbay.ValidateSendTeamMessagePayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("Write a message or attach a file before sending."))
	}
	if reply, ok := p.Context.AsVerificationFailure(); ok {
		if p.To != "builder" || p.ServiceKey != nil || p.ReplyTo != nil || p.GuideChoice != nil {
			return nil, genhighbay.MakeUnprocessable(errors.New("A reply about a failed check goes to its assigned Builder."))
		}
		return team.SendVerificationReply(ctx, p, func(ctx context.Context) (VerificationReplySource, error) {
			return c.verificationReplySource(ctx, reply)
		})
	}
	if trial, ok := p.Context.AsLiveTarget(); ok {
		if p.To != "builder" || p.ServiceKey != nil {
			return nil, genhighbay.MakeUnprocessable(errors.New("Send a trial request to a Builder and select its service in the trial context."))
		}
		message := *p
		message.ServiceKey = trial.ServiceKey
		return postTeamMessage(ctx, team, &message, nil)
	}
	if p.ServiceKey != nil && p.To != "builder" {
		return nil, genhighbay.MakeUnprocessable(errors.New("service_key targets only a builder worker"))
	}
	requested, ok := p.Context.AsReviseAnswers()
	if !ok {
		return postTeamMessage(ctx, team, p, nil)
	}
	// ownedTeam admitted the caller, so the principal is present.
	principal, _ := PrincipalFromContext(ctx)
	c.answerSends.Lock()
	defer c.answerSends.Unlock()
	listed, answers, err := c.requestedAnswers(principal, requested)
	if err != nil {
		return nil, err
	}
	message, err := postTeamMessage(ctx, team, p, listed)
	if err != nil {
		return nil, err
	}
	if err := c.recordAnswers(requested, answers); err != nil {
		return nil, err
	}
	return message, nil
}

// SetParallelBuilderLimit saves the maximum for future builds without
// reassigning work or stopping a running agent.
func (c *ControlPlane) SetParallelBuilderLimit(
	ctx context.Context, p *genhighbay.SetParallelBuilderLimitPayload,
) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	return team.SaveParallelBuilderLimit(ctx, p.Limit)
}

// SetTeamAgentChoice saves the supplied preference without touching a terminal.
func (c *ControlPlane) SetTeamAgentChoice(
	ctx context.Context, p *genhighbay.SetTeamAgentChoicePayload,
) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	if p.Unattended != nil {
		return team.SetAgentPermissions(ctx, p.Role, p.Choice, *p.Unattended)
	}
	save, err := team.PrepareAgentModels(ctx, map[string]*genhighbay.RoleAgentModel{p.Role: p.Choice})
	if err != nil {
		return err
	}
	return save()
}

// StartTeamRole lets the project owner start one eligible selected role.
func (c *ControlPlane) StartTeamRole(ctx context.Context, p *genhighbay.StartTeamRolePayload) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	err = team.StartRole(ctx, p)
	var policy *TeamPolicyRefusal
	if errors.As(err, &policy) {
		return genhighbay.MakeUnprocessable(errors.New(policy.Step("then choose Start again.")))
	}
	return err
}

// RestartTeamRole replaces the authorized managed terminals or keeps an
// unlisted session. It maps coding-client settings that block launch to an
// actionable refusal.
func (c *ControlPlane) RestartTeamRole(ctx context.Context, p *genhighbay.RestartTeamRolePayload) (*genhighbay.RestartTeamRoleResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	result, err := team.RestartRole(ctx, p)
	var policy *TeamPolicyRefusal
	if errors.As(err, &policy) {
		return nil, genhighbay.MakeUnprocessable(errors.New(policy.Step("then choose Restart again.")))
	}
	return result, err
}

// CreateTerminalTicket mints the single-use value the page presents when it
// opens the role's terminal stream.
func (c *ControlPlane) CreateTerminalTicket(ctx context.Context, p *genhighbay.CreateTerminalTicketPayload) (*genhighbay.TerminalTicketResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	return team.CreateTerminalTicket(ctx, p)
}

// AttachRoleTerminal hands the upgraded connection to the team owner, which
// consumes the ticket and relays frames until the viewer or the terminal ends
// the stream.
func (c *ControlPlane) AttachRoleTerminal(ctx context.Context, p *genhighbay.AttachRoleTerminalPayload, stream genhighbay.AttachRoleTerminalServerStream) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	if p.ServiceKey != nil && p.Role != "builder" {
		return genhighbay.MakeTerminalUnavailable(errors.New("service_key targets only a builder worker"))
	}
	conn, ok := ctx.Value(terminalConnKey{}).(*terminalConn)
	if !ok {
		// Only NewHTTPHandler's terminal route opens this stream.
		return team.AttachTerminal(ctx, p, stream)
	}
	// However the relay ends, the viewer's connection is closed with it.
	err = team.AttachTerminal(ctx, p, &boundedTerminalStream{AttachRoleTerminalServerStream: stream, conn: conn})
	return errors.Join(err, conn.close())
}

// StartTeamAgents uses the project owner's existing repeatable team preparation
// and maps its typed client-policy refusal to an actionable user error.
func (c *ControlPlane) StartTeamAgents(ctx context.Context, p *genhighbay.StartTeamAgentsPayload) (*genhighbay.ProjectTeam, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	result, err := team.StartAgents(ctx, p.Choices)
	var policy *TeamPolicyRefusal
	if errors.As(err, &policy) {
		return nil, genhighbay.MakeUnprocessable(errors.New(policy.Step("then retry starting the agents.")))
	}
	return result, err
}

// DismissTeamNotice persists a project notice preference through its team owner.
func (c *ControlPlane) DismissTeamNotice(ctx context.Context, p *genhighbay.DismissTeamNoticePayload) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	return team.DismissNotice(ctx, p.Notice)
}

// postTeamMessage posts p through team with the answers of its revise_answers
// context, nil for any other message, and turns a client-policy refusal of
// the guide's start into the user's next step.
func postTeamMessage(
	ctx context.Context, team Team, p *genhighbay.SendTeamMessagePayload, answers []RequestedAnswer,
) (*genhighbay.TeamMessage, error) {
	message, err := team.SendMessage(ctx, p, answers)
	var policy *TeamPolicyRefusal
	if errors.As(err, &policy) {
		return nil, genhighbay.MakeUnprocessable(errors.New(policy.Step("then send your message again.")))
	}
	return message, err
}

// buildFolders seals the Studio slice-builders case to this package.
func (SliceBuilders) buildFolders() {}

// buildFolders seals the Studio test-writer-only case to this package.
func (TestWriterOnly) buildFolders() {}

// buildFolders seals the Tester addition case to this package.
func (TestWriterForTarget) buildFolders() {}

// ownedTeam checks resource ownership once at each operation's entry, independently
// of the generated endpoint's caller-purpose policy. Internal observation reads
// already belong to the fixed project owner and perform no repeated authorization.
func (c *ControlPlane) ownedTeam(ctx context.Context) (Team, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("caller may not access this project team"))
	}
	return c.team.Service, nil
}

// prepareAgentModels checks installed clients before the change lock is held.
// The caller applies the write or returns its refusal only if a new request wins.
func (c *ControlPlane) prepareAgentModels(
	ctx context.Context, choices map[string]*genhighbay.RoleAgentModel,
) func() error {
	if len(choices) == 0 {
		return nil
	}
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return func() error { return err }
	}
	save, err := team.PrepareAgentModels(ctx, choices)
	if err != nil {
		return func() error { return err }
	}
	return save
}

// startTeamSupervisor binds the assignment reader synchronously before New
// returns (and before the server listens) and admits the one lifetime worker
// only after all stores and fields are ready.
func (c *ControlPlane) startTeamSupervisor(savedReviews []skepticOwedWork) {
	c.team.Service.BindAssignments(c.assignmentGenerations)
	c.teamWorker.Go(func() {
		if len(savedReviews) > 0 {
			c.resumeSkepticReview(savedReviews)
		}
		c.superviseTeam()
	})
}

// superviseTeam prevents an unexpected dependency return from ending the server or spinning.
func (c *ControlPlane) superviseTeam() {
	for c.serverCtx.Err() == nil {
		err := c.team.Service.Supervise(c.serverCtx, c.assignmentGenerations, c.cards.assignmentsChanged)
		if err == nil || c.serverCtx.Err() != nil {
			return
		}
		_, span := c.tracer("highbay/controlplane").Start(c.serverCtx, "highbay.team.supervisor_failed")
		// Dependency details never carry external output or private paths into spans.
		span.RecordError(errors.New("team supervisor could not continue"))
		span.SetStatus(codes.Error, "team supervisor ended")
		span.End()
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-c.serverCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
