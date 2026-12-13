// This file binds the project-owned team to user operations and read-only assignment facts.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/codes"
)

type (
	// Team is the project server's sole in-memory team owner. Authorization belongs
	// to the control plane's generated endpoint policy, never these internal calls.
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
		// RecordRoleActivity publishes one authenticated work step. callerID
		// identifies the specific registered handle so parallel Builder slots track
		// independent activity. build identifies the worker's current build and is
		// nil for the Architect and Skeptic. The returned callback commits the step
		// with any completed label or restores the previous accepted step if
		// the operation is still current.
		RecordRoleActivity(
			role, callerID, changeID, activity string, build *BuildIdentity,
		) (finish func(accepted bool, savedChangeID, completedActivity string))
		// RecordRoleProgress publishes an authenticated agent's current plain-English
		// work headline and checklist. Builder and Tester reports belong to the
		// saved assignment that was current when they were accepted. The owner
		// sets the report's time upon acceptance. A failure leaves the prior
		// accepted report in place.
		RecordRoleProgress(
			role, callerID string, progress *genhighbay.TeamRoleProgress, work *BuildWork,
		) error
		ReadConversation(context.Context) (*genhighbay.TeamConversation, error)
		SendMessage(
			ctx context.Context, p *genhighbay.SendTeamMessagePayload, answers []RequestedAnswer,
		) (*genhighbay.TeamMessage, error)
		// AskPersonQuestion saves one agent's question to the person, posts it
		// to Project channel as a service message, and returns every answer to
		// this agent's earlier questions that no earlier result delivered.
		AskPersonQuestion(
			ctx context.Context, role, handle, question string, subject *genhighbay.PersonQuestionSubject,
		) (*genhighbay.AskPersonResult, error)
		// WithdrawPersonQuestion withdraws the calling agent's own open
		// question and returns the agent's undelivered answers.
		WithdrawPersonQuestion(
			ctx context.Context, role, handle, questionID, reason string,
		) (*genhighbay.WithdrawQuestionResult, error)
		// DismissPersonQuestion silently dismisses one open person question
		// from Needs you without posting to Chorus or waking any agent.
		DismissPersonQuestion(context.Context, string) error
		// WakeArchitect starts a missing Architect and tells it which saved brief to open.
		WakeArchitect(context.Context, string, *genhighbay.WorkspaceAdoption) error
		// WakeRepositoryMigration asks the Architect to frame a separate migration.
		WakeRepositoryMigration(context.Context, string, genhighbay.RepositoryCommit) error
		// StartTestRepairWorker binds and starts a credential for one isolated repair.
		StartTestRepairWorker(ctx context.Context, handle, folder string) error
		// RepositoryWorkerNeedsResume observes whether an exact repair or cleanup worker stopped.
		RepositoryWorkerNeedsResume(kind CallerKind, handle string) bool
		// StopTestRepairWorker removes only the terminal and credential for this repair.
		StopTestRepairWorker(ctx context.Context, handle string) error
		// StartLegacyCleanupWorker launches the dedicated cleanup worker in its isolated module.
		StartLegacyCleanupWorker(ctx context.Context, handle, folder string) error
		// StopLegacyCleanupWorker stops one cleanup worker and revokes its credential.
		StopLegacyCleanupWorker(ctx context.Context, handle string) error
		// PrepareAgentChoices validates preferences against installed clients.
		// The returned write saves them without probing processes or reading
		// assignments, so the caller can commit them under the change lock.
		PrepareAgentChoices(context.Context, map[string]*genhighbay.RoleAgentChoice) (func() error, error)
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
		// EnsureSkeptic starts the project's read-only Skeptic role when missing
		// so a pending 4-layer Studio revision can be reviewed independently.
		EnsureSkeptic(context.Context) error
		// RestartRole ends the terminal Highbay started for role, if any,
		// and starts the role again with choice, else its saved choice, else
		// an installed default. It refuses a role that runs in a session
		// Highbay did not start.
		RestartRole(ctx context.Context, role string, choice *genhighbay.RoleAgentChoice) error
		// RestartBuilderSlice ends and restarts the managed terminal of the
		// Builder worker currently assigned to serviceKey.
		RestartBuilderSlice(ctx context.Context, serviceKey string, choice *genhighbay.RoleAgentChoice) error
		// CreateTerminalTicket links one browser session to the selected agent's terminal.
		CreateTerminalTicket(context.Context, *genhighbay.CreateTerminalTicketPayload) (*genhighbay.TerminalTicketResult, error)
		// ReadAgentTerminalOutput reads a registered agent's screen without opening a viewer.
		ReadAgentTerminalOutput(context.Context, string) (genhighbay.AgentTerminalOutput, error)
		AttachTerminal(context.Context, *genhighbay.AttachRoleTerminalPayload, genhighbay.AttachRoleTerminalServerStream) error
		ListAgentOptions(context.Context) (*genhighbay.ListTeamAgentOptionsResult, error)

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
		// PendingActivities marks role slots (keyed by RoleActivityKey) whose
		// exposed Activity is an in-flight Highbay operation that has not
		// completed yet.
		PendingActivities map[string]bool
		// ObservedWork pairs a role's observed assignment or managed initial
		// task with its snapshot. It is internal to workspace activity selection.
		ObservedWork map[string]ObservedWorkspaceWork
		// EndedManagedWorkers identifies each exact worker whose managed terminal
		// ended and has no replacement in the same terminal observation.
		EndedManagedWorkers map[string]bool
		// RestartingWorkers names the target for each automatic start due,
		// underway, or accepted but not yet visible in the terminal stream.
		RestartingWorkers map[string]genhighbay.BuildTargetID
		// PersonQuestions holds each open person question once, in the order asked.
		PersonQuestions []*genhighbay.PersonQuestionRequest
	}
	// ObservedWorkspaceWork records which saved work the observed role owns.
	ObservedWorkspaceWork struct {
		AssignedTarget genhighbay.BuildTargetID
		LaunchTask     ArchitectTask
		// LastReport is the saved report for a stopped role, when it has one.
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
	// TeamBinding associates the one team owner with its immutable resource owner.
	// The composition root binds it once before New; it never creates user credentials.
	TeamBinding struct {
		Owner   string
		Service Team
	}
	// TeamAssignments reports which worker roles currently have work on the open
	// build and which unread assignment generations they owe. Unread holds a role
	// only while that role has work and has not read its current assignment.
	TeamAssignments struct {
		// PendingDesignUpdates identifies each change's first unfinished update
		// only while an Architect can take it.
		PendingDesignUpdates map[ArchitectTask]struct{}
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
		// ReportCheckInFlight prevents another test-writer invocation while its report is checked.
		ReportCheckInFlight bool
		// VerificationInFlight prevents a builder invocation while verification runs.
		VerificationInFlight bool
		// LatestCompletedRunID identifies the latest finished run, including a run
		// that could not produce a report. LatestRunPassed is false for that failure.
		LatestCompletedRunID string
		LatestRunPassed      bool
		// SkepticHasWork reports whether the read-only Skeptic currently owes a Studio design review.
		SkepticHasWork bool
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
		// Unread holds the existing worker assignments and Architect review notes that need a wakeup.
		Unread []AssignmentGeneration
	}
	// BuildIdentity distinguishes rebuilds of the same change without exposing work content.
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
	// AssignmentGeneration names one currently owed read. Handle is non-empty
	// when a specific Studio Builder worker slot owes the read. Generation is
	// opaque to the team owner and contains no work text, identifiers or findings.
	// NoticeKind selects the fixed wakeup wording for the kind of work owed.
	AssignmentGeneration struct {
		Role       string
		Handle     string
		Generation string
		NoticeKind string
		// ChangeID identifies the change whose review needs the Architect.
		ChangeID string
	}
	// AssignmentReader returns the bound owner's current worker work and unread
	// assignment generations. An error means unknown, neither no_work nor an
	// empty owed set. Reading never marks work read.
	AssignmentReader func(context.Context) (TeamAssignments, error)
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
)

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
	c.retireSettledDesignWorkForRoles(ctx, wt.Snapshot, wt.PendingActivities)
	c.composeProgressMilestonesForSnapshot(ctx, wt.Snapshot)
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
	save, err := team.PrepareAgentChoices(ctx, map[string]*genhighbay.RoleAgentChoice{p.Role: p.Choice})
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

