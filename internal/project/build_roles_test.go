// This file proves build admission persists roles independently of window readiness.
package project

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// singleSliceFolders registers one builder for the shop service and admits
// a test writer when its working folder was supplied by the build.
func singleSliceFolders(builder, tester string) controlplane.SliceBuilders {
	return controlplane.SliceBuilders{
		Builders:         []controlplane.BuilderWorkerSlot{{Folder: builder, ServiceKey: "shop"}},
		TestWriterFolder: tester,
	}
}

// TestBuildRegistrationPersistsFoldersAndCredentials exercises admission, restart and authentication.
func TestBuildRegistrationPersistsFoldersAndCredentials(t *testing.T) {
	for _, storedEvaluator := range []bool{false, true} {
		t.Run(map[bool]string{false: "builder and test writer", true: "stored evaluator"}[storedEvaluator], func(t *testing.T) {
			state := testState(t)
			deps := fixtureTeamDependencies(state)
			server, err := NewServer(state, func() {}, deps)
			require.NoError(t, err)
			builder := filepath.Join(state.Record.Directory, "service")
			require.NoError(t, os.Mkdir(builder, 0o700))
			tests := t.TempDir()
			_, err = registerTestAgent(server, "custom-guide", "guide", state.Record.Directory)
			require.NoError(t, err)
			_, err = registerTestAgent(server, "custom-builder", "builder", state.Record.Directory)
			require.NoError(t, err)
			if !storedEvaluator {
				_, err = registerTestAgent(server, "custom-tests", "test_writer", state.Record.Directory)
				require.NoError(t, err)
			}
			credentials := map[string][]byte{}
			for handle := range state.Record.Agents {
				credentials[handle], err = os.ReadFile(state.AgentFile(handle))
				require.NoError(t, err)
			}
			folders := singleSliceFolders(builder, "")
			if !storedEvaluator {
				folders.TestWriterFolder = tests
			}
			for attempt := 0; attempt < 2; attempt++ {
				err := server.RegisterBuildRoles(t.Context(), folders)
				require.NoError(t, err)
				assert.Len(t, state.Record.Agents, len(credentials))
			}
			assert.Equal(t, agentRecord{Role: "guide", Folder: state.Record.Directory}, state.Record.Agents["custom-guide"])
			assert.Equal(t, agentRecord{Role: "builder", Folder: builder, ServiceKey: "shop"}, state.Record.Agents["custom-builder"])
			if !storedEvaluator {
				assert.Equal(t, agentRecord{Role: "test_writer", Folder: tests}, state.Record.Agents["custom-tests"])
			}
			for handle, original := range credentials {
				raw, err := os.ReadFile(state.AgentFile(handle))
				require.NoError(t, err)
				assert.Equal(t, original, raw)
				request := httptest.NewRequest(http.MethodGet, state.Origin()+"/mcp", nil)
				request.Header.Set("Authorization", "Bearer "+string(raw))
				principal, err := server.Authenticate(request)
				require.NoError(t, err)
				assert.Equal(t, controlplane.CallerKind(state.Record.Agents[handle].Role), principal.Kind)
			}
			loaded, err := Discover(filepath.Dir(state.Dir), builder)
			require.NoError(t, err)
			assert.Equal(t, state.Record, loaded.Record)

		})
	}
}

// TestBuildRegistrationNeverCallsHerdrCore proves the documented recovery
// step: registering a build's roles saves them even while herdr-core cannot
// be reached, so a later start of the agents finds the saved build.
func TestBuildRegistrationNeverCallsHerdrCore(t *testing.T) {
	state := testState(t)
	fakes, deps := fixtureTeam(t.Context())
	fakes.core.dialErr = errors.New("hc is not installed")
	server, err := NewServer(state, func() {}, deps)
	require.NoError(t, err)
	folders := singleSliceFolders(state.Record.Directory, t.TempDir())
	for range 2 {
		require.NoError(t, server.RegisterBuildRoles(t.Context(), folders))
	}
	loaded, err := Discover(filepath.Dir(state.Dir), state.Record.Directory)
	require.NoError(t, err)
	require.Len(t, loaded.Record.Agents, 2)
	assert.Equal(t, folders.Builders[0].Folder, loaded.Record.Agents[teamName("builder", state.Record.ID)].Folder)
	assert.Equal(t, folders.TestWriterFolder, loaded.Record.Agents[teamName("test_writer", state.Record.ID)].Folder)
	assert.Zero(t, fakes.core.dials, "registration must never dial herdr-core")
}

