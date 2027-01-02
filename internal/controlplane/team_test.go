// This file tests the generated user boundary, assignment owner and supervisor shutdown.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"
)

// fixtureAskedQuestion records one ask_person call crossing the
// control-plane to team-owner boundary.
type fixtureAskedQuestion struct {
	role     string
	handle   string
	question string
	context  string
	subject  *genhighbay.PersonQuestionSubject
}

// teamServiceFixture stands in for the project's team owner. It records each
// call in order and reaches no terminal, Chorus server or other process.
type teamServiceFixture struct {
	mu                  sync.Mutex
	skepticLaunch       sync.Mutex
	snapshot            genhighbay.TeamSnapshot
	pendingActivities   map[string]bool
	observedWork        map[string]ObservedWorkspaceWork
	endedManagedWorkers map[string]bool
	restartingWorkers   map[string]genhighbay.BuildTargetID
	personQuestions     []*genhighbay.PersonQuestionRequest
	// personAnswers holds undelivered answers per handle, mirroring the
	// project owner's once-only queue for work-read and ask tests.
	personAnswers map[string][]*genhighbay.PersonQuestionAnswer
	// takeAnswersErr, when set, fails TakePersonAnswers without draining.
	takeAnswersErr error
	// conversation is what ReadConversation returns; an empty team, channel or
	// Chorus status is filled in like the snapshot's.
	conversation genhighbay.TeamConversation
	calls        []string
	bound        AssignmentReader
	supervise    func(context.Context, AssignmentReader) error
	// Action hooks return owner refusals without a terminal or external process.
	register         func(context.Context, BuildFolders) error
	start            func(context.Context) (*genhighbay.ProjectTeam, error)
	ensureSkeptic    func(context.Context) error
	options          func(context.Context) ([]*genhighbay.InstalledAgentOption, error)
	installedOptions func(context.Context) ([]*genhighbay.InstalledAgentOption, error)
	dismiss          func(context.Context, string) error
	askPerson        func(context.Context, string, string, string, string, *genhighbay.PersonQuestionSubject) (*genhighbay.AskPersonResult, error)
	withdrawQuestion func(context.Context, string, string, string, string) (*genhighbay.WithdrawQuestionResult, error)
	dismissQuestion  func(context.Context, string) error
	asked            []fixtureAskedQuestion
	dismissedIDs     []string
	send             func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error)
	// choices captures the last selection crossing the CP-to-team owner boundary.
	choices map[string]*genhighbay.RoleAgentChoice
	// models captures a model-only change accepted by the team.
	models map[string]*genhighbay.RoleAgentModel
	// sent is the last message SendMessage received.
	sent *genhighbay.SendTeamMessagePayload
	// sentAnswers are the recorded answers SendMessage received with sent.
	sentAnswers []RequestedAnswer
	// attached is the last payload AttachTerminal received.
	attached *genhighbay.AttachRoleTerminalPayload
	// typed counts the input frames AttachTerminal received from viewers.
	typed int
	// restartErr is what RestartRole returns.
	restartErr error
	// startRole, when set, handles StartRole after recording the call.
	startRole func(context.Context, *genhighbay.StartTeamRolePayload) error
	// ticketErr, when set, makes CreateTerminalTicket refuse with that error.
	ticketErr error
	// wakeErr is returned when a saved brief cannot reach the Architect.
	wakeErr error
	// stoppedRepositoryWorker identifies the repository worker whose terminal ended.
	stoppedRepositoryWorker string
	// repairStartErr makes an attempted launch fail after the checkout exists.
	repairStartErr error
	// saveChoicesErr is returned before an explicit preference takes effect.
	saveChoicesErr error
	// validateChoices allows a test to hold the installed-client probe open.
	validateChoices func(context.Context) error
	// recordProgress lets tests observe ReportProgress forwarding.
	recordProgress func(role, callerID string, progress *genhighbay.TeamRoleProgress, work *BuildWork)
	// reportedTerminal is the terminal address the last accepted report
	// named, as ReportProgress forwarded it from the caller's principal.
	reportedTerminal string
	// replacedProgram, when set, is a program whose reports the fixture
	// refuses and whose steps it does not publish, as the project server
	// does for a session another one replaced.
	replacedProgram string
}

const (
	// fixtureTeamChannel is the Chorus channel the fixture reports when a test
	// names none.
	fixtureTeamChannel = "#fixture-channel"
	// fixtureChannelGeneration is the Chorus generation a test gives the
	// fixture channel's incoming posts, the posts the person can have unread.
	fixtureChannelGeneration = "fixture-channel-1"
	// fixtureTerminalTicket is the ticket CreateTerminalTicket returns; it is
	// longer than the 16 characters the design requires of a ticket.
	fixtureTerminalTicket = "fixture-ticket-0001"
)

// ReadTeam returns a copied snapshot and records a read, never an assignment mutation.
func (f *teamServiceFixture) ReadTeam(context.Context) (*genhighbay.TeamSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "read")
	copy := f.snapshot
	if copy.Team == "" {
		copy.Team = "fixture-team"
	}
	if copy.Channel == "" {
		copy.Channel = fixtureTeamChannel
	}
	if copy.ChorusStatus == "" {
		copy.ChorusStatus = "connected"
	}
	if copy.Roles == nil {
		copy.Roles = []*genhighbay.TeamRoleState{}
	} else {
		roles := make([]*genhighbay.TeamRoleState, len(copy.Roles))
		for i, role := range copy.Roles {
			if role == nil {
				continue
			}
			cloned := *role
			cloned.ManagedTerminalIDs = append([]string{}, role.ManagedTerminalIDs...)
			if role.Progress != nil {
				progress := *role.Progress
				cloned.Progress = &progress
			}
			roles[i] = &cloned
		}
		copy.Roles = roles
	}
	if copy.RecentMessages == nil {
		copy.RecentMessages = []*genhighbay.TeamMessage{}
	}
	if version, err := json.Marshal(f.conversation); err != nil {
		return nil, err
	} else {
		text := string(version)
		copy.ConversationVersion = &text
	}
	if copy.SavedChoices == nil {
		copy.SavedChoices = map[string]*genhighbay.SavedAgentChoice{}
	}
	if copy.MaxParallelBuilders == 0 {
		copy.MaxParallelBuilders = 4
	}
	if copy.DismissedNotices == nil {
		copy.DismissedNotices = []string{}
	}
	return &copy, nil
}

// ReadWorkspaceTeam reads the same team, pending activities, and person questions.
func (f *teamServiceFixture) ReadWorkspaceTeam(ctx context.Context) (WorkspaceTeam, error) {
	snapshot, err := f.ReadTeam(ctx)
	f.mu.Lock()
	pending := maps.Clone(f.pendingActivities)
	work := maps.Clone(f.observedWork)
	endedManaged := maps.Clone(f.endedManagedWorkers)
	restarting := maps.Clone(f.restartingWorkers)
	questions := slices.Clone(f.personQuestions)
	f.mu.Unlock()
	if err != nil {
		return WorkspaceTeam{}, err
	}
	if work == nil {
		work = make(map[string]ObservedWorkspaceWork)
	}
	for _, role := range snapshot.Roles {
		current := work[role.Handle]
		if prompt := current.Observation.Prompt; prompt == nil {
			current = withFixturePrompt(role, current)
			if current.Observation.Prompt != nil {
				work[role.Handle] = current
			}
		}
	}
	return WorkspaceTeam{
		Snapshot:            snapshot,
		PendingActivities:   pending,
		ObservedWork:        work,
		EndedManagedWorkers: endedManaged,
		RestartingWorkers:   restarting,
		PersonQuestions:     questions,
	}, nil
}

// withFixturePrompt records a blocked-terminal observation for fixtures that
// describe their live terminal using the role's diagnostic fields.
func withFixturePrompt(role *genhighbay.TeamRoleState, work ObservedWorkspaceWork) ObservedWorkspaceWork {
	if role.State != "needs_you" || !role.HasTerminal || len(role.ManagedTerminalIDs) > 1 {
		return work
	}
	prompt := &genhighbay.TerminalPrompt{Reason: role.Attention, Terminal: "attached"}
	if role.Attention == "unknown" {
		prompt.Reason = "unspecified"
	}
	if role.TerminalManaged {
		prompt.Terminal = "managed"
	}
	work.Observation.Prompt = prompt
	return work
}

// ReadConversation returns a copied conversation and records the read.
func (f *teamServiceFixture) ReadConversation(context.Context) (*genhighbay.TeamConversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "conversation")
	copy := f.conversation
	if copy.Team == "" {
		copy.Team = "fixture-team"
	}
	if copy.Channel == "" {
		copy.Channel = fixtureTeamChannel
	}
	if copy.ChorusStatus == "" {
		copy.ChorusStatus = "connected"
	}
	if copy.Messages == nil {
		copy.Messages = []*genhighbay.TeamMessage{}
	}
	return &copy, nil
}

