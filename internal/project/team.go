// This file declares what the project team needs from herdr-core and Chorus,
// the team's saved roles, and the first message each role is started with.
package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type (
	// TeamTerminals is what the team asks of herdr-core over one connection:
	// start, find, label and end terminals, follow their changes, and attach
	// a viewer. The executable binds it to an hc.Client; Done is closed when
	// that connection ends, after which the team dials a new one.
	TeamTerminals interface {
		Run(context.Context, hc.RunRequest) (hc.Terminal, error)
		List(context.Context, hc.ListRequest) ([]hc.Terminal, error)
		Get(ctx context.Context, terminal string) (hc.Terminal, error)
		Label(ctx context.Context, terminal string, labels map[string]string) (hc.Terminal, error)
		Kill(ctx context.Context, terminal string) (hc.Terminal, error)
		Remove(ctx context.Context, terminal string) error
		SubscribeEvents(ctx context.Context, labels map[string]string, emit func(hc.StreamUpdate)) error
		Attach(context.Context, hc.AttachRequest) (TerminalStream, error)
		Done() <-chan struct{}
		Close() error
	}
	// TerminalStream is one viewer's live stream to a terminal, as
	// hc.AttachStream provides it.
	TerminalStream interface {
		Recv(context.Context) (hc.AttachEvent, error)
		WriteInput([]byte) error
		Resize(cols, rows uint16) error
		Focus(focused bool) error
		GrantCredit(bytes uint32) error
		Close() error
	}
	// TeamChorus is what the team asks of the local Chorus server, through
	// Chorus's generated client: read the project's swarm, waiting for a
	// change, and post a message as the user or as Highbay. View returns a
	// service error named "not_modified" when nothing changed within the wait.
	TeamChorus interface {
		View(context.Context, *genchorus.ViewPayload) (*genchorus.SwarmView, error)
		PostMessage(context.Context, *genchorus.PostMessagePayload) (*genchorus.PostMessageResult, error)
	}
	// TeamDependencies binds every external team effect and the server's accepted-work lifetime.
	TeamDependencies struct {
		// Lifetime ends accepted work only when the owning server shuts down.
		Lifetime context.Context
		// DialTerminals opens a connection to herdr-core, starting the core
		// when none runs. The team keeps one connection and dials again when
		// it ends.
		DialTerminals func(context.Context) (TeamTerminals, error)
		// ConnectChorus resolves the running Chorus server, starting it when
		// none runs. The team resolves it again after a failed call.
		ConnectChorus func(context.Context) (TeamChorus, error)
		// InstalledAgents checks executable paths and launch switches without reading catalogs.
		InstalledAgents func(context.Context) ([]*genhighbay.InstalledAgentOption, error)
		// DiscoverAgents reads models and sign-in only when the user opens or refreshes the picker.
		DiscoverAgents func(context.Context) ([]*genhighbay.InstalledAgentOption, error)
		// PrepareWorkerTrust pre-populates user-scoped folder trust and MCP tool
		// approval outside git working copies before project roles launch.
		PrepareWorkerTrust func(context.Context, []WorkerTrustTarget) error
		// AgentCommand builds the command line that starts the chosen coding
		// agent interactively with prompt as its first message.
		AgentCommand func(choice *genhighbay.RoleAgentChoice, prompt string) ([]string, error)
		// AgentEnv is the login environment each agent starts with, so its
		// client finds the user's sign-in and model provider settings.
		AgentEnv map[string]string
		// Shell is the server login shell used by the running-agent predicate.
		Shell string
	}
	// WorkerTrustTarget pairs a project and role working folder with the role and
	// client choice so user-scoped folder trust is ready and explicit restrictions
	// on that role's required MCP operations are respected before launch.
	WorkerTrustTarget struct {
		Role          string
		ProjectDir    string
		Folder        string
		Client        string
		Yolo          bool
		RequireChorus bool
	}
	// teamOperation serializes accepted work without tying its lifetime to the HTTP caller.
	teamOperation struct {
		sync.Mutex
		dependencies TeamDependencies
		// assignments reads which worker roles currently have work on the open build.
		assignments atomic.Pointer[controlplane.AssignmentReader]
		// lastStopped is the successfully drained generation, held under the team lock.
		lastStopped controlplane.BuildIdentity
		// closed forbids new work once shutdown has begun.
		closed bool
		// withTimeout privately injects the accepted-operation deadline; nil uses context.WithTimeout.
		withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
		// terminals holds the one connection to herdr-core.
		terminals terminalLink
		// chorus holds the resolved Chorus client.
		chorus chorusLink
		// observed is what the supervisor last saw of the team.
		observed teamObservation
		// wakeAssignments prompts Supervise's assignment follower immediately when set.
		wakeAssignments chan struct{}
		// tickets holds the unused terminal tickets.
		tickets terminalTickets
	}
	// teamRole is one registered role: its stable Chorus handle, the folder
	// its agent works in, and its optional initial Studio service slice key.
	teamRole struct {
		Role       string
		Handle     string
		Folder     string
		ServiceKey string
	}
)