// TestAddTesterKeepsBuilderRegistration exercises the current-target check
// and verifies repeated Tester registration leaves the Builder untouched.
func TestAddTesterKeepsBuilderRegistration(t *testing.T) {
	state := testState(t)
	fakes, deps := fixtureTeam(t.Context())
	server, err := NewServer(state, func() {}, deps)
	require.NoError(t, err)
	require.NoError(t, server.RegisterBuildRoles(t.Context(), singleSliceFolders(state.Record.Directory, "")))
	builder := teamName("builder", state.Record.ID)
	before := state.Record.Agents[builder]
	credential, err := os.ReadFile(state.AgentFile(builder))
	require.NoError(t, err)

	current := &genhighbay.BuildTarget{ID: "current-target"}
	server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
		return controlplane.TeamAssignments{Target: current}, nil
	})
	supplied := controlplane.TestWriterForTarget{TargetID: "earlier-target", TestWriterFolder: t.TempDir()}
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, server.RegisterBuildRoles(t.Context(), supplied), &changed)
	assert.Equal(t, current.ID, changed.Target.ID)
	assert.Len(t, state.Record.Agents, 1)

	supplied.TargetID = current.ID
	for range 2 {
		require.NoError(t, server.RegisterBuildRoles(t.Context(), supplied))
	}
	after, err := os.ReadFile(state.AgentFile(builder))
	require.NoError(t, err)
	assert.Equal(t, before, state.Record.Agents[builder])
	assert.Equal(t, credential, after)
	assert.Equal(t, supplied.TestWriterFolder, state.Record.Agents[teamName("test_writer", state.Record.ID)].Folder)
	assert.Len(t, state.Record.Agents, 2)
	assert.Zero(t, fakes.core.dials)
}

// TestBuildRegistrationRejectsInvalidConstructedFolders checks all inputs before registry or host effects.
func TestBuildRegistrationRejectsInvalidConstructedFolders(t *testing.T) {
	state := testState(t)
	deps := fixtureTeamDependencies(state)
	server, err := NewServer(state, func() {}, deps)
	require.NoError(t, err)
	for _, folders := range []controlplane.BuildFolders{
		nil,
		controlplane.SliceBuilders{},
		singleSliceFolders("relative", ""),
		singleSliceFolders(state.Record.Directory, "relative"),
	} {
		err := server.RegisterBuildRoles(t.Context(), folders)
		assert.Error(t, err)
		assert.Empty(t, state.Record.Agents)
	}
}

// TestBuildRegistrationCompletesAfterPhaseCancellation keeps a saved build recoverable.
func TestBuildRegistrationCompletesAfterPhaseCancellation(t *testing.T) {
	state := testState(t)
	deps := fixtureTeamDependencies(state)
	server, err := NewServer(state, func() {}, deps)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, server.RegisterBuildRoles(ctx, singleSliceFolders(state.Record.Directory, t.TempDir())))
	assert.Len(t, state.Record.Agents, 2)
}