// SendMessage records the user's message and returns it as Chorus would save it.
func (f *teamServiceFixture) SendMessage(
	ctx context.Context, p *genhighbay.SendTeamMessagePayload, answers []RequestedAnswer,
) (*genhighbay.TeamMessage, error) {
	f.mu.Lock()
	if p.ServiceKey != nil && !slices.ContainsFunc(f.snapshot.Roles, func(state *genhighbay.TeamRoleState) bool {
		return state.Role == "builder" && state.ServiceKey != nil && *state.ServiceKey == *p.ServiceKey
	}) {
		f.mu.Unlock()
		return nil, genhighbay.MakeUnprocessable(errors.New("that service-scoped builder role is not part of this project's team yet; it joins when a multi-service build starts"))
	}
	f.calls = append(f.calls, "send:"+p.To)
	f.sent = p
	f.sentAnswers = answers
	send := f.send
	f.mu.Unlock()
	if send != nil {
		return send(ctx, p)
	}
	return fixtureTeamMessage(p.Text), nil
}

// SendVerificationReply checks the delegated source before the fixture posts.
func (f *teamServiceFixture) SendVerificationReply(
	ctx context.Context, p *genhighbay.SendTeamMessagePayload, source VerificationReplySourceReader,
) (*genhighbay.TeamMessage, error) {
	if _, err := source(ctx); err != nil {
		return nil, err
	}
	return f.SendMessage(ctx, p, nil)
}

// WakeArchitect records an attempt to deliver a saved brief task to the
// fixture's Architect: "wake:<change>" for a first notice,
// "wake-migration" for a migration, or "wake-<kind>:<change>".
func (f *teamServiceFixture) WakeArchitect(_ context.Context, notice ArchitectNotice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	task := notice.Task
	var call string
	switch task.Kind {
	case ArchitectBrief:
		call = "wake:" + task.ChangeID
	case ArchitectMigration:
		call = "wake-migration"
	default:
		call = "wake-" + string(task.Kind) + ":" + task.ChangeID
	}
	f.calls = append(f.calls, call)
	return f.wakeErr
}

// StartTestRepairWorker records the distinct handle and folder used by the repair.
func (f *teamServiceFixture) StartTestRepairWorker(_ context.Context, handle, folder string, _ genhighbay.RepairReasonKind) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start-repair:"+handle+":"+folder)
	if f.repairStartErr != nil {
		return f.repairStartErr
	}
	if f.stoppedRepositoryWorker == handle {
		f.stoppedRepositoryWorker = ""
	}
	return nil
}

// RepositoryWorkerNeedsResume reports the stopped worker without opening a terminal.
func (f *teamServiceFixture) RepositoryWorkerNeedsResume(_ CallerKind, handle string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stoppedRepositoryWorker == handle
}

// StopTestRepairWorker records revocation of this repair worker.
func (f *teamServiceFixture) StopTestRepairWorker(_ context.Context, handle string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop-repair:"+handle)
	return nil
}

// StartLegacyCleanupWorker records the cleanup handle and its bound working folder.
func (f *teamServiceFixture) StartLegacyCleanupWorker(_ context.Context, handle, folder string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start-cleanup:"+handle+":"+folder)
	if f.stoppedRepositoryWorker == handle {
		f.stoppedRepositoryWorker = ""
	}
	return nil
}

// StopLegacyCleanupWorker records revocation of the named cleanup worker.
func (f *teamServiceFixture) StopLegacyCleanupWorker(_ context.Context, handle string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop-cleanup:"+handle)
	return nil
}

// StartRole records the selected role without emulating process ownership.
func (f *teamServiceFixture) StartRole(ctx context.Context, p *genhighbay.StartTeamRolePayload) error {
	f.mu.Lock()
	f.calls = append(f.calls, "start-role:"+p.Role)
	hook := f.startRole
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, p)
	}
	return nil
}

// SaveParallelBuilderLimit tracks the limit a later planner read should see.
func (f *teamServiceFixture) SaveParallelBuilderLimit(_ context.Context, limit int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapshot.MaxParallelBuilders = limit
	return nil
}

// PrepareAgentModels records preferences only when the caller accepts the write.
func (f *teamServiceFixture) PrepareAgentModels(
	ctx context.Context, models map[string]*genhighbay.RoleAgentModel,
) (func() error, error) {
	if f.validateChoices != nil {
		if err := f.validateChoices(ctx); err != nil {
			return nil, err
		}
	}
	return func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, "save-choices")
		if f.saveChoicesErr == nil {
			f.models = models
		}
		return f.saveChoicesErr
	}, nil
}

// SetAgentPermissions records the explicit permission action sent by Models.
func (f *teamServiceFixture) SetAgentPermissions(_ context.Context, role string, _ *genhighbay.RoleAgentModel, unattended bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "permissions:"+role+":"+strconv.FormatBool(unattended))
	return nil
}

// fixtureTeamMessage is the saved message SendMessage returns for text.
func fixtureTeamMessage(text string) *genhighbay.TeamMessage {
	return &genhighbay.TeamMessage{
		ID: fixtureTeamChannel + ":1", Target: fixtureTeamChannel, Seq: 1,
		Sender: "you", SenderRole: "you", Text: text, Mentions: []*genhighbay.TeamMessageMention{},
		Recipient: genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}), SentAtMs: 1,
	}
}

// StartAgents records the authorized action without starting any process.
func (f *teamServiceFixture) StartAgents(ctx context.Context, choices map[string]*genhighbay.RoleAgentChoice) (*genhighbay.ProjectTeam, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "start")
	f.choices = choices
	start := f.start
	f.mu.Unlock()
	if start != nil {
		return start(ctx)
	}
	return &genhighbay.ProjectTeam{Team: "team", Step: "The fixture agents have started.", Roles: []*genhighbay.ProjectTeamRole{}}, nil
}

// StartBuildWorkers records the fixture's worker start without launching a process.
func (f *teamServiceFixture) StartBuildWorkers(ctx context.Context, _ genhighbay.BuildTargetID) error {
	_, err := f.StartAgents(ctx, nil)
	return err
}

// workerStarts counts the agent starts the fixture recorded so far.
func (f *teamServiceFixture) workerStarts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	starts := 0
	for _, call := range f.calls {
		if call == "start" {
			starts++
		}
	}
	return starts
}

// AssignmentNotified reports no delivery from this fixture's unstarted supervisor.
func (f *teamServiceFixture) AssignmentNotified(AssignmentGeneration) bool { return false }

// EnsureSkeptic serializes the card owner's start and status update like the
// project service. A successful default launch registers a running Skeptic
// when the fixture had no reviewer. A hook can model another outcome.
func (f *teamServiceFixture) EnsureSkeptic(
	ctx context.Context, review func(context.Context, func() error) error,
) error {
	f.skepticLaunch.Lock()
	defer f.skepticLaunch.Unlock()
	return review(ctx, func() error {
		f.mu.Lock()
		hook := f.ensureSkeptic
		if hook == nil && !slices.ContainsFunc(f.snapshot.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role != nil && role.Role == "skeptic"
		}) {
			f.snapshot.Roles = append(f.snapshot.Roles, &genhighbay.TeamRoleState{
				Role: "skeptic", Handle: "skeptic-1", Availability: "running",
				State: "working", Attention: "none", Assignment: "unread",
			})
		}
		f.mu.Unlock()
		if hook != nil {
			return hook(ctx)
		}
		return nil
	})
}

// RestartRole records which role the user restarted and with which coding
// agent ("saved" when the request named none).
func (f *teamServiceFixture) RestartRole(_ context.Context, p *genhighbay.RestartTeamRolePayload) (*genhighbay.RestartTeamRoleResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	role := p.Role
	if p.ServiceKey != nil {
		if !slices.ContainsFunc(f.snapshot.Roles, func(state *genhighbay.TeamRoleState) bool {
			return state.Role == "builder" && state.ServiceKey != nil && *state.ServiceKey == *p.ServiceKey
		}) {
			return nil, genhighbay.MakeRoleNotRunning(errors.New("that service-scoped builder role is not part of this project's team yet; it joins when a multi-service build starts"))
		}
		role += "/" + *p.ServiceKey
	}
	client := "saved"
	if p.Choice != nil {
		client = p.Choice.Client
	}
	f.calls = append(f.calls, "restart:"+role+":"+client)
	if f.restartErr != nil {
		return nil, f.restartErr
	}
	return &genhighbay.RestartTeamRoleResult{Outcome: "launched"}, nil
}

// CreateTerminalTicket records the selected agent and any scoped service.
func (f *teamServiceFixture) CreateTerminalTicket(
	_ context.Context, p *genhighbay.CreateTerminalTicketPayload,
) (*genhighbay.TerminalTicketResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ticketErr != nil {
		return nil, f.ticketErr
	}
	if p.ServiceKey == nil {
		f.calls = append(f.calls, "ticket:"+p.Role)
	} else {
		if !slices.ContainsFunc(f.snapshot.Roles, func(state *genhighbay.TeamRoleState) bool {
			return state.Role == "builder" && state.Handle == p.AgentHandle &&
				state.ServiceKey != nil && *state.ServiceKey == *p.ServiceKey
		}) {
			return nil, genhighbay.MakeTerminalUnavailable(errors.New("The terminal selection is no longer valid. Choose an agent again in Agents."))
		}
		f.calls = append(f.calls, "ticket:builder/"+*p.ServiceKey)
	}
	return &genhighbay.TerminalTicketResult{Ticket: fixtureTerminalTicket, TerminalID: "fixture-terminal", ExpiresAt: "2026-11-26T12:00:30Z"}, nil
}