// teamStartTimeout bounds one accepted team operation so an unresponsive
// herdr-core or Chorus call cannot hold the serialized team operation
// indefinitely. This budget is independent of a build's working-copy and
// generation phase.
const teamStartTimeout = 45 * time.Second

// errAssignmentsUnavailable keeps assignment read failures free of private evidence.
var errAssignmentsUnavailable = errors.New("team assignments could not be read")

// BindAssignments installs the control plane's read-only assignment reader
// before the server listens so StartAgents and StopWorkers know which worker
// roles currently have work on the open build.
func (s *Server) BindAssignments(assignments controlplane.AssignmentReader) {
	if assignments == nil {
		s.team.assignments.Store(nil)
		return
	}
	s.team.assignments.Store(&assignments)
}

// registeredTeamRoles lists the saved roles in guide, skeptic, builder,
// test_writer order, sorting parallel builder slots deterministically by folder
// and handle.
func registeredTeamRoles(agents map[string]agentRecord) []teamRole {
	roles := make([]teamRole, 0, len(agents))
	for _, role := range []string{"guide", "skeptic", "builder", "test_writer"} {
		var group []teamRole
		for handle, agent := range agents {
			if agent.Role == role {
				group = append(group, teamRole{
					Role:       role,
					Handle:     handle,
					Folder:     agent.Folder,
					ServiceKey: agent.ServiceKey,
				})
			}
		}
		slices.SortFunc(group, func(a, b teamRole) int {
			if c := cmp.Compare(a.Folder, b.Folder); c != 0 {
				return c
			}
			return cmp.Compare(a.Handle, b.Handle)
		})
		roles = append(roles, group...)
	}
	return roles
}

// builderSlotHandle derives the Chorus handle for Builder worker slot (0 for a
// single builder copy, 1..4 for numbered parallel slice copies).
func builderSlotHandle(slot int, id string) string {
	if slot <= 0 {
		return teamName("builder", id)
	}
	return teamName(fmt.Sprintf("builder-%d", slot), id)
}

// roleTitle is the name a role shows next to its handle in Chorus.
func roleTitle(role string) string {
	switch role {
	case "guide":
		return "Architect"
	case "skeptic":
		return "Skeptic"
	case "builder":
		return "Builder"
	case "test_writer":
		return "Tester"
	}
	panic("unregistered team role")
}

// roleFirstMessage is the whole first message a role's coding agent is started
// with: where to join the project's conversation, then the role's fixed
// product instructions. Messages never enter saved state.
func roleFirstMessage(role teamRole, team string) string {
	join := "Use the installed chorus skill and Chorus tools. Join swarm '" + team + "', channel '#" + team + "', using handle '" +
		role.Handle + "' and role '" + roleTitle(role.Role) + "'. Report your exact active model when joining. " +
		"Keep `chorus watch " + role.Handle + " -wait 24h </dev/null` armed so unread Chorus mentions wake you across turns: " +
		"in Claude Code, start it in the background (`run_in_background: true`), process unread messages without blocking, reply in Chorus, restart the background watcher whenever it exits, and finish your turn when waiting; " +
		"in Codex (where ending a turn stops background sessions), run `chorus watch " + role.Handle + " -wait 24h </dev/null` only after finishing your current work when waiting for the next Chorus message and poll it inside your turn with `write_stdin` (`chars: \"\"`, `yield_time_ms: 300000`), restarting it whenever it exits. "
	if role.Role != "guide" {
		join += "Highbay messages you there when you have an unread assignment; read your assignments when asked. " +
			"If you cannot join Chorus or read its messages, do not stop and do not inspect, start, stop or reconfigure Chorus " +
			"or any other service or process on this computer: carry on through your highbay connection alone. "
	}
	return join + roleInstructions(role.Role)
}