// TestBuilderOnlyRevokesTestWriter keeps the exact roles selected by stored verification settings.
func TestBuilderOnlyRevokesTestWriter(t *testing.T) {
	state := testState(t)
	deps := fixtureTeamDependencies(state)
	server, err := NewServer(state, func() {}, deps)
	require.NoError(t, err)
	require.NoError(t, server.RegisterBuildRoles(t.Context(), singleSliceFolders(state.Record.Directory, t.TempDir())))

	writer := teamName("test_writer", state.Record.ID)
	credential, err := os.ReadFile(state.AgentFile(writer))
	require.NoError(t, err)
	preserved := map[string][]byte{}
	for handle, agent := range state.Record.Agents {
		if agent.Role != "test_writer" {
			preserved[handle], err = os.ReadFile(state.AgentFile(handle))
			require.NoError(t, err)
		}
	}
	require.NoError(t, server.RegisterBuildRoles(t.Context(), singleSliceFolders(state.Record.Directory, "")))
	_, err = os.Stat(state.AgentFile(writer))
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.NotContains(t, state.Record.Agents, writer)
	request := httptest.NewRequest(http.MethodGet, state.Origin()+"/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+string(credential))
	_, err = server.Authenticate(request)
	assert.Error(t, err)
	for handle, original := range preserved {
		raw, err := os.ReadFile(state.AgentFile(handle))
		require.NoError(t, err)
		assert.Equal(t, original, raw)
	}
	loaded, err := Discover(filepath.Dir(state.Dir), state.Record.Directory)
	require.NoError(t, err)
	assert.Equal(t, state.Record, loaded.Record)

	// Returning to Highbay's tests admits a fresh credential; revocation stays final.
	require.NoError(t, server.RegisterBuildRoles(t.Context(), singleSliceFolders(state.Record.Directory, t.TempDir())))
	freshCredential, err := os.ReadFile(state.AgentFile(writer))
	require.NoError(t, err)
	assert.NotEqual(t, credential, freshCredential)
	_, err = server.Authenticate(request)
	assert.Error(t, err)
	request.Header.Set("Authorization", "Bearer "+string(freshCredential))
	principal, err := server.Authenticate(request)
	require.NoError(t, err)
	assert.Equal(t, controlplane.CallerTestWriter, principal.Kind)

}

// TestTeamOperationsSerialize shares one registry among every entry.
func TestTeamOperationsSerialize(t *testing.T) {
	state := testState(t)
	deps := fixtureTeamDependencies(state)
	server, err := NewServer(state, func() {}, deps)
	require.NoError(t, err)
	var workers sync.WaitGroup
	for range 6 {
		workers.Go(func() {
			err := server.RegisterBuildRoles(t.Context(), singleSliceFolders(state.Record.Directory, ""))
			assert.NoError(t, err)
		})
		workers.Go(func() {
			_, err := server.AttachGuide(teamContext(state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
			assert.NoError(t, err)
		})
		workers.Go(func() {
			_, err := server.ReadTeam(t.Context())
			assert.NoError(t, err)
		})
	}
	workers.Wait()
	assert.Len(t, state.Record.Agents, 2)
}

// TestStrictAgentRecord rejects the former string shape and invalid structured records.
func TestStrictAgentRecord(t *testing.T) {
	for _, agent := range []string{`"builder"`, `{"role":"builder"}`, `{"role":"manager","folder":"/work"}`, `{"role":"builder","folder":"relative"}`, `{"role":"builder","folder":"/work\u0000bad"}`} {
		t.Run(agent, func(t *testing.T) {
			state := testState(t)
			raw, err := json.Marshal(state.Record)
			require.NoError(t, err)
			var object map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &object))
			object["agents"] = json.RawMessage(`{"builder":` + agent + `}`)
			raw, err = json.Marshal(object)
			require.NoError(t, err)
			require.NoError(t, writePrivate(filepath.Join(state.Dir, "project.json"), raw))
			_, err = Discover(filepath.Dir(state.Dir), state.Record.Directory)
			assert.Error(t, err)
		})
	}
}

// TestProjectRecordIgnoresRemovedAgentField proves an agent entry carrying
// a field a later build removed (first_message) still discovers its
// project: project.json is written only by the project server into its
// private state folder. Restoring DisallowUnknownFields in readJSON makes
// this fail.
func TestProjectRecordIgnoresRemovedAgentField(t *testing.T) {
	state := testState(t)
	raw, err := json.Marshal(state.Record)
	require.NoError(t, err)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &object))
	object["agents"] = json.RawMessage(`{"builder":{"role":"builder","folder":"/work","first_message":"stale"}}`)
	raw, err = json.Marshal(object)
	require.NoError(t, err)
	require.NoError(t, writePrivate(filepath.Join(state.Dir, "project.json"), raw))
	record, err := Discover(filepath.Dir(state.Dir), state.Record.Directory)
	require.NoError(t, err)
	assert.Equal(t, state.Record.ID, record.Record.ID)
	agent, ok := record.Record.Agents["builder"]
	require.True(t, ok)
	assert.Equal(t, "/work", agent.Folder)
}