// AttachTerminal records the viewer's request, then answers every input frame
// with an output frame carrying the same bytes until the viewer closes the
// stream, so a test sees frames cross in both directions.
func (f *teamServiceFixture) AttachTerminal(
	_ context.Context, p *genhighbay.AttachRoleTerminalPayload, stream genhighbay.AttachRoleTerminalServerStream,
) error {
	f.mu.Lock()
	f.calls = append(f.calls, "attach:"+p.Role)
	f.attached = p
	f.mu.Unlock()
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.Close()
		}
		if err != nil {
			return err
		}
		input, ok := frame.ClientFrame.AsInput()
		if !ok {
			continue
		}
		f.mu.Lock()
		f.typed++
		f.mu.Unlock()
		output := genhighbay.NewTerminalServerEventOutput(&genhighbay.TerminalOutputFrame{Data: input.Data})
		if err := stream.Send(&genhighbay.TerminalServerFrame{ServerFrame: output}); err != nil {
			return err
		}
	}
}

// ListAgentOptions returns an installed-client fixture without executable discovery.
func (f *teamServiceFixture) ListAgentOptions(ctx context.Context) (*genhighbay.ListTeamAgentOptionsResult, error) {
	f.mu.Lock()
	options := f.options
	f.mu.Unlock()
	agents := fixtureAgentOptions()
	if options != nil {
		var err error
		agents, err = options(ctx)
		if err != nil {
			return nil, err
		}
	}
	return &genhighbay.ListTeamAgentOptionsResult{
		Agents: agents, SuggestedChoices: fixtureAgentChoices(agents),
	}, nil
}

// ListInstalledAgents returns fixture executables without requesting probe results.
func (f *teamServiceFixture) ListInstalledAgents(
	ctx context.Context,
) (*genhighbay.ListTeamInstalledAgentsResult, error) {
	f.mu.Lock()
	list := f.installedOptions
	f.mu.Unlock()
	options := fixtureAgentOptions()
	if list != nil {
		var err error
		options, err = list(ctx)
		if err != nil {
			return nil, err
		}
	}
	agents := make([]*genhighbay.InstalledAgentExecutable, 0, len(options))
	for _, option := range options {
		agents = append(agents, &genhighbay.InstalledAgentExecutable{
			Client: option.Client, Program: option.Program, Title: option.Title,
		})
	}
	return &genhighbay.ListTeamInstalledAgentsResult{
		Agents: agents, SuggestedChoices: fixtureAgentChoices(options),
	}, nil
}

// fixtureAgentChoices assigns the fixture's first and last agents to distinct roles.
func fixtureAgentChoices(agents []*genhighbay.InstalledAgentOption) map[string]*genhighbay.RoleAgentChoice {
	choices := make(map[string]*genhighbay.RoleAgentChoice)
	if len(agents) > 0 {
		first, last := agents[0], agents[len(agents)-1]
		choices["guide"] = &genhighbay.RoleAgentChoice{Client: first.Client, Program: first.Program}
		choices["skeptic"] = &genhighbay.RoleAgentChoice{Client: last.Client, Program: last.Program}
		choices["builder"] = choices["guide"]
		choices["test_writer"] = choices["skeptic"]
	}
	return choices
}

// ListInstalledAgentClients provides family names for the review workflow.
func (f *teamServiceFixture) ListInstalledAgentClients(context.Context) ([]string, error) {
	return []string{"codex", "claude"}, nil
}

// fixtureAgentOptions provides deterministic metadata; no executable is launched.
func fixtureAgentOptions() []*genhighbay.InstalledAgentOption {
	login := "claude auth login"
	claudePermissions := "Bypasses Claude Code tool permission checks in this project folder."
	codexPermissions := "Disables approval prompts and runs commands without Codex sandboxing."
	return []*genhighbay.InstalledAgentOption{
		{Client: "codex", Program: "/fixture/codex", Title: "Codex", CatalogStatus: "reported", SignInStatus: "unknown",
			Models: []*genhighbay.InstalledAgentModel{}, DefaultEfforts: []string{},
			LaunchOptionsStatus: "reported",
			ModelSupported:      true, ThinkingSupported: true,
			YoloSupported: true, YoloEffect: &codexPermissions},
		{Client: "claude", Program: "/fixture/claude", Title: "Claude Code", CatalogStatus: "reported", SignInStatus: "signed_out",
			LoginCommand:        &login,
			DefaultEfforts:      []string{"low", "high"},
			Models:              []*genhighbay.InstalledAgentModel{{ID: "default", DisplayName: "Default", Efforts: []string{"low", "high"}}},
			LaunchOptionsStatus: "reported",
			ModelSupported:      true, ThinkingSupported: true,
			YoloSupported: true, YoloEffect: &claudePermissions},
	}
}

// DismissNotice persists an immutable snapshot replacement without outside effects.
func (f *teamServiceFixture) DismissNotice(ctx context.Context, notice string) error {
	f.mu.Lock()
	dismiss := f.dismiss
	f.mu.Unlock()
	if dismiss != nil {
		if err := dismiss(ctx, notice); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapshot.DismissedNotices = append(append([]string{}, f.snapshot.DismissedNotices...), notice)
	return nil
}

// AskPersonQuestion records the ask and returns one saved open question.
func (f *teamServiceFixture) AskPersonQuestion(
	ctx context.Context, role, handle, question, context string, subject *genhighbay.PersonQuestionSubject,
) (*genhighbay.AskPersonResult, error) {
	f.mu.Lock()
	hook := f.askPerson
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, role, handle, question, context, subject)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, fixtureAskedQuestion{
		role: role, handle: handle, question: question, context: context, subject: subject,
	})
	id := fmt.Sprintf("q-fixture-%d", len(f.asked))
	ref := &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: len(f.asked), SentAtMs: int64(len(f.asked))}
	f.personQuestions = append(f.personQuestions, &genhighbay.PersonQuestionRequest{
		QuestionID: id, Role: role, Handle: handle, Subject: subject, Question: question,
		Message: ref, AskedAt: "2026-01-01T00:00:00Z",
	})
	return &genhighbay.AskPersonResult{
		QuestionID: id, Subject: subject, Message: ref,
		Answers: f.takePersonAnswersLocked(handle),
	}, nil
}

// PendingPersonAnswers returns the fixture's undelivered answers for one
// handle without deleting them.
func (f *teamServiceFixture) PendingPersonAnswers(
	_ context.Context, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*genhighbay.PersonQuestionAnswer{}, f.personAnswers[handle]...), nil
}

// TakePersonAnswers drains and returns the fixture's undelivered answers
// for one handle.
func (f *teamServiceFixture) TakePersonAnswers(
	_ context.Context, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.takeAnswersErr != nil {
		return nil, f.takeAnswersErr
	}
	return f.takePersonAnswersLocked(handle), nil
}

// takePersonAnswersLocked drains one handle's fixture answers. The caller
// holds f.mu.
func (f *teamServiceFixture) takePersonAnswersLocked(handle string) []*genhighbay.PersonQuestionAnswer {
	answers := f.personAnswers[handle]
	delete(f.personAnswers, handle)
	if answers == nil {
		return []*genhighbay.PersonQuestionAnswer{}
	}
	return answers
}

// WithdrawPersonQuestion records the withdrawal and removes the question.
func (f *teamServiceFixture) WithdrawPersonQuestion(
	ctx context.Context, role, handle, questionID, reason string,
) (*genhighbay.WithdrawQuestionResult, error) {
	f.mu.Lock()
	hook := f.withdrawQuestion
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, role, handle, questionID, reason)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.personQuestions = slices.DeleteFunc(f.personQuestions, func(q *genhighbay.PersonQuestionRequest) bool {
		return q.QuestionID == questionID
	})
	return &genhighbay.WithdrawQuestionResult{
		QuestionID: questionID, Answers: f.takePersonAnswersLocked(handle),
	}, nil
}

// DismissPersonQuestion records the silent dismissal and removes the
// matching open question from the fixture's observed state.
func (f *teamServiceFixture) DismissPersonQuestion(ctx context.Context, questionID string) error {
	f.mu.Lock()
	hook := f.dismissQuestion
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, questionID); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dismissedIDs = append(f.dismissedIDs, questionID)
	f.personQuestions = slices.DeleteFunc(f.personQuestions, func(q *genhighbay.PersonQuestionRequest) bool {
		return q.QuestionID == questionID
	})
	return nil
}

// StopWorkers has no process effect in tests that exercise other owners.
func (f *teamServiceFixture) StopWorkers(context.Context, BuildIdentity) error { return nil }

// Close joins no processes in this fixture.
func (f *teamServiceFixture) Close() error { return nil }

// RegisterBuildRoles records registration without starting any terminal or process.
func (f *teamServiceFixture) RegisterBuildRoles(ctx context.Context, folders BuildFolders) error {
	f.mu.Lock()
	f.calls = append(f.calls, "register")
	register := f.register
	f.mu.Unlock()
	if register != nil {
		return register(ctx, folders)
	}
	return nil
}

// BindAssignments records the assignment reader before supervision starts.
func (f *teamServiceFixture) BindAssignments(read AssignmentReader) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bound = read
}

// SkepticQueueReadBlocked has no delivery state in this fixture.
func (f *teamServiceFixture) SkepticQueueReadBlocked() {}

// BeginSkepticQueueRead has no delivery state in this fixture.
func (f *teamServiceFixture) BeginSkepticQueueRead() SkepticQueueRead {
	return SkepticQueueRead{}
}

