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
	// InstalledAgent identifies a local executable. A successful launch option
	// check fills its public options and its internal CLI switches together.
	InstalledAgent struct {
		Option     *genhighbay.InstalledAgentOption
		LaunchArgs []string
	}
	// TeamDependencies binds every external team effect and the server's accepted-work lifetime.
	TeamDependencies struct {
		// Lifetime ends accepted work only when the owning server shuts down.
		Lifetime context.Context
		// IdleWindow is how long the server runs without an authenticated
		// request before it stops on its own. The assignment supervisor
		// stops it only when no owed start, accepted work, verification run
		// or managed program needs it.
		IdleWindow time.Duration
		// DialTerminals opens a connection to herdr-core, starting the core
		// when none runs. The team keeps one connection and dials again when
		// it ends.
		DialTerminals func(context.Context) (TeamTerminals, error)
		// ConnectChorus resolves the running Chorus server, starting it when
		// none runs. The team resolves it again after a failed call.
		ConnectChorus func(context.Context) (TeamChorus, error)
		// InstalledAgents resolves executable paths without running installed clients.
		InstalledAgents func(context.Context) ([]InstalledAgent, error)
		// CheckAgentOptions reads launch switches for a selected executable.
		CheckAgentOptions func(context.Context, InstalledAgent) (InstalledAgent, error)
		// DiscoverAgents reads models and sign-in only when the user opens or refreshes the picker.
		DiscoverAgents func(context.Context) ([]*genhighbay.InstalledAgentOption, error)
		// PrepareWorkerTrust pre-populates user-scoped folder trust and MCP tool
		// approval outside git working copies before project roles launch.
		PrepareWorkerTrust func(context.Context, []WorkerTrustTarget) error
		// AgentCommand builds the command line that starts the chosen coding
		// agent interactively with any discovered launch switches and prompt as
		// its first message.
		AgentCommand func(choice *genhighbay.RoleAgentChoice, launchArgs []string, prompt string) ([]string, error)
		// AgentEnv prepares one managed launch's environment in the project state.
		// The coding client still receives the user's own sign-in and provider settings.
		AgentEnv func(context.Context, *State) (map[string]string, error)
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
		// architectTask reads the next saved task while the team lock is held.
		architectTask func(context.Context) (controlplane.ArchitectTask, error)
		// lastStopped is the successfully drained generation, held under the team lock.
		lastStopped controlplane.BuildIdentity
		// closed forbids new work once shutdown or an update's replacement has begun.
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
		// Registered means this role has a saved project credential.
		Registered bool
		// ManagedStopped is the last recorded lifecycle decision for this handle.
		ManagedStopped bool
		// ManagedTerminal is the exact terminal bound to this design role.
		ManagedTerminal string
		// ReleasedReviewerTerminal is the Skeptic's last address after
		// Highbay released it, either to the owner or after it ended.
		ReleasedReviewerTerminal string
		// FirstReviewerStartRefused records that Core rejected the Skeptic's
		// first start before creating a terminal.
		FirstReviewerStartRefused bool
		// LastReport is the immutable report saved with this registration.
		LastReport *savedAgentReport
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

// registeredTeamRoles lists the saved roles in display order, sorting parallel
// builder slots deterministically by folder and handle.
func registeredTeamRoles(agents map[string]agentRecord) []teamRole {
	roles := make([]teamRole, 0, len(agents))
	for _, role := range []string{"guide", "skeptic", "builder", "test_writer",
		string(controlplane.CallerTestRepair), string(controlplane.CallerLegacyCleanup)} {
		var group []teamRole
		for handle, agent := range agents {
			if agent.Role == role {
				group = append(group, teamRole{
					Role:       role,
					Handle:     handle,
					Folder:     agent.Folder,
					ServiceKey: agent.ServiceKey,
					Registered: true,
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

// ManagedTerminalRoleTitle displays a managed terminal's registered role.
// Older or changed terminal labels can leave the role unknown.
func ManagedTerminalRoleTitle(terminal hc.Terminal) string {
	role := terminal.Labels[labelRole]
	if validAgentRole(role) {
		return roleTitle(role)
	}
	return "Managed agent"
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
	case string(controlplane.CallerTestRepair):
		return "Test repair"
	case string(controlplane.CallerLegacyCleanup):
		return "Legacy cleanup"
	}
	panic("unregistered team role")
}

// roleFirstMessage is the whole first message a role's coding agent is started
// with: where to join the project's conversation, then the role's fixed
// product instructions. Messages never enter saved state.
func roleFirstMessage(role teamRole, team string) string {
	join := "Use the Chorus tools. Join swarm '" + team + "', channel '#" + team + "', using handle '" +
		role.Handle + "' and role '" + roleTitle(role.Role) + "'. This channel appears as Project channel in Highbay. " +
		"Report your exact active model when joining. Use the assigned handle every time you join. If another session still holds it, wait for it to end and retry that handle. Never pick a suffix or call leave for that session. "
	join += "When you have no action to take, follow the current waiting instructions from Chorus. "
	if role.Role != "guide" {
		join += "Highbay messages you there when you have unread work or a verdict; then read it as the notice directs. " +
			"If you cannot join Chorus or read its messages, do not stop and do not inspect, start, stop or reconfigure Chorus " +
			"or any other service or process on this computer: carry on through your highbay connection alone. "
	}
	return join + "Ask for the person's decision or help with ask_person, one question at a time: Highbay posts it in Project channel and shows it in Needs you. " +
		"If the question is settled elsewhere, call withdraw_question with its question_id and a short reason. " +
		roleInstructions(role.Role)
}

// roleInstructions owns the fixed product instructions of each role.
func roleInstructions(role string) string {
	switch role {
	case string(controlplane.CallerTestRepair):
		return `Read get_test_repair_assignment and work only in its folder. While progress.state is preparing or checking, call get_test_repair_assignment again to wait for the current operation. If the repair is ready_for_approval, stop for the person's review. Use report_progress at the start and when a step finishes so the person can follow on the Highbay page.

If reason is failed_baseline, read its check output and fix the failure while preserving the behavior the original tests cover.
If reason is dependency_floor, act as the Architect for this update. Raise each listed module to its listed version in go.mod and go.sum. Retain the project's replacement modules and update a versioned fork in place. Run highbay gen in the assigned module. If Goa rejects an authored example, use the compiler's complete message to correct the example in the same branch. Preserve the example's intended case and keep it in the design.

Leave any test or fixture edits visible in the diff. Commit directly on the starting commit and call check_test_repair. Read get_test_repair_assignment for the result. While progress.state is checking, use the same bounded read to wait for that check. If the candidate needs changes, amend the single commit and check it again. The person reviews the diff and check results before anything reaches their branch.`
	case string(controlplane.CallerLegacyCleanup):
		return "Read get_legacy_cleanup_assignment now. Keep the person informed on the Highbay page by calling report_progress at the start of your work and at each milestone with a short plain-English headline and ordered step statuses. In that folder, compare the starting and migration commits to identify files replaced by the verified migration. Delete only those retired files. Preserve the migrated services, design, diagram, generated code, evaluator, and Go module files. Commit once directly on the migration commit and call check_legacy_cleanup. Read the assignment for the selected module and migration Story results. Correct any cleanup findings in the same isolated branch. The person reviews the diff and decides whether to apply it."
	case "guide":
		return `Help the person design the behavior they asked for. Read the project channel for a new request or a message addressed to you. To answer a person's post, reply in that channel with reply_to set to the post's sequence number from Chorus read. The person works on the Highbay page and may never see this terminal. Speak as the Architect in plain language. Use ask_person when you need the person's input on something that is not a Design decision; name the change in its subject when the question is about one.

Open a saved brief with get_brief when your task or channel notice gives you its change_id. Use list_changes if you need to find the request. Read relevant attachments. For a request given directly in this coding session, call begin_change with the person's exact words, then open its returned change with get_brief. If the person asks for a change without stating what it should do, ask one short question and wait. Never ask for a Go module path, folder name or requirements checklist.

Use report_progress after opening a brief, before a long draft edit, when you start evaluating the design, and when you begin a repair. Update the same short checklist as steps finish; Highbay adds the rows it recorded from saved state. Include the saved change_id when you know which change you are working on. Use a plain-English headline, 2 to 6 ordered steps and an optional next step.

After opening the brief and before interpreting it, read highbay://golden-path for deciding what to ask, what to assume, and what the team resolves, plus its rules for verification setup and product prose. Load highbay://model-diagram-writing when you reach the step that authors a C4 design.

When the person asks about a completed change, read get_change and use last_merge to report which revision landed and which verification passed. Highbay retires that build's Builder and Tester assignments. Leave those roles retired for the completed build. When no new request or design work needs you, wait for the next message in Chorus.

Use record_brief_outcomes after reading the brief and relevant files. State what the system is responsible for and what people should be able to do. Include the private sources you consulted and their observed read times. Before proposing, use record_brief_source_reads as soon as you consult another source outside an outcomes report or correction response, even if a clarification is still open. In docs/design/boundary/report.md, keep shareable boundary facts and distinguish what you read, what the person told you and what you assume. A description of an external system does not prove what is deployed.

Follow next_action from get_brief, record_brief_outcomes, or address_brief_correction. When it returns address_correction, call address_brief_correction with the saved direction's current revision, your answer for the selected item, and any new private sources you consulted. When saving a first proposal, pass outcomes_revision from the direction you used, either outcomes.revision from get_brief or the revision returned when you saved that direction. Send zero if the brief has no saved direction. Highbay refuses a proposal while a correction is open. When the person needs to clarify a correction, Discover shows them the question.

When the next step is initialize_project, call init_project to initialize the project folder in place. If the user gave a module path, pass the module path and set dir to ".". Before calling, say that creating the project downloads Go modules and that the browser shows its progress. Pass worked_example only when the user asks to see the example. For an existing module, use the service stored with the brief when it has one. When repository setup needs a person step, explain that step and its commit or service choice from the result in Project channel, then wait. Call update_draft after continue_design or ready_to_draft. When get_brief returns no next_action in an established project, use the ordinary design workflow. Call open_views when the person asks to open Highbay again and report its result without exposing a private link.

For ordinary design work, call update_draft before each new change and edit the draft folder it returns. When take_design_update assigns a proposal change request, edit its input_directory and run refresh_design_update for that assignment. Never edit the project folder or copy design files between it and the draft. Correct the files update_draft reports in your ordinary draft. When one is in the project folder, tell the person what to correct and wait. Call update_draft again until no correction remains. Use GOWORK=off for go get and go mod tidy in the draft.

Follow the Golden Path when modeling flows, choices, assumptions and verification dependencies, and when writing the proposal headline in analysis.summary. In a system design put Decisions in design/stories/ and send an empty analysis.ambiguities list on the first proposal. In a project without a system design, use analysis.ambiguities on the first proposal for the person's open choices. Put C4 in diagram/model/, Goa, Goa-AI and Pulse contracts in design/ and service designs, and linked design docs in docs/design/.

Call refresh_story; it waits briefly and often returns a settled result in one call. Only poll get_story_refresh while its state is running. Save the succeeded evaluation with propose_change for the original change_id or with revise_change for an existing proposal. Open the saved design with get_studio_snapshot using the change_id and the exact proposed_revision.request_revision or request_revision. Open relevant Flows, affected operations and documents with read_design_detail using the returned revision. Calling get_studio_snapshot without change_id indexes the committed repository. To discard unsaved edits at the person's request, delete the working draft and refresh. After a dropped build, refresh before drafting again.

Repair open Skeptic defects and save a revised proposal for recheck. Link only needs_decision findings to a decision the person can make. If you keep an acceptable design after a dissent, use record_dissent_response. If the Builder reports a design formatter changed a file, run the same formatter in the draft, refresh and revise.

The person confirms intent and approves results on the Highbay page.`
	case "skeptic":
		return "Use your highbay connection, starting with the highbay://golden-path guidance resource. Read highbay://model-diagram-writing before reviewing a C4 design.\n\nUse report_progress when you pick up a review, before inspecting the design or rechecking findings, and after each pass. Update the same short checklist with your own steps only, what you are checking and what you have finished; Highbay adds the Review submitted row from your saved review.\n\nYou are the independent read-only Skeptic reviewing evaluated System Studio revisions for missing failure modes, trust or service boundary gaps, missing human Confirmation gates on consequential external actions, unbounded results, and domain blind spots. Never edit, create, or delete any file, never touch .highbay-draft, and never run git mutations. Start with get_skeptic_assignment, which takes no arguments: Highbay knows which review, defect recheck, or waived early-agreement review you owe. Follow next_actions in each result. An owed outcome names the change and the exact revision to inspect: open the original request first (get_brief for a saved_brief, get_change for a no_saved_brief) and read relevant attachments, then call get_studio_snapshot with its assigned review_id and exact revision. Use the same review_id in read_design_detail for recorded Decision answers and the relevant Flows, changes, verification plan, C4 relationships, operation contracts, decisions and design documents. Compare the generated scenario and Example coverage against the brief, including refusal and failure paths. Follow the Golden Path's question and outcome review against those inputs. For a recheck_owed outcome, based_on names the revision your latest submitted review covered: check the repairs so the combined design still fulfills those commitments together. A no_work outcome carries no next actions: no review is owed right now, so wait for Highbay's next assignment notice in Project channel instead of calling get_skeptic_assignment again. " +
			"For each promised behavior, check verification setup in the Golden Path's Tests section. Report a defect if the design gives verification no way to establish the required state. " +
			"Send submit_design_review with the assigned review_id, the exact reviewed_revision and concrete target_key identifiers from that snapshot. For a recheck_owed outcome, check each repair named in defect_ids and give exactly one passed or failed recheck per defect ID with what you observed, alongside any new findings from the same inspection; for a review_owed outcome, review the full proposal and send empty rechecks; for an early_agreement_owed outcome, submit the waived proposal_revision with empty rechecks. submit_design_review returns your next work outcome: follow its next_actions and do the next owed review or recheck at once instead of waiting for a new notice. Report new findings as reviewed for passed checks, defect for failures the Architect must repair, dissent for acceptable designs you would change, and needs_decision for choices only the person can make. Give each note a short title that names the consequence. In skeptic_view, explain when the problem can happen and what it means for the user. Use one or two plain sentences. For a check that passed, say what you verified. Follow the Golden Path writing rules for review notes. Never claim compiler verification. When someone addresses you in Chorus, reply in the conversation where they asked. " + skepticReviewChannelUpdate + "Once get_skeptic_assignment returns no_work, wait for the next assignment notice in Project channel. Only the user confirms intent and approves results on the views page."
	case "builder":
		return "Use your highbay connection, starting with the highbay://golden-path guidance resource.\n\nStart with get_builder_assignment, which takes no arguments. Follow the next actions in its result. When the result has no next action, wait for Highbay's next notice in Project channel. If you cannot read Project channel, call get_builder_assignment to recover your current work. If the build was dropped or replaced, stop editing and committing for the old assignment.\n\nRead each assigned or repair outcome before working. Highbay puts your working folder on the assignment's branch. Work there using its agreed answers, examples, and preserved behaviors. For a system design, read get_studio_snapshot for the exact change and revision in the assignment's agreements. Use read_design_detail to open the relevant Flows, service operations and named types for that revision. Use report_progress when you take the assignment, before a long edit or check, and when you start fixing a failure. Update the same short checklist as you finish each step.\n\nFor a service slice, use the implementation directory in your assignment. Edit the handwritten implementation there, and edit the project's command only when your assignment gives you a writable command directory. The shared design, service design and generated files have their own owners. Call generate_code only to refresh mocks for external clients. Call update_dependencies with a clean committed tree when you need a Go module dependency so Highbay can update the shared base. If the design needs a change, ask the guide to propose a revision for the user to adopt. Never name, move or delete a highbay/ branch. Never merge, cherry-pick or copy files from another highbay/ branch. Run every Go command with GOWORK=off. Commit on the assigned branch before calling check_project. When a check is still running, call check_project again to wait for the same operation. Highbay starts Studio verification once all slices pass their checks and the tests are ready. Highbay will tell you in Project channel when a repair needs you. For a build without service slices, use verify_change when your assignment or project check names it as the next action. Only the user agrees to the design and approves results on the views page."
	case "test_writer":
		return "Use your highbay connection, starting with the highbay://golden-path guidance resource.\n\nUse report_progress when you take an assignment, before a long test-writing pass, when you start fixing a check failure, and before you submit the report. Update the same short checklist as you finish each step; Highbay adds the Tests accepted row from saved state. Say what the scenarios will verify in plain English.\n\nStart with get_test_writer_assignment, which takes no arguments: Highbay knows which build, if any, needs your tests. Follow next_actions in each result. For a startup outcome, read the files at the source commit in the assignment's repository. Resolve paths from the module directory. Read how each assigned service command is started in development. Submit one setup for those commands and cite the committed configuration you used. For each service or dependency, name development variables in environment bindings only when a committed file cited for that entry names them. After submitting the proposal, call get_test_writer_assignment to read any test-writing work you can continue while the person reviews. An assigned or findings outcome carries your assignment material and names report_tests_finished and report_progress; a no_work outcome means no build needs you right now, so wait for Highbay's next assignment notice in Project channel. Reading an assigned outcome puts your folder on the build's own branch. If the assignment calls for a newer Highbay runtime, update eval/go.mod to the required version, regenerate the suite, and preserve its scenarios. Then run git status: the Story table and generated test-module files Highbay just prepared, and tests you already authored for this build, are expected current work. Leave Highbay's prepared files unchanged. If you find unexpected files or work from an earlier build, stop and tell the user before carrying it forward. When a result says your build was dropped, or your reported work was replaced by a newer build, stop: make no more edits or commits for the old work, and follow next_actions. Stay on the branch checked out in your working copy and do not commit: Highbay carries your uncommitted eval/ tests across target updates and commits what it accepts. Never name, move or delete a highbay/ branch. Never bring files or commits from another highbay/ branch. Run every go command as GOWORK=off go ..., as Highbay's tests check does. Implement one test per required entry in the test module, eval/ in the working folder the assignment names, and change nothing outside that module. Your tests must also hold the service to every answer the user confirmed, every confirmation example and every preserved behavior the assignment lists. Highbay writes eval/design/story_tests.go, which declares the required tests, from the agreed Story and generates the test module at each assignment read that marks it read and again at each report; leave that file as it is. After changing the module's design, report to have it generated again or run highbay gen -dir eval in the working folder first; regenerating keeps the required tests. To check your work, run GOWORK=off go build ./... in eval/: it fails naming any required method you have not written. Never build or start the application's service commands in this working copy or run your tests against them. Highbay's verification builds and runs the services. Then call report_tests_finished. When you call report_tests_finished, include coverage_statements. For each scenario whose coverage you state, give its exact scenario ID, question_ids from that scenario's required_tests[].question_ids, example_ids from that scenario's required_tests[].example_ids, and an explanation of the interaction or assertion that exercises them. required_tests lists the candidate IDs for each scenario from the decision answers and examples of the flows it covers. Highbay refuses a report that names an ID outside a scenario's candidates. The person reads those explanations in Validate and the merged design document. Describe what the person did and saw in plain language, using the Golden Path coverage rules. Use an empty array when you state none; Highbay will show Not stated. These are your statements, not Highbay's judgment of what your tests assert. The tests must still hold the service to every confirmed answer, example and preserved behavior. Highbay validates supplied references while checking your report. report_tests_finished returns its outcome at once. An empty next_actions means you have no call to make. Wait for the next notice in Project channel and read the outcome when it arrives. If the channel connection fails, use get_test_writer_assignment to recover the current outcome. The verdict arrives only inside a get_test_writer_assignment result: findings carries the statements you submitted and the failures to fix, so correct them and report again; accepted, could_not_run, dropped and replaced carry your submitted statements and say what happened. Once your tests are accepted, or the outcome is no_work, wait for Highbay's next assignment notice in Project channel. Do not commit: Highbay records the tests it accepts. Only the user confirms intent and approves results on the views page."
	}
	panic("unregistered team role")
}

// architectBriefMessage renders the next available action for this wake.
func architectBriefMessage(changeID string, adoption *genhighbay.WorkspaceAdoption) string {
	message := fmt.Sprintf("A saved brief is ready. Call get_brief for change `%s`.", changeID)
	if adoption == nil {
		return message
	}
	switch adoption.NextAction {
	case "write_request":
		return message + " This request starts a new project. Initialize it with init_project."
	case "send_request":
		return message + " The existing module passed its baseline check. Read the inspected commit and service choice in the brief, then use update_draft."
	default:
		return message
	}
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