// TestFirstMessagesNameOnlyAllowedOperations checks each named operation against the invocation policy.
// File paths such as eval/design/story_tests.go name files, not operations.
func TestFirstMessagesNameOnlyAllowedOperations(t *testing.T) {
	names := regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b`)
	files := regexp.MustCompile(`\S+\.go\b`)
	for _, role := range []string{"guide", "skeptic", "builder", "test_writer"} {
		message := roleInstructions(role)
		// Every role's first message tells it to ask the person with
		// ask_person and to withdraw a settled question with
		// withdraw_question; no launch text may use the deleted
		// convention of starting a paragraph with @You to reach Needs you.
		first := roleFirstMessage(teamRole{Role: role, Handle: role}, "highbay")
		assert.Contains(t, first, "ask_person", "%s first message must name ask_person", role)
		assert.Contains(t, first, "withdraw_question", "%s first message must name withdraw_question", role)
		assert.NotContains(t, first, "starting with @You", "%s first message must not use the @You paragraph convention", role)
		assert.True(t, controlplane.OperationAllowed(controlplane.CallerKind(role), "golden_path"))
		for _, operation := range names.FindAllString(files.ReplaceAllString(message, ""), -1) {
			// Argument names, result fields, and variants describe data. The
			// remaining snake-case words must name operations this role can call.
			if role == "guide" && (operation == "draft_option" || operation == "draft_answers" ||
				operation == "pending_answers" || operation == "worked_example" ||
				operation == "change_id" || operation == "outcomes_revision" ||
				operation == "proposed_revision" || operation == "request_revision" ||
				operation == "previous_revision" ||
				operation == "needs_decision" || operation == "last_merge" ||
				operation == "reply_to" || operation == "input_directory" ||
				operation == "next_action" ||
				operation == string(genhighbay.BriefNextActionKindAddressCorrection) ||
				operation == string(genhighbay.BriefNextActionKindInitializeProject) ||
				operation == string(genhighbay.BriefNextActionKindWaitForChecks) ||
				operation == string(genhighbay.BriefNextActionKindContinueDesign) ||
				operation == string(genhighbay.BriefNextActionKindReadyToDraft)) {
				continue
			}
			if role == "skeptic" && (operation == "review_id" || operation == "reviewed_revision" ||
				operation == "skeptic_status" || operation == "target_key" ||
				operation == "skeptic_view" || operation == "needs_decision" ||
				operation == "defects_to_recheck" || operation == "early_agreement_review" ||
				operation == "proposal_revision" || operation == "next_actions" ||
				operation == "saved_brief" || operation == "no_saved_brief" ||
				operation == "based_on" || operation == "defect_ids" ||
				operation == "review_owed" || operation == "recheck_owed" ||
				operation == "early_agreement_owed" || operation == "no_work") {
				continue
			}
			if role == "builder" && (operation == "working_folder" || operation == "since_version" ||
				operation == "service_key" || operation == "slice_branch" || operation == "base_generation" || operation == "assembled_commit") {
				continue
			}
			if role == "test_writer" && (operation == "coverage_statements" || operation == "question_ids" ||
				operation == "example_ids" || operation == "required_tests" || operation == "since_version" ||
				operation == "next_actions" || operation == "could_not_run" || operation == "no_work") {
				continue
			}
			assert.Contains(t, genhighbay.MethodNames, operation)
			assert.True(t, controlplane.OperationAllowed(controlplane.CallerKind(role), operation), "%s may not call %s", role, operation)
		}
	}
}

// TestProjectRecordRejectsTrailingData preserves the single strict stored-document contract.
func TestProjectRecordRejectsTrailingData(t *testing.T) {
	state := testState(t)
	raw, err := json.Marshal(state.Record)
	require.NoError(t, err)
	raw = append(raw, []byte("\n{}")...)
	require.NoError(t, writePrivate(filepath.Join(state.Dir, "project.json"), raw))
	_, err = Discover(filepath.Dir(state.Dir), state.Record.Directory)
	assert.ErrorContains(t, err, "trailing project state")
}

// TestTheTestWriterMayRegenerateItsTestModule checks the test writer's first
// message: Highbay writes the Story table and the test writer leaves it as it
// is, reporting or regenerating after a design change, because regenerating
// keeps the required tests. No role is told that regenerating drops a test.
func TestTheTestWriterMayRegenerateItsTestModule(t *testing.T) {
	message := roleInstructions("test_writer")
	for _, sentence := range []string{
		"Highbay writes eval/design/story_tests.go, which declares the required tests, from the agreed Story",
		"leave that file as it is",
		"report to have it generated again or run highbay gen -dir eval in the working folder first",
		"regenerating keeps the required tests",
	} {
		assert.Contains(t, message, sentence)
	}
	for _, role := range []string{"guide", "skeptic", "builder", "test_writer"} {
		message := roleInstructions(role)
		assert.NotContains(t, message, "regenerating drops", role)
		assert.NotContains(t, message, "never regenerate", role)
	}
}

// TestFirstMessagesKeepTheRolesInTheirOwnedFolders checks the role boundaries
// alongside the operation-policy check, including stop and branch invariants.
func TestFirstMessagesKeepTheRolesInTheirOwnedFolders(t *testing.T) {
	for _, tc := range []struct {
		role     string
		required []string
	}{
		{"guide", []string{
			"After opening the brief and before interpreting it, read highbay://golden-path",
			"Load highbay://model-diagram-writing when you reach the step that authors a C4 design.",
			"call begin_change with the person's exact words, then open its returned change with get_brief",
			"call init_project to initialize the project folder in place. If the user gave a module path, pass the module path and set dir to \".\".",
			"For ordinary design work, call update_draft before each new change and edit the draft folder it returns.",
			"Edit that folder and call refresh_drawing_review with the drawing review's change ID.",
			"When take_design_update directs you to run refresh_design_update, edit the assignment's input directory and run that tool on the assignment.",
			"reply in that channel with reply_to set to the post's sequence number from Chorus read",
			"Never edit the project folder or copy design files between it and the draft",
			"When one is in the project folder, tell the person what to correct and wait",
			"In a system design put Decisions in design/stories/ and send an empty analysis.ambiguities list on the first proposal.",
			"Open the saved design with get_studio_snapshot using the change_id and the exact proposed_revision.request_revision or request_revision.",
		}},
		{"skeptic", []string{
			"You are the independent read-only Skeptic reviewing evaluated System Studio revisions",
			"Read highbay://model-diagram-writing before reviewing a C4 design.",
			"Never edit, create, or delete any file, never touch .highbay-draft, and never run git mutations.",
			"Start with get_skeptic_assignment, which takes no arguments",
			"Follow next_actions in each result.",
			"exactly one passed or failed recheck per defect ID",
			"submit the waived proposal_revision with empty rechecks",
			"open the original request first (get_brief for a saved_brief, get_change for a no_saved_brief) and read relevant attachments",
			"get_studio_snapshot",
			"submit_design_review",
			"Once get_skeptic_assignment returns no_work, wait for the next assignment notice in Project channel",
			"Give each note a short title that names the consequence.",
			"In skeptic_view, explain when the problem can happen and what it means for the user.",
			"Never claim compiler verification.",
		}},
		{"builder", []string{
			"Start with get_builder_assignment, which takes no arguments.",
			"When the result has no next action, wait for Highbay's next notice in Project channel.",
			"If you cannot read Project channel, call get_builder_assignment to recover your current work.",
			"Work there using its agreed answers, examples, and preserved behaviors.",
			"read get_studio_snapshot for the exact change and revision",
			"Call generate_code only to refresh mocks for external clients.",
			"Run every Go command with GOWORK=off.",
			"Never merge, cherry-pick or copy files from another highbay/ branch.",
			"Highbay starts Studio verification once all slices pass their checks and the tests are ready.",
			"For a build without service slices, use verify_change when your assignment or project check names it",
		}},
		{"test_writer", []string{
			"Start with get_test_writer_assignment, which takes no arguments: Highbay knows which build, if any, needs your tests.",
			"Follow next_actions in each result.",
			"a no_work outcome means no build needs you right now, so wait for Highbay's next assignment notice in Project channel",
			"When a result says your build was dropped, or your reported work was replaced by a newer build, stop",
			"Reading an assigned outcome puts your folder on the build's own branch.",
			"Then run git status: the Story table and generated test-module files Highbay just prepared, and tests you already authored for this build, are expected current work.",
			"Leave Highbay's prepared files unchanged.",
			"If you find unexpected files or work from an earlier build, stop and tell the user before carrying it forward.",
			"do not commit: Highbay carries your uncommitted eval/ tests across target updates and commits what it accepts",
			"Run every go command as GOWORK=off",
			"Never bring files or commits from another highbay/ branch",
			"Never build or start the application's service commands in this working copy or run your tests against them. Highbay's verification builds and runs the services.",
			"An empty next_actions means you have no call to make. Wait for the next notice in Project channel",
			"The verdict arrives only inside a get_test_writer_assignment result: findings carries the statements you submitted and the failures to fix",
			"question_ids from that scenario's required_tests[].question_ids",
		}},
	} {
		t.Run(tc.role, func(t *testing.T) {
			message := roleInstructions(tc.role)
			for _, text := range tc.required {
				assert.Contains(t, message, text)
			}
			if tc.role == "guide" || tc.role == "skeptic" {
				assert.Contains(t, message, "highbay://golden-path")
				for _, obsolete := range []string{
					"Work through the Story", "pin every open", "Decision pins", "2–4 plain sentences",
				} {
					assert.NotContains(t, message, obsolete)
				}
				if tc.role == "guide" {
					assert.NotContains(t, message, "when told a design file changed")
				}
				return
			}
			assert.NotContains(t, message, "a file it lists was left by earlier work")
			assert.NotContains(t, message, "say so and stop")
			if tc.role == "builder" {
				assert.NotContains(t, message, "Then run git status:")
				assert.NotContains(t, message, "by any git you choose")
			}
			for _, text := range []string{
				"Never name, move or delete a highbay/ branch.",
			} {
				assert.Contains(t, message, text)
			}
		})
	}
}

// TestFirstMessageNamesTheConversation checks that each launch names its
// Chorus channel and handle and follows the current Chorus waiting instructions.
func TestFirstMessageNamesTheConversation(t *testing.T) {
	const team = "refunds-0123456789ab"
	const waiting = "When you have no action to take, follow the current waiting instructions from Chorus."
	for _, role := range []string{
		"guide", "skeptic", "builder", "test_writer",
		string(controlplane.CallerTestRepair), string(controlplane.CallerLegacyCleanup),
	} {
		t.Run(role, func(t *testing.T) {
			handle := role + "-0123456789ab"
			message := roleFirstMessage(teamRole{Role: role, Handle: handle}, team)
			assert.True(t, strings.HasPrefix(message, "Use the Chorus tools. Join swarm '"+team+"', "+
				"channel '#"+team+"', using handle '"+handle+"' and role '"+roleTitle(role)+"'."))
			assert.Contains(t, message, "Use the assigned handle every time you join.")
			assert.Contains(t, message, "Never pick a suffix or call leave for that session.")
			assert.True(t, strings.HasSuffix(message, roleInstructions(role)))
			assert.Equal(t, role != "guide", strings.Contains(message, "Highbay messages you there when you have unread work or a verdict"))
			assert.Equal(t, 1, strings.Count(message, waiting))
			assert.NotContains(t, message, "end the turn until Highbay notifies you")
			assert.NotContains(t, message, "end the turn while Discover shows")
			assert.NotContains(t, strings.ToLower(message), "chorus watch")
			assert.NotContains(t, message, "restart the watch")
		})
	}
}