// RecordRoleActivity updates the fixture's role snapshot after a work step.
// Like the project's owner, its callback ends only the step it published.
func (f *teamServiceFixture) RecordRoleActivity(
	_ context.Context, caller Principal, changeID, activity string, _ *BuildIdentity,
) func(RoleStepEnd, string, string) {
	if f.replacedProgram != "" && caller.Program == f.replacedProgram {
		return nil
	}
	role, callerID := string(caller.Kind), caller.CallerID
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, state := range f.snapshot.Roles {
		if state.Role == role && (callerID == "" || state.Handle == "" || state.Handle == callerID || role != "builder") {
			roles := slices.Clone(f.snapshot.Roles)
			next := *state
			next.ActiveChangeID = nil
			if changeID != "" {
				next.ActiveChangeID = &changeID
			}
			next.Activity = &activity
			roles[i] = &next
			f.snapshot.Roles = roles
			key := RoleActivityKey(state.Role, state.Handle)
			if f.pendingActivities == nil {
				f.pendingActivities = make(map[string]bool)
			}
			f.pendingActivities[key] = true
			return func(end RoleStepEnd, savedChangeID, completedActivity string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				if i < len(f.snapshot.Roles) && f.snapshot.Roles[i] == &next {
					delete(f.pendingActivities, key)
					roles := slices.Clone(f.snapshot.Roles)
					saved := next
					switch end {
					case RoleStepRetain:
						if completedActivity != "" {
							saved.Activity = &completedActivity
						}
						if savedChangeID != "" {
							saved.ActiveChangeID = &savedChangeID
						}
						roles[i] = &saved
					case RoleStepClear:
						saved.Activity, saved.ActiveChangeID = nil, nil
						roles[i] = &saved
					default:
						roles[i] = state
					}
					f.snapshot.Roles = roles
				}
			}
		}
	}
	return nil
}

// RecordRoleProgress stores the latest reported progress on the matching fixture role.
func (f *teamServiceFixture) RecordRoleProgress(
	role, callerID, program, terminal string, progress *genhighbay.TeamRoleProgress, work *BuildWork,
) error {
	if f.replacedProgram != "" && program == f.replacedProgram {
		return genhighbay.MakeArchitectReplaced(errors.New("another session now runs the Architect"))
	}
	f.mu.Lock()
	f.reportedTerminal = terminal
	progress.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	cb := f.recordProgress
	for i, state := range f.snapshot.Roles {
		if state.Role == role && (callerID == "" || state.Handle == "" || state.Handle == callerID || role != "builder") {
			roles := slices.Clone(f.snapshot.Roles)
			next := *state
			next.Progress = progress
			roles[i] = &next
			f.snapshot.Roles = roles
			break
		}
	}
	f.mu.Unlock()
	if cb != nil {
		cb(role, callerID, progress, work)
	}
	return nil
}

// Supervise is a bounded stand-in that ends when its owner does.
func (f *teamServiceFixture) Supervise(ctx context.Context, read AssignmentReader, _ chan struct{}) error {
	if f.supervise != nil {
		return f.supervise(ctx, read)
	}
	<-ctx.Done()
	return nil
}

// recorded returns the calls the fixture has seen so far, in order.
func (f *teamServiceFixture) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

// testTeamBinding supplies an independent team with no roles assigned yet.
func testTeamBinding() *TeamBinding {
	return &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{Team: "test-team"},
	}}
}

// TestTeamAgentOptionsReturnsBuildRoles binds discovery to the saved evaluator
// contract, rather than guessing needed roles from currently running panes.
func TestTeamAgentOptionsReturnsBuildRoles(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprint(stored), func(t *testing.T) {
			opts := Options{Team: &TeamBinding{Owner: "owner", Service: &teamServiceFixture{}}}
			want := []string{"builder", "test_writer"}
			if stored {
				opts.BuildCacheDir = t.TempDir()
				opts.Verification = &VerificationConfig{RunsDir: t.TempDir()}
				want = []string{"builder"}
			}
			cp := newControlPlane(t, opts)
			handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
				return Principal{ID: "owner", Kind: CallerUser}, nil
			})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest("GET", "/team/agent-options", nil))
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var result genclient.ListTeamAgentOptionsResponseBody
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			require.NoError(t, genclient.ValidateListTeamAgentOptionsResponseBody(&result))
			assert.Equal(t, want, result.BuildRoles)
			require.Len(t, result.Agents, 2)
			assert.NotNil(t, result.Agents[0].Models)
			assert.Empty(t, result.Agents[0].Models)
			claude := result.Agents[1]
			assert.Equal(t, "reported", *claude.CatalogStatus)
			assert.Equal(t, "signed_out", *claude.SignInStatus)
			assert.Equal(t, []string{"low", "high"}, claude.DefaultEfforts)
			require.NotNil(t, claude.LoginCommand)
			assert.Equal(t, "claude auth login", *claude.LoginCommand)
			require.Len(t, claude.Models, 1)
			assert.Equal(t, "default", *claude.Models[0].ID)
			assert.Equal(t, []string{"low", "high"}, claude.Models[0].Efforts)

			response = httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest("GET", "/team/installed-agents", nil))
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var installed genclient.ListTeamInstalledAgentsResponseBody
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &installed))
			require.NoError(t, genclient.ValidateListTeamInstalledAgentsResponseBody(&installed))
			assert.Equal(t, want, installed.BuildRoles)
			require.Len(t, installed.Agents, 2)
			assert.Equal(t, *result.Agents[0].Program, *installed.Agents[0].Program)
		})
	}
}

// TestTeamUserTransport enforces user-only access before the owner sees a call,
// including management, and validates the role with the generated decoder.
// The terminal stream's route is a WebSocket upgrade; TestRoleTerminalStream
// sends it.
func TestTeamUserTransport(t *testing.T) {
	t.Parallel()
	routes := []struct{ method, path, body string }{
		{"GET", "/team", ""},
		{"GET", "/team/conversation", ""},
		{"POST", "/team/messages", `{"to":"builder","text":"Please rerun the checks."}`},
		{"POST", "/team/agents", `{}`},
		{"POST", "/team/roles/builder/restart", `{"agent_handle":"agent-1","managed_terminal_ids":[]}`},
		{"POST", "/team/roles/builder/terminal-ticket?agent_handle=builder-fixture", ""},
		{"GET", "/team/agent-options", ""},
		{"GET", "/team/installed-agents", ""},
		{"POST", "/team/notices/dismiss", `{"notice":"single_agent_family"}`},
	}
	for _, kind := range []CallerKind{CallerUser, CallerGuide, CallerBuilder, CallerTestWriter, CallerManagement} {
		t.Run(string(kind), func(t *testing.T) {
			f := &teamServiceFixture{}
			cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "owner", Service: f}})
			handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return Principal{ID: "owner", Kind: kind}, nil })
			for _, route := range routes {
				response := httptest.NewRecorder()
				request := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				if kind == CallerUser {
					request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
				}
				handler.ServeHTTP(response, request)
				if kind == CallerUser {
					assert.Less(t, response.Code, 300, "%s %s: %s", route.method, route.path, response.Body.String())
				} else {
					assert.Equal(t, 403, response.Code, "%s %s: %s", route.method, route.path, response.Body.String())
				}
			}
			if kind == CallerUser {
				assert.Equal(t, []string{
					"read", "conversation", "send:builder", "start",
					"restart:builder:saved", "ticket:builder",
				}, f.recorded())
			} else {
				assert.Empty(t, f.recorded())
			}
			response := httptest.NewRecorder()
			request := httptest.NewRequest("POST", "/team/roles/other/restart", strings.NewReader(`{"agent_handle":"agent-1","managed_terminal_ids":[]}`))
			request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
			handler.ServeHTTP(response, request)
			assert.Equal(t, 400, response.Code)
			response = httptest.NewRecorder()
			request = httptest.NewRequest("POST", "/team/roles/builder/restart", strings.NewReader(`{}`))
			request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
			handler.ServeHTTP(response, request)
			assert.Equal(t, 400, response.Code, "the terminal list must be present even when empty")
		})
	}
	for _, tc := range []struct {
		name, path, body, call string
		status                 int
		owner                  *teamServiceFixture
	}{
		{
			name: "role_not_running", path: "/team/roles/builder/restart", body: `{"agent_handle":"agent-1","managed_terminal_ids":[]}`,
			call: "restart:builder:saved", status: http.StatusConflict,
			owner: &teamServiceFixture{restartErr: genhighbay.MakeRoleNotRunning(
				errors.New("that role runs in a session Highbay did not start; restart it there"),
			)},
		},
		{
			name: "team_unavailable", path: "/team/agents", body: `{}`, call: "start", status: http.StatusServiceUnavailable,
			owner: &teamServiceFixture{start: func(context.Context) (*genhighbay.ProjectTeam, error) {
				return nil, genhighbay.MakeTeamUnavailable(errors.New("run chorus status to see the error (highbay up installs and starts it), then try again"))
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "owner", Service: tc.owner}})
			handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
				return Principal{ID: "owner", Kind: CallerUser}, nil
			})
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
			handler.ServeHTTP(response, request)
			assert.Equal(t, tc.status, response.Code, response.Body.String())
			assert.Equal(t, tc.name, response.Header().Get("goa-error"))
			var refusal struct{ Name string }
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &refusal))
			assert.Equal(t, tc.name, refusal.Name)
			assert.Equal(t, []string{tc.call}, tc.owner.recorded())
		})
	}
}