// RestartTeamRole ends the role's managed terminal and starts the role
// again for the user, and maps a coding client's setting that blocks the
// start to an actionable error.
func (c *ControlPlane) RestartTeamRole(ctx context.Context, p *genhighbay.RestartTeamRolePayload) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	if p.ServiceKey != nil {
		if p.Role != "builder" {
			return genhighbay.MakeRoleNotRunning(errors.New("service_key targets only a builder worker"))
		}
		err = team.RestartBuilderSlice(ctx, *p.ServiceKey, p.Choice)
	} else {
		err = team.RestartRole(ctx, p.Role, p.Choice)
	}
	var policy *TeamPolicyRefusal
	if errors.As(err, &policy) {
		return genhighbay.MakeUnprocessable(errors.New(policy.Step("then choose Restart again.")))
	}
	return err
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

// ListTeamAgentOptions discovers installed options only on the user's explicit read.
func (c *ControlPlane) ListTeamAgentOptions(ctx context.Context) (*genhighbay.ListTeamAgentOptionsResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	result, err := team.ListAgentOptions(ctx)
	if err != nil {
		return nil, err
	}
	roles := []string{"builder"}
	if !c.storedEvaluator() {
		roles = append(roles, "test_writer")
	}
	result.BuildRoles = roles
	return result, nil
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

// assignmentGeneration returns the hex SHA-256 of identity's JSON form.
func assignmentGeneration(identity any) (string, error) {
	raw, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// appendSkepticAssignment keeps one wake identity for the pass through
// summary edits and early agreement. A newly assigned pass has a new draft sequence.
func appendSkepticAssignment(
	unread []AssignmentGeneration, changeID string, draftSeq uint64,
) ([]AssignmentGeneration, error) {
	generation, err := assignmentGeneration(struct {
		Change   string
		DraftSeq uint64
	}{Change: changeID, DraftSeq: draftSeq})
	if err != nil {
		return nil, err
	}
	return append(unread, AssignmentGeneration{Role: "skeptic", Generation: generation}), nil
}

// owedSkepticReview is one review the Skeptic owes on a saved change,
// ordered by the global draft sequence assignmentGenerations uses for its
// generations.
type owedSkepticReview struct {
	ChangeID string
	DraftSeq uint64
}

// owedSkepticReviews returns the reviews the Skeptic owes on one saved
// card: an unreported early-agreement review saved on the record, and a
// complete Studio draft on the latest proposed revision whose review is
// pending or running. A card can owe both, the early agreement first. This
// function is the single owner of what the Skeptic owes; the Skeptic work
// read replaces its body, never a second scan beside it.
func owedSkepticReviews(rec storedChangeCard) []owedSkepticReview {
	var owed []owedSkepticReview
	if waived := rec.earlyAgreementReview; waived.ProposalRevision != "" && waived.ReportDigest == "" {
		owed = append(owed, owedSkepticReview{
			ChangeID: rec.card.ChangeID,
			DraftSeq: cmp.Or(rec.skepticPass.DraftSeq, rec.draftSeq),
		})
	}
	if rec.proposed == nil && rec.card.Status != StatusNeedsConfirmation {
		return owed
	}
	latest := rec.latest()
	if !isCompleteStudioDraft(latest.systemEval) {
		return owed
	}
	if latest.skepticStatus == skepticStatusPending || latest.skepticStatus == skepticStatusRunning {
		owed = append(owed, owedSkepticReview{
			ChangeID: rec.card.ChangeID,
			DraftSeq: cmp.Or(latest.skepticPass.DraftSeq, latest.draftSeq),
		})
	}
	return owed
}

// buildFolders seals the Studio slice-builders case to this package.
func (SliceBuilders) buildFolders() {}

// buildFolders seals the Studio test-writer-only case to this package.
func (TestWriterOnly) buildFolders() {}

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

// prepareAgentChoices checks installed clients before the change lock is held.
// The caller applies the write or returns its refusal only if a new request wins.
func (c *ControlPlane) prepareAgentChoices(
	ctx context.Context, choices map[string]*genhighbay.RoleAgentChoice,
) func() error {
	if len(choices) == 0 {
		return nil
	}
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return func() error { return err }
	}
	save, err := team.PrepareAgentChoices(ctx, choices)
	if err != nil {
		return func() error { return err }
	}
	return save
}

// startTeamSupervisor binds the assignment reader synchronously before New
// returns (and before the server listens) and admits the one lifetime worker
// only after all stores and fields are ready.
func (c *ControlPlane) startTeamSupervisor() {
	c.team.Service.BindAssignments(c.assignmentGenerations)
	c.teamWorker.Go(c.superviseTeam)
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

// assignmentGenerations deliberately uses the store owner's nonmutating read,
// including builds of earlier revisions. It reports which worker roles
// currently have work on the open build and, for each role with work that has
// not read its current assignment, the generation owed: its build (change,
// revision and start) and what the role's assignment shows of the verdicts.
// The builder's adds the accepted commit; the test writer's adds the report
// number and the verdict's time. Every verdict gives the test writer a new
// generation, an acceptance included: it ends the test writer's work on that
// build (and gives the builder a new unread generation while no run of the
// open build has passed), but the accepted outcome is still news the test
// writer must read. A dropped build whose test writer cycle has not
// concluded, and a newer build that replaced an in-flight unread cycle, owe
// the test writer a generation the same way.
func (c *ControlPlane) assignmentGenerations(ctx context.Context) (TeamAssignments, error) {
	if err := ctx.Err(); err != nil {
		return TeamAssignments{}, err
	}
	var builds []heldBuild
	result := TeamAssignments{
		Unread: make([]AssignmentGeneration, 0, 2),
	}
	var studioUnread []AssignmentGeneration
	// Dropped builds no longer appear in work lists, but their exact identity
	// must remain visible to lifecycle cleanup until a later build replaces it.
	c.mu.RLock()
	allCards, loadErr := c.cards.all()
	if loadErr == nil {
		var ownerCards []storedChangeCard
		for _, rec := range allCards {
			if rec.owner != c.team.Owner {
				continue
			}
			ownerCards = append(ownerCards, rec)
			if head := rec.pendingDesignUpdate(); head != nil {
				if result.PendingDesignUpdates == nil {
					result.PendingDesignUpdates = make(map[ArchitectTask]struct{})
				}
				result.PendingDesignUpdates[ArchitectTask{
					Kind: ArchitectDesignUpdate, ChangeID: rec.card.ChangeID, UpdateID: head.Item.UpdateID,
				}] = struct{}{}
			}
			if rec.proposed == nil && rec.card.Status != StatusNeedsConfirmation {
				studioUnread, loadErr = appendSkepticFollowupNotices(studioUnread, rec.card.ChangeID, rec.earlyAgreementReview.Findings)
				if loadErr != nil {
					break
				}
				continue
			}
			latest := rec.latest()
			if !isCompleteStudioDraft(latest.systemEval) {
				continue
			}
			switch latest.skepticStatus {
			case skepticStatusReviewed, skepticStatusSameModelFamily, skepticStatusWaivedWhileRunning:
				studioUnread, loadErr = appendSkepticFollowupNotices(studioUnread, rec.card.ChangeID, latest.skepticFindings)
			}
			if loadErr != nil {
				break
			}
		}
		// The Skeptic's owed assignments come from the one derivation the
		// work read uses, so the wake-up and the read cannot disagree.
		if loadErr == nil {
			for _, item := range deriveSkepticOwed(ownerCards) {
				studioUnread, loadErr = appendSkepticAssignment(studioUnread, item.changeID, item.draftSeq)
				if loadErr != nil {
					break
				}
				result.SkepticHasWork = true
			}
		}
	}
	var saved buildFile
	var found bool
	var finishedTester testerCycleSnapshot
	var hasFinishedTester bool
	if loadErr == nil {
		var state projectBuilds
		state, loadErr = c.cards.loadProjectBuilds()
		finishedTester, hasFinishedTester = lastTesterFinishedCycle(state.Finished)
		if state.Current != nil {
			saved, found = *state.Current, true
		} else if count := len(state.Finished); count > 0 {
			finished := state.Finished[count-1]
			result.BuildIdentity = &BuildIdentity{ChangeID: finished.ChangeID, StartedAt: finished.StartedAt}
			result.Merged, result.Dropped = finished.Merge != nil, finished.Merge == nil
			if hasFinishedTester && finishedTester.state == testsAccepted && !finishedTester.read {
				generation, genErr := assignmentGeneration(struct {
					Change  string
					Started time.Time
					Report  int
					Checked time.Time
				}{finishedTester.changeID, finishedTester.startedAt, finishedTester.report, finishedTester.checkedAt})
				if genErr != nil {
					loadErr = genErr
				} else {
					result.Unread = append(result.Unread, AssignmentGeneration{Role: "test_writer", Generation: generation})
				}
			}
		}
	}
	if loadErr == nil && found {
		var record storedChangeCard
		var exists bool
		record, exists, loadErr = c.cards.load(saved.ChangeID)
		if loadErr == nil && (!exists || record.owner != c.team.Owner) {
			loadErr = errors.New("open build has no owned change card")
		}
		if loadErr == nil {
			var provenance madeFromRecord
			var hasProvenance bool
			provenance, hasProvenance, loadErr = c.cards.loadMadeFrom()
			result.BuildIdentity = &BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}
			result.Dropped = hasProvenance && buildDropped(provenance, saved)
			result.Paused = saved.Paused
			result.ReportCheckInFlight = !result.Dropped && saved.TestWriter.State == testsReported
			target := saved.newestAcceptedTarget()
			if target != nil {
				result.Target = buildTargetResult(target)
				result.TargetReady = saved.targetSetupAcceptsWork()
			}
			setupReady := target == nil || result.TargetReady
			if !result.Dropped && !result.Paused && setupReady && c.usableBuild(saved) {
				builds = append(builds, heldBuild{file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()})
			}
			if result.Dropped && testerBuildUsesWriter(saved, c.storedEvaluator()) && !cycleFromBuild(saved).concluded() {
				generation, genErr := assignmentGeneration(struct {
					Change, Revision string
					Started          time.Time
					Report           int
					Checked          time.Time
					State            string
				}{saved.ChangeID, saved.RequestRevision, saved.StartedAt, saved.ReportNumber, saved.TestWriter.CheckedAt, saved.TestWriter.State})
				if genErr != nil {
					loadErr = genErr
				} else {
					result.Unread = append(result.Unread, AssignmentGeneration{Role: "test_writer", Generation: generation})
				}
			}
		}
	}
	c.mu.RUnlock()
	if loadErr != nil {
		return TeamAssignments{}, loadErr
	}
	for _, build := range builds {
		saved := build.file
		var latestFailedRun *verifyrun.Run
		anyPassed := false
		if c.runsDir != "" {
			runs, err := verifyrun.List(c.runsDir, c.team.Owner, saved.ChangeID)
			if err != nil {
				return TeamAssignments{}, err
			}
			for _, run := range runs {
				if run.Request.Plan.RequestRevision != saved.RequestRevision || run.Request.AcceptedAt.Before(saved.StartedAt) || !c.verificationInputsCurrent(build.record, saved, true, run.Request) {
					continue
				}
				switch run.State.Kind {
				case verifyrun.StateRunning:
					result.VerificationInFlight = true
				case verifyrun.StateCompleted, verifyrun.StateNotCompleted:
					passed := run.State.Kind == verifyrun.StateCompleted && run.State.Report.Passed
					if passed {
						anyPassed = true
					}
					if result.LatestCompletedRunID == "" {
						result.LatestCompletedRunID = run.Request.RunID
						result.LatestRunPassed = passed
						if !passed {
							failedCopy := run
							latestFailedRun = &failedCopy
						}
					}
				}
			}
			if anyPassed {
				result.LatestRunPassed = true
				latestFailedRun = nil
			}
		}
		builderWork, err := c.builderHasWork(ctx, c.team.Owner, build)
		if err != nil {
			return TeamAssignments{}, err
		}
		var repairUnread []AssignmentGeneration
		if saved.StudioBuild && !saved.TestWriterOnly && builderWork &&
			!result.VerificationInFlight && !result.LatestRunPassed &&
			latestFailedRun != nil && latestFailedRun.Request.RunID != saved.LastRepairedRunID &&
			allSlicesCheckedAt(saved) && saved.AssembledCommit != "" {
			repairUnread, err = studioVerificationRepairUnread(saved, build.record, *latestFailedRun)
			if err != nil {
				return TeamAssignments{}, err
			}
		}
		if saved.StudioBuild && !saved.TestWriterOnly && len(saved.WorkerSlots) > 0 {
			result.WorkerTasks = make(map[string]BuildWork, len(saved.WorkerSlots)+1)
			result.WorkerHasWork = make(map[string]bool, len(saved.WorkerSlots))
			result.WorkerSlices = make(map[string]string, len(saved.WorkerSlots))
			for _, ws := range saved.WorkerSlots {
				if ws.Handle == "" {
					continue
				}
				result.WorkerHasWork[ws.Handle] = studioSlotHasWork(saved, ws.Slot, builderWork)
				if result.WorkerHasWork[ws.Handle] {
					if task := saved.builderWork(ws.Slot); task != nil {
						result.WorkerTasks[ws.Handle] = *task
					}
				}
				if slice := builderDisplaySlice(saved, ws.Slot); slice != nil {
					result.WorkerSlices[ws.Handle] = slice.ServiceKey
				}
			}
			for _, rw := range repairUnread {
				if rw.Handle != "" {
					result.WorkerHasWork[rw.Handle] = true
				}
			}
		}
		if builderWork {
			result.BuilderHasWork = true
			if saved.StudioBuild && !saved.TestWriterOnly {
				if len(repairUnread) > 0 {
					result.Unread = append(result.Unread, repairUnread...)
				} else {
					for _, ws := range saved.WorkerSlots {
						activeIdx := activeSliceIndexForSlot(saved, ws.Slot)
						if activeIdx >= 0 {
							if review, held := saved.copyReview(ws.Slot); held {
								if review.Resumed {
									result.Unread = append(result.Unread, review.assignmentNotice(saved.ChangeID))
								}
								continue
							}
							sl := saved.Slices[activeIdx]
							if !sl.Read || sl.PendingBaseGen != nil {
								owed, gErr := studioSliceNotice(saved, sl, ws.Handle)
								if gErr != nil {
									return TeamAssignments{}, gErr
								}
								result.Unread = append(result.Unread, owed)
							}
						}
					}
				}
			} else if review, held := saved.copyReview(0); held {
				if review.Resumed {
					result.Unread = append(result.Unread, review.assignmentNotice(saved.ChangeID))
				}
			} else if !saved.Builder.Read {
				generation, err := assignmentGeneration(struct {
					Change, Revision string
					Started          time.Time
					Accepted         string
				}{saved.ChangeID, saved.RequestRevision, saved.StartedAt, saved.TestWriter.Commit})
				if err != nil {
					return TeamAssignments{}, err
				}
				result.Unread = append(result.Unread, AssignmentGeneration{Role: "builder", Generation: generation})
			}
		}
		if testWriterHasWork(build) {
			result.TestWriterHasWork = true
		}
		// An accepted verdict ends the test writer's work but is still news
		// it must read, and a superseded in-flight cycle is replaced news:
		// each unread one owes a generation like an unread verdict does.
		replacedOwed := hasFinishedTester && finishedTester.inFlightUnread() &&
			saved.TestWriter.State == testsAssigned && !saved.TestWriter.Read
		if (testWriterHasWork(build) && !saved.TestWriter.Read) ||
			(saved.TestWriter.State == testsAccepted && !saved.TestWriter.Read) || replacedOwed {
			var finishedChange string
			var finishedStarted time.Time
			if replacedOwed {
				finishedChange, finishedStarted = finishedTester.changeID, finishedTester.startedAt
			}
			generation, err := assignmentGeneration(struct {
				Change, Revision string
				Started          time.Time
				Report           int
				Checked          time.Time
				FinishedChange   string
				FinishedStarted  time.Time
			}{saved.ChangeID, saved.RequestRevision, saved.StartedAt, saved.ReportNumber, saved.TestWriter.CheckedAt,
				finishedChange, finishedStarted})
			if err != nil {
				return TeamAssignments{}, err
			}
			result.Unread = append(result.Unread, AssignmentGeneration{Role: "test_writer", Generation: generation})
		}
		if result.WorkerTasks == nil {
			result.WorkerTasks = make(map[string]BuildWork, 2)
		}
		if result.BuilderHasWork && !saved.StudioBuild {
			result.WorkerTasks["builder"] = *saved.builderWork(0)
		}
		if result.TestWriterHasWork {
			result.WorkerTasks["test_writer"] = saved.testWriterWork()
		}
		// A historical pass may be merged after agreement or test inputs change.
		// Merge completion belongs to the build, independently of current work.
		state, err := c.startedBuild(ctx, c.team.Owner, build)
		if err != nil {
			return TeamAssignments{}, err
		}
		result.Merged = state.Taking.Kind() == genhighbay.BuildDispositionKindMerged
		if result.Merged {
			result.BuilderHasWork = false
			result.TestWriterHasWork = false
			clear(result.WorkerHasWork)
			clear(result.WorkerTasks)
			result.Unread = nil
		}
	}
	// Studio review work is independent of the open build and survives its completion.
	result.Unread = append(result.Unread, studioUnread...)
	return result, nil
}