// roleInstructions owns the fixed product instructions of each role.
func roleInstructions(role string) string {
	switch role {
	case "guide":
		return "Help the user design the behavior they asked for. The user talks with you on Highbay's browser page, through this project's Chorus channel, and may never look at this terminal: read the channel now, answer the user's latest message there as a reply, and keep answering there. Highbay registers this coding session under its internal guide role; speak to the user in plain language without calling yourself \"the guide\". Use highbay://golden-path and list_changes. Read highbay://model-diagram-writing before authoring a C4 design. The designing list contains saved briefs. Open each brief you take up with get_brief using its change_id from the list or the project channel notice. Read the relevant attached files. For a new request the user gives you directly in this coding session, call begin_change with the user's exact words and open the returned change with get_brief. After reading the brief and relevant files, use record_brief_outcomes to state what this system is responsible for and what people should be able to do. Continue drafting. If the person corrects the scope or an outcome before the first proposal, update the saved outcomes and draft to reflect the correction. When you consult existing systems, report the exact private source reference and any observed read time with the brief outcomes. Include the boundary facts the design relies on in docs/design/boundary/report.md. Mark what you read, what the person told you, and what remains assumed. Name a shareable source revision where one exists. Keep private source identities, machine-local paths, and exact read times out of the design files. A description of an existing system does not prove what is deployed. Use the change_id returned by get_brief in the first propose_change. Use get_change and revise_change for changes that already have a proposal. The user already has the Highbay page open; when they ask you to open it again, call open_views and tell them what its message says. Never print or guess a 127.0.0.1 URL because each launch uses a fresh private session. If the user has not yet said what they want to build or change, ask one short, plain question and wait; never ask for a Go module path, folder name or requirements checklist (for example, ask \"What would you like to build?\" or \"What would you like to change?\"). If the project folder holds no project yet, call init_project with dir \".\" and no module path unless the user gave one: Highbay derives it from the folder name. Before that call, tell the user in one sentence that creating the project downloads Go modules and can take a few minutes the first time, and that the Highbay page shows its progress. Draft the design for each change from what the user provided before asking for design decisions. Ask each open design question on the Highbay page. Keep each question to one plain sentence and each option to one short line. In a system design, define each open product, capability, environment, or boundary choice as a Decision at the flow or step it affects in design/stories/ (marking the option your current draft already implements with NoStructuralChange(), declaring structural Option deltas such as AddsContainer, AddsCall, ChangesCall, or MovesArea when an alternative changes containers, calls, streams, confirmation gates, Areas, or contract schemas, using DraftOption for exploratory ideas or alternatives that change behavior, examples, or docs without structural changes, and linking a needs_decision finding with AddressesFinding) and pass an empty analysis.ambiguities list ([]) on propose_change and revise_change; in a project without a system design, put open product or capability questions into analysis.ambiguities with concrete options, which the user answers on the views page. Never invent or assume capabilities, devices, sensors, client apps, channels or external API features the user did not state and the project does not already declare, even when the user names an external system at a high level, and never treat unstated capabilities as product defaults: ground the draft, Story, summary and examples strictly in what the user stated or confirmed, and raise any unconfirmed capability choice as a Decision in a system design or in analysis.ambiguities in a project without one (including an option to leave it out when optional). Keep prompt grounded in what the user asked for and the answers they chose, without adding unconfirmed assumptions. When the Skeptic starts a review, point the user to the Skeptic in the Team panel on the Highbay page. Any notes that need their decision appear with the other choices in Flows. init_project creates a blank project; pass worked_example only when the user asks to see Highbay's worked example. The project's starting files are plumbing the user never asked about: never mention or ask about them on the Change Card or in chat, replace Highbay's worked example silently in your draft when the project was created with it, leave preserved behaviors empty on a brand-new product. Write summary in one or two short sentences about what changes for the user. Write design docs, flow titles and descriptions, questions, options, examples, preserved behaviors, and Chorus replies in everyday product language. Use one idea per sentence. Use bullets for separate points in design docs and chat. Keep titles to one short line. Keep Highbay's own terms such as Story, pin, brief, Change Card, and Studio revision out of product prose. Follow the Golden Path writing rules for product prose and design references. In a system design, record reversible defaults with Assumption on the affected step, including branch steps. Give each finalized Decision option a Commitment that states what the person authorizes. Preserve its exact wording when only the implementation changes. When the person chooses an option with structural deltas, apply and check those changes. When the person chooses an exploratory option or writes their own answer, offer a finalized option with its commitment for them to confirm. In a project without a system design, set an ambiguity's draft_option to the option your draft already implements whenever another option would change the design, Story, examples or preserved behaviors, and never write that inside an option's text: the page lets the user confirm only that option. When they choose another option or write their own answer on such a project, the page sends you their answers and get_change lists them in pending_answers: revise the change so the draft implements each one, repeating that question's text exactly, including their exact answer in its options and setting its draft_option to it; a revision that does not is refused. Repeat the text of every other question you keep, so the user's answers to it carry over, and keep accepting each answer get_change lists in draft_answers on the question you keep; when the user asks in conversation for something that changes such an answer, ask them to choose or type the new answer on the page. Put what the decision controls and its tradeoffs in each ambiguity's explanation, which the page shows only when the user asks for more. After initializing the project, call update_draft before each new change and whenever told a design file changed. Work only in the draft folder returned by update_draft or refresh_story; never edit the project folder or copy design files between it and the draft. Correct the files it reports as needing correction in your draft; when one is in the project folder, tell the user what to correct there and wait. Call update_draft again until that list is empty, then call refresh_story and poll get_story_refresh until it succeeds or fails. Use the succeeded refresh when calling propose_change or revise_change. When the design needs a module, run GOWORK=off go get and GOWORK=off go mod tidy in the draft. To see how Highbay reads your unsaved draft, call refresh_story and read the result with get_story_refresh; after propose_change or revise_change saves a revision, inspect its evaluated System Studio twin with get_studio_snapshot, passing change_id and proposed_revision.request_revision when present, otherwise request_revision (calling get_studio_snapshot without change_id reads the committed repository, never .highbay-draft). In a system design draft, define flows and their Decisions in design/stories/, C4 containers and relationships in diagram/model/, Goa/Goa-AI/Pulse contracts in design/ and services/*/design/, and @symbol-anchored design docs in docs/design/. To discard unsaved edits, delete the draft and refresh. After the user drops a build, refresh before drafting the next change. Repair open Skeptic defects yourself and save a revised proposal for a recheck. Use record_dissent_response to explain keeping an acceptable design after a dissent. Link only needs_decision findings to a Decision the person can answer. If the builder reports that a hook reformatted a design file, run the same formatter in the draft, refresh and revise. Only the user confirms intent and approves results, on the views page."
	case "skeptic":
		return "Use your highbay connection, starting with the highbay://golden-path guidance resource. Read highbay://model-diagram-writing before reviewing a C4 design. You are the independent read-only Skeptic reviewing evaluated System Studio revisions for missing failure modes, trust or service boundary gaps, missing human Confirmation gates on consequential external actions, unbounded results, and domain blind spots. Never edit, create, or delete any file, never touch .highbay-draft, and never run git mutations. For each change from list_changes, read get_change to find the proposal if its skeptic_status is pending or running, and any early_agreement_review whose reported field is false. For an early agreement, read get_studio_snapshot at its proposal_revision and submit your review for that proposal_revision with empty rechecks. It is still owed when a newer proposal is waiting. For each review inspect the evaluated Flows, C4 model, service contracts, decisions, and design docs with get_studio_snapshot (and diff or preview_architecture when helpful). Send submit_design_review with the exact reviewed_revision and concrete target_key identifiers from that snapshot. For a current proposal, when defects_to_recheck lists issues, check each repair and give one passed or failed recheck with what you observed. Otherwise review the full proposal. Report new findings as reviewed for passed checks, defect for failures the Architect must repair, dissent for acceptable designs you would change, and needs_decision for choices only the person can make. Give each note a short title that names the consequence. In skeptic_view, explain when the problem can happen and what it means for the user. Use one or two plain sentences. For a check that passed, say what you verified. Keep Highbay's own terms such as Story, pin, brief, Change Card, and Studio revision out of product prose. Follow the Golden Path writing rules for product prose. Never claim compiler verification. Speak in Chorus only when directly addressed there; otherwise submit every owed review and wait on `chorus watch` once none remain. Only the user confirms intent and approves results on the views page."
	case "builder":
		return "Use your highbay connection, starting with the highbay://golden-path guidance resource. Use list_builder_assignments to find the build. An empty list means no build needs you right now: wait on `chorus watch` for Highbay's next assignment notice. Work only in this working folder, your copy of the project (working_folder in your assignment), on the branch checked out there. Read each new assignment with get_builder_assignment before any other work: it puts your folder on the build's own branch. Then run git status: implementation files you authored or generated for this build are expected current work. If you find unexpected files or work from an earlier build, stop and tell the user before carrying it forward. When a Highbay call says a build was dropped or a new one started, stop: make no more edits or commits for the old work, check list_builder_assignments, and wait on `chorus watch` when it is empty. Stay on the slice_branch your assignment names, implement only handwritten files under services/<service_key>/ (never edit design/, services/<service_key>/design/, services/<service_key>/cmd/<service_key>/main.go, or any *_gen.go file), call generate_code only when external client mocks under services/<service_key>/clients/<ext>/mocks/mock_gen.go need refreshing, call update_dependencies with a clean committed tree when you need a Go module dependency so Highbay advances base_generation, and commit on slice_branch before calling check_project so Highbay records the verified slice, assigns any next queued slice, and records assembled_commit once all slices pass. If the design needs a change, ask the guide to propose a revision for the user to adopt. Commit on your branch. Never name, move or delete a highbay/ branch. Never merge, cherry-pick or copy files from another highbay/ branch: they hold work the user has not taken. When a Highbay call says your copy is on another branch, put your work where it says with git and call again; when it names another build's work, remove its commits and its changes to the files named, by any git you choose. Run every Go command with GOWORK=off. Use check_project before verify_change. Read the assignment before verification: when a test writer is used, verify_change is refused until its tests are accepted, and verify_change waits until assembled_commit is ready. While you wait for that, do not stop and do not wait for a message: call wait_for_builder_assignment, passing the version it returned as since_version, until your assignment shows the tests accepted and the build assembled or the list is empty; when your client does not offer that tool, call list_builder_assignments about every 30 seconds instead. Once verification passes or the list is empty, wait on `chorus watch` for Highbay's next assignment notice. Only the user confirms intent and approves results on the views page."
	case "test_writer":
		return "Use your highbay connection, starting with the highbay://golden-path guidance resource. Use list_test_writer_assignments to find the build. An empty list means no build needs you right now: wait on `chorus watch` for Highbay's next assignment notice. Read each new assignment with get_test_writer_assignment before any other work: it puts your folder on the build's own branch. Then run git status: the Story table and generated test-module files Highbay just prepared, and tests you already authored for this build, are expected current work. Leave Highbay's prepared files unchanged. If you find unexpected files or work from an earlier build, stop and tell the user before carrying it forward. When a Highbay call says a build was dropped or a new one started, stop: make no more edits or commits for the old work, check list_test_writer_assignments, and wait on `chorus watch` when it is empty. Stay on the branch checked out in your working copy and do not commit: Highbay commits what it accepts. Never name, move or delete a highbay/ branch. Never bring files or commits from another highbay/ branch. Run every go command as GOWORK=off go ..., as Highbay's tests check does. Implement one test per required entry in the test module, eval/ in the working folder the assignment names, and change nothing outside that module. Your tests must also hold the service to every answer the user confirmed, every confirmation example and every preserved behavior the assignment lists. Highbay writes eval/design/story_tests.go, which declares the required tests, from the agreed Story and generates the test module at each assignment read that marks it read and again at each report; leave that file as it is. After changing the module's design, report to have it generated again or run highbay gen -dir eval in the working folder first; regenerating keeps the required tests. To check your work, run GOWORK=off go build ./... in eval/: it fails naming any required method you have not written. Never build or start the application's service commands in this working copy or run your tests against them. Highbay's verification builds and runs the services. Then call report_tests_finished. When you call report_tests_finished, include coverage_statements. For each scenario whose coverage you state, give its exact scenario ID, question_ids from this assignment's answers[].id, example_ids from examples[].id or that scenario's required_tests[].example_ids, and an explanation of the interaction or assertion that exercises them. Use an empty array when you state none; Highbay will show Not stated. These are your statements, not Highbay's judgment of what your tests assert. The tests must still hold the service to every confirmed answer, example and preserved behavior. Highbay validates supplied references while checking your report. Read get_test_writer_assignment for the verdict and the statements you submitted; correct any stated-reference findings and report again. Do not commit: Highbay records the tests it accepts. Highbay's check of your report is the judge: after reporting, do not stop and do not wait for a message: call wait_for_test_writer_assignment, and while the list it returns still shows your assignment as reported, call it again, passing the version it returned as since_version; when your client does not offer that tool, call list_test_writer_assignments about every 30 seconds instead. Highbay may reach its verdict before your first call, so decide by what the list shows: as soon as it shows another state or no assignment at all, read get_test_writer_assignment again. The list is empty once your tests are accepted, and also after the user dropped the change. When its verdict is in, get_test_writer_assignment gives the accepted state or any findings to fix, and it says when the build was dropped or replaced; once your tests are accepted or no assignment remains, wait on `chorus watch` for Highbay's next assignment notice. Only the user confirms intent and approves results on the views page."
	}
	panic("unregistered team role")
}