// TestVerificationReplyRefusesOtherDestinations verifies that a failed check
// cannot be sent with routing fields that name someone or something else.
func TestVerificationReplyRefusesOtherDestinations(t *testing.T) {
	team := &teamServiceFixture{}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "owner", Service: team}})
	ctx := asCaller("owner", CallerUser)
	for _, tc := range []struct {
		name   string
		choose func(*genhighbay.SendTeamMessagePayload)
	}{
		{"team", func(p *genhighbay.SendTeamMessagePayload) { p.To = "team" }},
		{"another service", func(p *genhighbay.SendTeamMessagePayload) { p.ServiceKey = new("shipping") }},
		{"another message", func(p *genhighbay.SendTeamMessagePayload) { p.ReplyTo = new(1) }},
		{"Architect client", func(p *genhighbay.SendTeamMessagePayload) {
			p.GuideChoice = &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &genhighbay.SendTeamMessagePayload{
				To: "builder", Text: "What did the check see?",
				Context: genhighbay.NewTeamMessageSubjectVerificationFailure(&genhighbay.VerificationFailureReply{
					RunID: "run-1", Check: &genhighbay.VerificationCheckLocation{ScenarioID: "shipping"},
					Builder: &genhighbay.VerificationRepairBuilder{
						Handle: "builder-1", ServiceKey: "catalog", Generation: strings.Repeat("1", 64),
					},
				}),
			}
			tc.choose(p)
			_, err := cp.SendTeamMessage(ctx, p)
			var refusal *goa.ServiceError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, "unprocessable", refusal.Name)
			assert.Contains(t, refusal.Message, "goes to its assigned Builder")
		})
	}
	assert.Empty(t, team.recorded())
}

// TestTeamAgentChangeListDescription exposes only readable facts to an agent;
// its opaque version must not instruct the agent to read the user-only team API.
func TestTeamAgentChangeListDescription(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	server := httptest.NewServer(NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{"builder": {ID: "owner", Kind: CallerBuilder}})))
	defer server.Close()
	raw := mcpRequest(t, server.URL, "builder", "tools/list", "", `{}`)
	var catalog struct {
		Tools []struct {
			Name         string          `json:"name"`
			Description  string          `json:"description"`
			OutputSchema json.RawMessage `json:"outputSchema"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(raw, &catalog))
	found := false
	for _, tool := range catalog.Tools {
		assert.NotContains(t, []string{"get_team", "show_team_pane", "start_team_agents"}, tool.Name)
		if tool.Name == "list_changes" {
			found = true
			assert.NotContains(t, tool.Description, "get_team")
			assert.NotContains(t, string(tool.OutputSchema), "team snapshot")
			assert.Contains(t, string(tool.OutputSchema), "Compare it only for equality")
		}
	}
	assert.True(t, found)
}

// TestTeamUserResourceOwner refuses another user principal before the single
// bound project owner sees any read or action, independently of caller purpose.
func TestTeamUserResourceOwner(t *testing.T) {
	t.Parallel()
	f := &teamServiceFixture{}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "alice", Service: f}})
	handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: "bob", Kind: CallerUser}, nil
	})
	for _, request := range []struct{ method, path, body string }{
		{"GET", "/team", ""}, {"POST", "/team/agents", `{}`},
	} {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
		req.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
		handler.ServeHTTP(response, req)
		assert.Equal(t, http.StatusForbidden, response.Code)
		assert.NotContains(t, response.Body.String(), "alice")
		assert.NotContains(t, response.Body.String(), "bob")
	}
	assert.Empty(t, f.calls)
}

// TestTeamVersionBelongsToResourceOwner keeps other owners' change-list waits
// independent of the bound team's activity and never reads that team for them.
func TestTeamVersionBelongsToResourceOwner(t *testing.T) {
	t.Parallel()
	f := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{Team: "team"}}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "alice", Service: f}})
	cp.changesWait = time.Millisecond
	alice, bob := asCaller("alice", CallerUser), asCaller("bob", CallerUser)
	a, err := cp.ListChanges(alice)
	require.NoError(t, err)
	b, err := cp.ListChanges(bob)
	require.NoError(t, err)
	assert.Equal(t, []string{"read"}, f.calls, "only the owner's list reads the bounded team snapshot")
	f.mu.Lock()
	f.snapshot.Roles = []*genhighbay.TeamRoleState{{Role: "builder", Handle: "builder", State: "waiting", Attention: "none", Assignment: "unread"}}
	f.calls = nil
	f.mu.Unlock()
	bobWait, err := cp.WaitForChanges(bob, &genhighbay.WaitForChangesPayload{Since: b.Version})
	require.NoError(t, err)
	assert.Equal(t, b.Version, bobWait.Version)
	bobList, err := cp.ListChanges(bob)
	require.NoError(t, err)
	assert.Equal(t, b.Version, bobList.Version)
	assert.Empty(t, f.calls, "other owners never read the bound team's state")
	aliceWait, err := cp.WaitForChanges(alice, &genhighbay.WaitForChangesPayload{Since: a.Version})
	require.NoError(t, err)
	assert.NotEqual(t, a.Version, aliceWait.Version)
}

// TestTeamAssignmentGenerations reads only the binding's owner, preserves stale
// revision debt, and proves neither inspection nor a failed read marks it read.
func TestTeamAssignmentGenerations(t *testing.T) {
	t.Parallel()
	f := &teamServiceFixture{}
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(),
		Team: &TeamBinding{Owner: "alice@example.com", Service: f}}
	cp := newBuildControlPlane(t, opts)
	card := buildableChange(t, cp, "alice@example.com")
	saveAssignedBuildFixture(t, cp, card)
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)
	first, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, first.BuilderHasWork)
	assert.True(t, first.TestWriterHasWork)
	require.Len(t, first.Unread, 2)
	assert.Equal(t, "builder", first.Unread[0].Role)
	assert.Len(t, first.Unread[0].Generation, 64)
	second, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, first, second)
	saved := mustOpenBuildFile(t, cp)
	assert.False(t, saved.Builder.Read)
	assert.False(t, saved.TestWriter.Read)
	// A later request revision does not automatically erase an earlier assignment.
	cp.mu.Lock()
	record, found, loadErr := cp.cards.load("alice@example.com")
	var revErr, saveErr error
	if loadErr == nil && found {
		previous := record.revisionInForce()
		latest := *record.card
		record.card = &latest
		record.card.Prompt = "Changed request"
		record.card.RequestRevision, revErr = computeCanonicalRevision(record.card, record.owner, record.designCommit)
		if revErr == nil {
			record.rememberDesign(previous)
			saveErr = cp.cards.save(record)
		}
	}
	cp.mu.Unlock()
	require.NoError(t, loadErr)
	require.True(t, found)
	require.NoError(t, revErr)
	require.NoError(t, saveErr)
	stale, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, first, stale)
	makeBuildFixtureBuilderCopy(t, cp)
	assignment, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	require.Len(t, assignment.Agreements, 1)
	assert.Equal(t, card.RequestRevision, assignment.Agreements[0].RequestRevision)
	assert.Equal(t, card.ChangeID, assignment.Agreements[0].ChangeID)
	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, owed.BuilderHasWork, "reading an assignment leaves the builder with work until a run passes")
	assert.True(t, owed.TestWriterHasWork)
	require.Len(t, owed.Unread, 1)
	assert.Equal(t, "test_writer", owed.Unread[0].Role)
	// Owner read errors remain errors, rather than an empty successful owed set.
	name := filepath.Join(cp.cards.dir, openBuildRecordFile)
	original, err := os.ReadFile(name)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(name, []byte("broken"), 0600))
	_, err = cp.assignmentGenerations(t.Context())
	assert.Error(t, err)
	require.NoError(t, os.WriteFile(name, original, 0600))
}

// TestAssignmentInventoryToleratesUnreadableCard proves one truly
// unreadable Change Card (broken beyond unknown fields) does not refuse the
// assignment inventory for the readable cards: it is omitted, and its work
// is absent until the record is repaired. Restoring the all()-based refusal
// in assignmentGenerations makes this fail.
func TestAssignmentInventoryToleratesUnreadableCard(t *testing.T) {
	t.Parallel()
	f := &teamServiceFixture{}
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(),
		Team: &TeamBinding{Owner: "alice@example.com", Service: f}}
	cp := newBuildControlPlane(t, opts)
	card := buildableChange(t, cp, "alice@example.com")
	saveAssignedBuildFixture(t, cp, card)
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)

	require.NoError(t, os.WriteFile(cp.cards.path("broken"), []byte("{"), 0o600))
	assignments, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, assignments.BuilderHasWork)
	assert.True(t, assignments.TestWriterHasWork)
	require.Len(t, assignments.Unread, 2)
}

// TestTeamAssignmentGenerationsMatchBuildWork uses the saved build's actual
// projection: a stored evaluator has no test-writer work, but still owes the
// builder's read. Ordinary projects continue to owe both unread assignments.
func TestTeamAssignmentGenerationsMatchBuildWork(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary project", true: "stored evaluator"}[stored], func(t *testing.T) {
			opts := Options{Team: &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}}
			if stored {
				opts.BuildCacheDir = t.TempDir()
				opts.Verification = &VerificationConfig{RunsDir: t.TempDir()}
			}
			cp := newBuildControlPlane(t, opts)
			card := buildableChange(t, cp, "chg")
			user := asCaller("alice@example.com", CallerUser)
			saveAssignedBuildFixture(t, cp, card)
			read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
			require.NoError(t, err)
			build, ok := read.Build.AsStarted()
			require.True(t, ok)
			assert.Equal(t, card.RequestRevision, build.RequestRevision)
			wantTests := genhighbay.WrittenTestProgressKindAssigned
			wantRoles := []string{"builder", "test_writer"}
			if stored {
				wantTests = genhighbay.WrittenTestProgressKindNotUsed
				wantRoles = []string{"builder"}
			}
			assert.Equal(t, wantTests, build.TestWriter.Tests.Kind())
			owed, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.True(t, owed.BuilderHasWork)
			assert.Equal(t, !stored, owed.TestWriterHasWork)
			roles := make([]string, 0, len(owed.Unread))
			for _, item := range owed.Unread {
				roles = append(roles, item.Role)
			}
			assert.Equal(t, wantRoles, roles)
			saved := mustOpenBuildFile(t, cp)
			assert.False(t, saved.Builder.Read)
			assert.False(t, saved.TestWriter.Read, "unused is derived, never a fabricated read")
			makeBuildFixtureBuilderCopy(t, cp)
			_, err = getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
			require.NoError(t, err)
			remaining, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.True(t, remaining.BuilderHasWork)
			assert.Equal(t, !stored, remaining.TestWriterHasWork)
			if stored {
				assert.Empty(t, remaining.Unread)
			} else {
				require.Len(t, remaining.Unread, 1)
				assert.Equal(t, "test_writer", remaining.Unread[0].Role)
			}
		})
	}
}

// TestTeamSupervisorOwnedShutdown proves startup admission, cancel and drain
// happen even without Live configured, and failures have a bounded retry delay.
func TestTeamSupervisorOwnedShutdown(t *testing.T) {
	t.Parallel()
	for _, early := range []bool{false, true} {
		t.Run(map[bool]string{false: "drain", true: "early return"}[early], func(t *testing.T) {
			started := make(chan struct{}, 2)
			stopped := make(chan struct{})
			f := &teamServiceFixture{}
			f.supervise = func(ctx context.Context, read AssignmentReader) error {
				if early {
					started <- struct{}{}
					return assert.AnError
				}
				_, err := read(ctx)
				assert.NoError(t, err)
				started <- struct{}{}
				<-ctx.Done()
				close(stopped)
				return nil
			}
			cp, err := newControlPlaneFixture(Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{Owner: "owner", Service: f}})
			require.NoError(t, err)
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("supervisor did not start")
			}
			require.NoError(t, cp.Close())
			if !early {
				select {
				case <-stopped:
				default:
					t.Fatal("close returned before supervisor drained")
				}
			}
			assert.Empty(t, started, "unexpected immediate retry")
		})
	}
}

// TestTeamSupervisorNormalOwnerCompletion ends the worker without a failure
// or a retry when the project's independent lifetime finishes before CP.Close.
func TestTeamSupervisorNormalOwnerCompletion(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	started, lifetime := make(chan struct{}, 2), make(chan struct{})
	f := &teamServiceFixture{supervise: func(context.Context, AssignmentReader) error {
		started <- struct{}{}
		<-lifetime
		return nil
	}}
	cp := newControlPlane(t, Options{TracerProvider: provider, Team: &TeamBinding{Owner: "owner", Service: f}})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	close(lifetime)
	drained := make(chan struct{})
	go func() { cp.teamWorker.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(time.Second):
		t.Fatal("normal project completion did not drain CP worker")
	}
	assert.NoError(t, cp.serverCtx.Err(), "the control plane remains live")
	assert.Empty(t, started, "normal completion must not restart the owner")
	assert.Empty(t, exporter.GetSpans(), "normal completion must not fabricate an error span")
}

// TestTeamWaitingVersionAndHistory proves the existing wait covers every public
// team fact and the conversation, each changed alone, and neither its request
// nor its inner span reaches bounded history.
func TestTeamWaitingVersionAndHistory(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	f := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{Team: "team", Roles: []*genhighbay.TeamRoleState{
		{Role: "builder", Handle: "builder", State: "working", Attention: "none", Assignment: "nothing_owed"},
	}}}
	cp := newControlPlane(t, Options{TracerProvider: provider, Team: &TeamBinding{Owner: "owner", Service: f}})
	cp.changesWait = time.Millisecond
	user := asCaller("owner", CallerUser)
	list, err := cp.ListChanges(user)
	require.NoError(t, err)
	endpoints := genhighbay.NewEndpoints(cp)
	applyOperationPolicy(endpoints, cp.tracer("test"), cp.beginOperationActivity, cp.BeginOperation)
	for _, tc := range []struct {
		name string
		// change replaces one fact of the fixture while its lock is held.
		change func(*genhighbay.TeamRoleState)
	}{
		{"state", func(role *genhighbay.TeamRoleState) { role.State = "needs_you" }},
		{"attention", func(role *genhighbay.TeamRoleState) { role.Attention = "permission" }},
		{"terminal", func(role *genhighbay.TeamRoleState) { role.HasTerminal = true }},
		{"availability", func(role *genhighbay.TeamRoleState) { role.Availability = "connected" }},
		{"terminal managed", func(role *genhighbay.TeamRoleState) { role.TerminalManaged = true }},
		{"assignment", func(role *genhighbay.TeamRoleState) { role.Assignment = "unread" }},
		{"active change", func(role *genhighbay.TeamRoleState) { role.ActiveChangeID = new("chg-1") }},
		{"activity", func(role *genhighbay.TeamRoleState) { role.Activity = new("Writing code") }},
		{"chorus status", func(*genhighbay.TeamRoleState) { f.snapshot.ChorusStatus = "unavailable" }},
		{"conversation message", func(*genhighbay.TeamRoleState) {
			f.conversation.Messages = []*genhighbay.TeamMessage{fixtureTeamMessage("The tests are accepted.")}
		}},
		{"conversation pin", func(*genhighbay.TeamRoleState) {
			f.conversation.Pin = fixtureTeamMessage("Team manifest")
		}},
	} {
		f.mu.Lock()
		next := *f.snapshot.Roles[0]
		tc.change(&next)
		f.snapshot.Roles = []*genhighbay.TeamRoleState{&next}
		f.mu.Unlock()
		result, err := endpoints.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: list.Version})
		require.NoError(t, err)
		assert.NotEqual(t, list.Version, result.(*genhighbay.ChangeListVersion).Version, tc.name)
		list, err = cp.ListChanges(user)
		require.NoError(t, err)
	}
	traces, err := cp.traces.List("owner", "all", 100, nil)
	require.NoError(t, err)
	raw, err := json.Marshal(traces)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "wait_for_changes")
	var names []string
	for _, span := range exporter.GetSpans() {
		names = append(names, span.Name)
	}
	assert.Contains(t, names, waitForChangesSpan)
	assert.Contains(t, names, "highbay.request.wait_for_changes")
}

// TestTeamBindAssignmentsBeforeSupervise proves that controlplane.New binds
// its assignment reader synchronously before starting the background
// supervision worker, so a team request arriving before Supervise runs still
// reads the control plane's assignments.
func TestTeamBindAssignmentsBeforeSupervise(t *testing.T) {
	t.Parallel()
	superviseGate := make(chan struct{})
	f := &teamServiceFixture{}
	f.supervise = func(ctx context.Context, _ AssignmentReader) error {
		<-superviseGate
		f.mu.Lock()
		f.calls = append(f.calls, "supervise")
		f.mu.Unlock()
		<-ctx.Done()
		return nil
	}
	cp, err := newControlPlaneFixture(Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{Owner: "alice@example.com", Service: f}})
	require.NoError(t, err)
	t.Cleanup(func() {
		close(superviseGate)
		assert.NoError(t, cp.Close())
	})

	f.mu.Lock()
	bound := f.bound
	calls := append([]string(nil), f.calls...)
	f.mu.Unlock()
	require.NotNil(t, bound, "BindAssignments must run synchronously before New returns")
	assert.Empty(t, calls, "BindAssignments must not wait for Supervise")
	got, err := bound(t.Context())
	require.NoError(t, err)
	assert.False(t, got.BuilderHasWork)
	assert.False(t, got.TestWriterHasWork)
	assert.Empty(t, got.Unread)
}

// TestWhoHasWorkAndAssignmentLists checks who has work across no build, a
// dropped build, every test-writer state, builder verification runs (before
// start, another change or revision, failed, not completed, passed, and
// unreadable), approval with and without promotion settings, building again,
// and a written-tests build read while stored verification settings are
// configured. Assignment reads and team status agree about who has work.
// Waiting reads leave the saved assignment and its unread state alone.
func TestWhoHasWorkAndAssignmentLists(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	reportDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		RunsDir: runsDir,
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: reportDir,
			Command:   []string{"/bin/sh", "-c", "exit 0", "sh"},
			Timeout:   time.Hour,
		},
	})
	// The no-work and repeated dropped reads in this test wait out the
	// bound; keep it short, above any plausible first-derivation time.
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	commit := productionBuildGit(t, cp.activeWorkspaceDir, "rev-parse", "HEAD")
	suiteCommit := commit
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	writer := asCaller("alice@example.com", CallerTestWriter)

	// 1. Before any build starts, neither role has work.
	none, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, none.BuilderHasWork)
	assert.False(t, none.TestWriterHasWork)
	assert.Nil(t, none.BuildIdentity)
	assert.False(t, none.HasWork("builder"))
	assert.False(t, none.HasWork("test_writer"))
	assert.False(t, none.HasWork("guide"))
	assert.Empty(t, none.Unread)
	bList, err := builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.True(t, bList.waiting())
	wList, err := getTestWriterOutcome(cp, writer)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, wList.Work.Kind())

	// 2. Starting a build gives both roles work; dropping it clears both, and
	// the test writer's work read reports the drop once.
	dropCard := buildableChange(t, cp, "dropped-chg")
	droppedStart := saveAssignedBuildFixture(t, cp, dropCard)
	active, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, active.BuilderHasWork)
	assert.True(t, active.TestWriterHasWork)
	require.NotNil(t, active.BuildIdentity)
	assert.Equal(t, dropCard.ChangeID, active.BuildIdentity.ChangeID)
	assert.False(t, active.Dropped)
	require.Len(t, active.Unread, 2)

	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: dropCard.ChangeID, StartedAt: droppedStart.StartedAt.Format(time.RFC3339Nano),
	})
	require.NoError(t, err)
	afterDrop, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterDrop.BuilderHasWork)
	assert.False(t, afterDrop.TestWriterHasWork)
	assert.Equal(t, active.BuildIdentity, afterDrop.BuildIdentity)
	assert.True(t, afterDrop.Dropped)
	// Both roles observe the end of the Build even though neither has work.
	require.Len(t, afterDrop.Unread, 2)
	assert.Equal(t, "builder", afterDrop.Unread[0].Role)
	assert.Equal(t, NoticeBuilderBuildEnded, afterDrop.Unread[0].NoticeKind)
	assert.Equal(t, "test_writer", afterDrop.Unread[1].Role)
	ended, err := cp.GetBuilderAssignment(builder)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindDropped, ended.Work.Kind())
	wList, err = getTestWriterOutcome(cp, writer)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindDropped, wList.Work.Kind(), "the work read reports the drop the test writer has not read")
	consumed, err := getTestWriterOutcome(cp, writer)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindDropped, consumed.Work.Kind(), "the drop stays this cycle's outcome until a newer build supersedes it")

	// 3. Start a new build after the drop and check every test-writer state:
	// assigned, reported, needs_changes, and could_not_run all count as work;
	// accepted does not.
	card := buildableChange(t, cp, "chg")
	started := saveAssignedBuildFixture(t, cp, card)
	makeBuildFixtureBuilderCopy(t, cp)
	startedAt := started.StartedAt

	// Reading the test writer's assignment clears Unread for test_writer while
	// keeping TestWriterHasWork true and its work outcome assigned.
	_, err = getTestWriterOutcome(cp, writer)
	require.NoError(t, err)
	afterWriterRead, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, afterWriterRead.TestWriterHasWork)
	require.Len(t, afterWriterRead.Unread, 1)
	assert.Equal(t, "builder", afterWriterRead.Unread[0].Role)
	wList, err = getTestWriterOutcome(cp, writer)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, wList.Work.Kind())

	checkedAt := startedAt.Add(time.Second).UTC()
	for _, tc := range []struct {
		name string
		tw   testWriterAssignment
		work bool
	}{
		{
			name: "assigned",
			tw:   testWriterAssignment{State: testsAssigned, Read: false},
			work: true,
		},
		{
			name: "reported",
			tw:   testWriterAssignment{State: testsReported, Read: true},
			work: true,
		},
		{
			name: "needs_changes",
			tw:   testWriterAssignment{State: testsNeedChanges, Read: false, Findings: []string{"missing hook"}, CheckedAt: checkedAt},
			work: true,
		},
		{
			name: "could_not_run",
			tw:   testWriterAssignment{State: testsCouldNotRun, Read: false, Reason: "git failed", Step: stepFailure, CheckedAt: checkedAt},
			work: true,
		},
		{
			name: "accepted",
			tw:   testWriterAssignment{State: testsAccepted, Read: false, Findings: []string{}, Commit: suiteCommit, CheckedAt: checkedAt},
			work: false,
		},
	} {
		t.Run("test_writer_"+tc.name, func(t *testing.T) {
			saveTestWriter(t, cp, "chg", tc.tw)
			got, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.work, got.TestWriterHasWork)
			assert.Equal(t, tc.name == "reported", got.ReportCheckInFlight)
			assert.Equal(t, tc.work, got.HasWork("test_writer"))
			var unreadRoles []string
			for _, item := range got.Unread {
				unreadRoles = append(unreadRoles, item.Role)
			}
			// An accepted verdict is not test work, but it is still unread
			// news the test writer must read, so it owes a generation too.
			if !tc.tw.Read && (tc.work || tc.name == "accepted") {
				assert.Contains(t, unreadRoles, "test_writer")
			} else {
				assert.NotContains(t, unreadRoles, "test_writer")
			}
			listed, err := getTestWriterOutcome(cp, writer)
			require.NoError(t, err)
			wantKind := map[string]genhighbay.TestWriterWorkKind{
				"assigned":      genhighbay.TestWriterWorkKindAssigned,
				"reported":      genhighbay.TestWriterWorkKindReported,
				"needs_changes": genhighbay.TestWriterWorkKindFindings,
				"could_not_run": genhighbay.TestWriterWorkKindCouldNotRun,
				"accepted":      genhighbay.TestWriterWorkKindAccepted,
			}[tc.name]
			assert.Equal(t, wantKind, listed.Work.Kind(), "the work read in state %s", tc.name)
			if tc.name == "assigned" || tc.name == "needs_changes" {
				full, err := getTestWriterMaterial(cp, writer)
				require.NoError(t, err, "the %s outcome carries the assignment material", tc.name)
				assert.Equal(t, "chg", full.ChangeID)
			}
		})
	}

	// Leave tests accepted and mark the builder's assignment read first, then
	// check that reading leaves the builder with work until a verification run
	// of the open build passes.
	acceptTests(t, cp, "chg", suiteCommit)
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	base := mustOpenBuildFile(t, cp).CurrentBaseCommit()
	builderTree := productionBuildGit(t, cp.activeWorkspaceDir, "rev-parse", base+"^{tree}")
	commit = productionBuildGit(
		t, cp.activeWorkspaceDir, "commit-tree", "--no-gpg-sign", builderTree, "-p", base, "-m", "Builder candidate",
	)
	afterBuilderRead, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, afterBuilderRead.BuilderHasWork)
	assert.False(t, afterBuilderRead.TestWriterHasWork)
	assert.Empty(t, afterBuilderRead.Unread)
	bList, err = builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.False(t, bList.waiting())

	saveAssembledCandidateFixture(t, cp, commit)
	spec := reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: suiteCommit, Environment: "sim",
		Artifacts: map[string]string{"shop": strings.Repeat("a", 64)},
	}
	savedBuild := mustOpenBuildFile(t, cp)
	cp.mu.RLock()
	story, storyErr := cp.acceptedVerificationStory(savedBuild, savedBuild.newestAcceptedTarget(), nil)
	cp.mu.RUnlock()
	require.NoError(t, storyErr)
	saveRun := func(changeID, revision string, acceptedAt time.Time, resultJSON string) string {
		runID := verifyrun.NewRunID()
		dir := filepath.Join(runsDir, runID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		plan := verify.Plan{
			CandidateRepo: "/repos/candidate", CandidateCommit: commit, CandidateModule: ".",
			BaseCommit: savedBuild.testsBaseCommit(),
			Binaries:   map[string]string{"shop": "./cmd/shop"},
			SuiteRepo:  "/repos/suite", SuiteCommit: suiteCommit, SuiteModule: "eval",
			SuiteCommand: "./gen/cmd/shop-evals", RequestRevision: revision,
			ReportDir: reportDir, WorkDir: filepath.Join(dir, "work"), Tests: verify.TestsWritten,
		}
		raw, err := json.Marshal(verifyrun.Request{
			RunID: runID, Owner: "alice@example.com", ChangeID: changeID,
			AcceptedAt: acceptedAt.UTC(), Timeout: time.Hour, Plan: plan, StoryContext: story,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), raw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600))
		if resultJSON != "" {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "result.json"), []byte(resultJSON), 0o600))
		}
		return runID
	}

	passBefore := passingReport(t, card.RequestRevision, commit, spec)
	writeReportFile(t, reportDir, passBefore)
	// A passing run accepted before StartedAt does not finish the open build.
	saveRun("chg", card.RequestRevision, startedAt.Add(-time.Second), `{"kind":"report","report_digest":"`+passBefore.Digest+`"}`)
	// A passing run for another change does not finish the open build.
	saveRun("other", card.RequestRevision, startedAt.Add(time.Millisecond), `{"kind":"report","report_digest":"`+passBefore.Digest+`"}`)
	// A passing run for another revision does not finish the open build.
	otherRev := strings.Repeat("e", 64)
	passOtherRev := passingReport(t, otherRev, commit, spec)
	writeReportFile(t, reportDir, passOtherRev)
	saveRun("chg", otherRev, startedAt.Add(2*time.Millisecond), `{"kind":"report","report_digest":"`+passOtherRev.Digest+`"}`)
	// A failed report and an execution_failed run for the open build still leave the builder with work.
	failRep := failingReport(t, card.RequestRevision, commit, spec)
	writeReportFile(t, reportDir, failRep)
	saveRun("chg", card.RequestRevision, startedAt.Add(3*time.Millisecond), `{"kind":"report","report_digest":"`+failRep.Digest+`"}`)
	failedExecutionID := saveRun("chg", card.RequestRevision, startedAt.Add(4*time.Millisecond), `{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"build failed"}`)

	stillWorking, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, stillWorking.BuilderHasWork, "runs before StartedAt, for another change/revision, or failed leave the builder with work")
	assert.NotEmpty(t, stillWorking.LatestCompletedRunID)
	assert.Equal(t, failedExecutionID, stillWorking.LatestCompletedRunID, "a failed build/start/timeout must wake the one-shot builder")
	assert.False(t, stillWorking.LatestRunPassed)
	bList, err = builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.False(t, bList.waiting())

	// Mark the builder's assignment unread on disk, then record a passing run
	// accepted at/after StartedAt. The Builder waits for review, and the
	// unopened assignment generates no notice.
	editBuildFile(t, cp, "chg", func(f map[string]any) map[string]any {
		f["slices"].([]any)[0].(map[string]any)["read"] = false
		return f
	})
	saveRun("chg", card.RequestRevision, startedAt.Add(5*time.Millisecond), `{"kind":"report","report_digest":"`+passBefore.Digest+`"}`)

	afterPass, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterPass.BuilderHasWork)
	assert.False(t, afterPass.TestWriterHasWork)
	assert.True(t, afterPass.LatestRunPassed)
	assert.NotEqual(t, stillWorking.LatestCompletedRunID, afterPass.LatestCompletedRunID)
	assert.Empty(t, afterPass.Unread, "a role without work is never in Unread")
	bList, err = builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.True(t, bList.waiting())
	assert.Equal(t, "review", bList.reason)
	assert.Equal(t, "chg", bList.held.file.ChangeID)
	assert.Equal(t, card.RequestRevision, bList.held.file.RequestRevision)
	assert.False(t, bList.held.file.Slices[0].Read, "waiting does not consume the assignment")

	// Approval changes nothing with or without promotion settings.
	_, err = cp.ApproveMerge(user, approveTargetFixture(t, cp, passBefore))
	require.NoError(t, err)
	cp.promotionTarget = &promotionTargetStub{report: passBefore, artifacts: spec.Artifacts}
	afterApproval, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterApproval.BuilderHasWork)
	assert.False(t, afterApproval.TestWriterHasWork)
	cp.promotionTarget = nil

	// Accepting later tests makes the earlier pass historical. Highbay
	// verifies the checked assembly against the new suite without assigning
	// the Builder work unless the new run needs a repair.
	tree := productionBuildGit(t, cp.activeWorkspaceDir, "write-tree")
	laterSuiteCommit := productionBuildGit(
		t, cp.activeWorkspaceDir, "commit-tree", "--no-gpg-sign", tree, "-p", commit, "-m", "Accept later tests",
	)
	require.NotEqual(t, suiteCommit, laterSuiteCommit)
	saveTestWriter(t, cp, "chg", testWriterAssignment{
		State: testsAccepted, Read: true, Findings: []string{}, Commit: laterSuiteCommit, CheckedAt: checkedAt.Add(time.Second),
	})
	afterLaterTests, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterLaterTests.BuilderHasWork)
	assert.False(t, afterLaterTests.TestWriterHasWork)
	assert.False(t, afterLaterTests.LatestRunPassed, "the earlier pass ran older tests")
	assert.Empty(t, afterLaterTests.Unread)
	bList, err = builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.True(t, bList.waiting())
	assert.Equal(t, "verification", bList.reason)
	assert.False(t, bList.held.file.Slices[0].Read)
	acceptedView, ok := writtenTests(bList.held).AsAccepted()
	require.True(t, ok)
	assert.Equal(t, laterSuiteCommit, acceptedView.Commit)

	suiteCommit = laterSuiteCommit
	laterSpec := spec
	laterSpec.SuiteCommit = laterSuiteCommit
	passLaterTests := passingReport(t, card.RequestRevision, commit, laterSpec)
	writeReportFile(t, reportDir, passLaterTests)
	saveRun("chg", card.RequestRevision, startedAt.Add(6*time.Millisecond), `{"kind":"report","report_digest":"`+passLaterTests.Digest+`"}`)
	afterSecondPass, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterSecondPass.BuilderHasWork, "a pass on the newly accepted tests finishes the builder's work")
	assert.False(t, afterSecondPass.TestWriterHasWork)
	assert.Empty(t, afterSecondPass.Unread)
	bList, err = builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.True(t, bList.waiting())

	// Building again starts a new build after the passed run's AcceptedAt,
	// giving both roles work and unread assignments again (even while the card
	// still holds its saved approval).
	time.Sleep(15 * time.Millisecond)
	saveAssignedBuildFixture(t, cp, card)
	afterNextBuild, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, afterNextBuild.BuilderHasWork)
	assert.True(t, afterNextBuild.TestWriterHasWork)
	require.Len(t, afterNextBuild.Unread, 2)
	bList, err = builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.False(t, bList.waiting())
	wList, err = getTestWriterOutcome(cp, writer)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, wList.Work.Kind())

	// Reading that written-tests build while stored verification settings are
	// configured never gives the test writer work in either the team read or
	// its work outcome.
	cardsDir := cp.cards.dir
	workspaceDir := cp.activeWorkspaceDir
	require.NoError(t, cp.Close())
	configured := newControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		WorkspaceDir: workspaceDir,
		RunsDir:      runsDir,
		Verification: &VerificationConfig{RunsDir: runsDir},
		Team:         &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}},
	})
	// The configured read below returns the waiting no-work outcome;
	// keep its bound short, above any plausible first-derivation time.
	configured.assignmentWait, configured.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	configuredTeam, err := configured.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, configuredTeam.BuilderHasWork)
	assert.False(t, configuredTeam.TestWriterHasWork)
	assert.True(t, configuredTeam.HasWork("builder"))
	assert.False(t, configuredTeam.HasWork("test_writer"))
	require.Len(t, configuredTeam.Unread, 1)
	assert.Equal(t, "builder", configuredTeam.Unread[0].Role)
	bList, err = builderStateForTest(configured, builder)
	require.NoError(t, err)
	assert.False(t, bList.waiting())
	assert.Equal(t, genhighbay.AcceptedTestSnapshotKindNotUsed, writtenTests(bList.held).Kind())
	wList, err = getTestWriterOutcome(configured, writer)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, wList.Work.Kind())

	// A torn run record names no owner, change, or build, so it holds
	// nothing: both assignment reads keep answering from the readable
	// runs exactly as before the corruption.
	corruptDir := filepath.Join(runsDir, verifyrun.NewRunID())
	require.NoError(t, os.MkdirAll(corruptDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(corruptDir, "request.json"), []byte("{"), 0o600))
	_, err = builderStateForTest(configured, builder)
	require.NoError(t, err)
	teams, err := configured.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, teams.BuilderHasWork)
	assert.False(t, teams.TestWriterHasWork)
	require.Len(t, teams.Unread, 1)
	assert.Equal(t, "builder", teams.Unread[0].Role)

	// An attributed damaged run naming this build's target, newer than
	// the target's newest readable run, makes the target's latest
	// result unknown: neither assignment read creates work from the
	// older result. The generations carry no Builder work, and the
	// Builder assignment read waits for verification, exactly as while
	// a run is in progress.
	savedBuild = mustOpenBuildFile(t, configured)
	saveAssembledCandidateFixture(t, configured, savedBuild.CurrentBaseCommit())
	configured.mu.RLock()
	savedBuild, foundBuild, buildErr := configured.cards.loadOpenBuild()
	configured.mu.RUnlock()
	require.NoError(t, buildErr)
	require.True(t, foundBuild)
	target := savedBuild.newestAcceptedTarget()
	require.NotNil(t, target)
	damagedID := verifyrun.NewRunID()
	damagedDir := filepath.Join(runsDir, damagedID)
	require.NoError(t, os.MkdirAll(damagedDir, 0o700))
	raw, err := json.Marshal(map[string]any{
		"run_id":      damagedID,
		"owner":       "alice@example.com",
		"change_id":   card.ChangeID,
		"accepted_at": savedBuild.StartedAt.Add(24 * time.Hour).Format(time.RFC3339Nano),
		"story_context": map[string]any{
			"target_id":        target.ID,
			"build_number":     savedBuild.Number,
			"build_started_at": savedBuild.StartedAt.Format(time.RFC3339Nano),
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(damagedDir, "request.json"), raw, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(damagedDir, "result.json"), []byte("{"), 0o600))
	teams, err = configured.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, teams.BuilderHasWork, "an unknown latest result creates no work from an older result")
	assert.False(t, teams.TestWriterHasWork)
	assert.Empty(t, teams.Unread)
	state, err := builderStateForTest(configured, builder)
	require.NoError(t, err)
	assert.True(t, state.waiting(), "the Builder waits while the latest result is unknown")
	assert.Equal(t, "verification", state.reason, "waiting for verification to run again")
}