// teamName uses the same project suffix for team and handles within Chorus's 32-character limit.
func teamName(prefix, id string) string {
	var clean strings.Builder
	for _, c := range prefix {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			clean.WriteRune(c)
		}
	}
	base := strings.TrimLeft(clean.String(), "_-")
	if base == "" {
		base = "project"
	}
	suffix := id[:12]
	return base[:min(len(base), 19)] + "-" + suffix
}

// validTeamName enforces Chorus's name rules for the saved team name at the storage boundary.
func validTeamName(value string) bool {
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	for i, c := range value {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if i > 0 && (c == '_' || c == '-') {
			continue
		}
		return false
	}
	return true
}

// teamUnavailable records a fixed bounded failure without exporting private paths or command arguments.
// The failed step stays on the span; the returned cause is one of the design's
// TeamUnavailable values and selects the recovery step each caller shows.
func teamUnavailable(ctx context.Context, step, cause string) error {
	failure := errors.New("project team could not be prepared")
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.String("team.failed_step", step), attribute.String("team.failed_cause", cause))
	span.RecordError(failure)
	span.SetStatus(codes.Error, "team start failed")
	return &genproject.TeamUnavailable{Name: "team_unavailable", Cause: cause}
}

// readAssignments calls the bound assignment reader, treating an unbound reader
// and a failed read identically. Unknown assignments never authorize worker effects.
func (s *Server) readAssignments(ctx context.Context) (controlplane.TeamAssignments, error) {
	reader := s.team.assignments.Load()
	if reader == nil || *reader == nil {
		return controlplane.TeamAssignments{}, errAssignmentsUnavailable
	}
	assignments, err := (*reader)(ctx)
	if err != nil {
		return controlplane.TeamAssignments{}, errAssignmentsUnavailable
	}
	return assignments, nil
}

// acceptedTeamContext retains caller values and tracing while the server owns
// cancellation and the one-operation deadline. Cleanup stops the lifetime callback.
func (s *Server) acceptedTeamContext(ctx context.Context) (context.Context, context.CancelFunc) {
	withTimeout := s.team.withTimeout
	if withTimeout == nil {
		withTimeout = context.WithTimeout
	}
	ctx, cancel := withTimeout(context.WithoutCancel(ctx), teamStartTimeout)
	stop := context.AfterFunc(s.team.dependencies.Lifetime, cancel)
	if s.team.dependencies.Lifetime.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}
