// This file follows the next operation returned to the Builder over MCP.
package controlplane

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestLiveDraftReplyLeadsToBuilderWork follows the reply while assignments,
// verification and copy holds change independently of the running app.
func TestLiveDraftReplyLeadsToBuilderWork(t *testing.T) {
	t.Parallel()
	t.Run("single program", func(t *testing.T) {
		cp, _ := newLiveControlPlane(t, "serve")
		cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
		commit := strings.Repeat("a", 40)
		_, err := cp.StartLiveTarget(asCaller("alice@example.com", CallerBuilder), &genhighbay.StartLiveTargetPayload{
			ChangeID: liveTestChangeID, CandidateCommit: commit,
		})
		require.NoError(t, err)
		checkBuilderDraftReply(t, roleServer(t, cp).URL, fakePromptID, "", commit, "no_work", "")
	})

	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{Verification: cfg})
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	card := buildableChange(t, cp, liveTestChangeID)
	first := saveAssignedBuildFixture(t, cp, card)
	// Bind a loopback prompt server from the first build, then replace that
	// build while the app still runs. The assignment reads use real Git copies.
	commit := first.CurrentBaseCommit()
	key, err := newLiveKey()
	require.NoError(t, err)
	lt := &liveTarget{
		commit: commit, targetID: new(genhighbay.BuildTargetID(first.Targets[0].ID)),
		key: key, drafts: map[liveDraftKey]liveDraft{},
	}
	app := &interruptedTarget{fakeTarget: &fakeTarget{key: key, allowed: []string{"triage.plan"}}, answers: true}
	app.serve(t, lt)
	lt.services = map[string]liveServiceClient{"triage": {client: lt.client, promptIDs: []string{"triage.plan"}}}
	cp.bindMu.Lock()
	cp.bound = lt
	cp.bindMu.Unlock()
	base := saveAssignedBuildFixture(t, cp, card)
	makeBuildFixtureBuilderCopy(t, cp)
	server := roleServer(t, cp)
	check := func(t *testing.T, wantWork, detail string) json.RawMessage {
		t.Helper()
		return checkBuilderDraftReply(t, server.URL, "triage.plan", "triage", commit, wantWork, detail)
	}

	t.Run("unread service", func(t *testing.T) {
		require.False(t, mustOpenBuildFile(t, cp).Slices[0].Read)
		check(t, "assigned", "")
	})
	// Read the assignment for the following cases even when testing against a
	// server whose draft reply offers no next operation yet.
	failure, _ := mcpToolCall(t, server.URL, "builder", "get_builder_assignment", `{}`)
	require.Empty(t, failure)
	t.Run("active service", func(t *testing.T) {
		require.True(t, mustOpenBuildFile(t, cp).Slices[0].Read)
		check(t, "assigned", "")
	})
	t.Run("app from an older build", func(t *testing.T) {
		require.Equal(t, base.Number, mustOpenBuildFile(t, cp).Number)
		target := boundTargetForTest(cp)
		require.NotNil(t, target.targetID)
		assert.NotEqual(t, base.Targets[0].ID, string(*target.targetID))
		check(t, "assigned", "")
	})

	active := mustOpenBuildFile(t, cp)
	checked, story := checkedBaseStoryFixture(t, cp)
	t.Run("finished work", func(t *testing.T) {
		check(t, "waiting", "")
	})
	t.Run("failed verification", func(t *testing.T) {
		plan := cfg.Plan
		plan.Tests, plan.CandidateCommit, plan.RequestRevision = verify.TestsEvaluator, checked.AssembledCommit, checked.RequestRevision
		spec := agreedReportSpec()
		spec.SuiteCommit = plan.SuiteCommit
		report := failingReport(t, plan.RequestRevision, plan.CandidateCommit, spec)
		run := verifyrun.Run{
			Request: verifyrun.Request{
				RunID: strings.Repeat("b", 32), Owner: "alice@example.com", ChangeID: card.ChangeID,
				AcceptedAt: time.Now(), Plan: plan, StoryContext: story,
			},
			State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
		}
		writeStudioRunOnDisk(t, cp.runsDir, plan.ReportDir, run)
		check(t, "repair", "")
	})

	setupHold := workingCopyUpdate{
		ID: newOperationID(), BuildNumber: active.Number, AttemptID: active.AttemptID,
		TargetID: active.Targets[0].ID, Slot: 0,
		Setup: setupCopyRecovery{Registration: testwriter.WorkingCopyFolder{Device: 1, Inode: 1}, ServiceKey: "shop"},
	}
	t.Run("copy held during setup recovery", func(t *testing.T) {
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &active, CopyUpdates: []workingCopyUpdate{setupHold}})
		failure, _ := mcpToolCall(t, server.URL, "builder", "get_builder_assignment", `{}`)
		require.Contains(t, failure, "The project owner is reviewing this working copy")
		check(t, "", "Wait for the assignment notice")
	})
	t.Run("paused build with a held copy", func(t *testing.T) {
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &active, CopyUpdates: []workingCopyUpdate{setupHold}})
		paused, err := cp.pauseBuildTarget(t.Context(), active.Targets[0].ID)
		require.NoError(t, err)
		require.True(t, paused.Paused)
		state, err := cp.cards.loadProjectBuilds()
		require.NoError(t, err)
		require.Equal(t, &setupHold, state.copyUpdate(0))
		answer := fixturePersonAnswer("q-1", "Which wording should I keep?", "Use the trial wording.")
		seedPersonAnswers(t, cp, "builder", answer)

		result := check(t, "waiting", "")
		assert.JSONEq(t, fmt.Sprintf("%q", workerWaitOwner), jsonAt(t, result, "work", "reason"))
		assert.JSONEq(t, fmt.Sprintf("%q", answer.Answer), jsonAt(t, result, "answers", "0", "answer"))
	})
	t.Run("copy held for review", func(t *testing.T) {
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &active})
		copy, found, err := testwriter.OpenCopy(t.Context(), cp.currentWorkspaceDir(), testwriter.BuilderSlotRole(0))
		require.NoError(t, err)
		require.True(t, found)
		productionBuildGit(t, copy.Project(), "switch", "-c", "keep-local-work")
		writeWorkspaceFiles(t, copy.Project(), map[string]string{"draft.txt": "Uncommitted work\n"})
		failure, _ := mcpToolCall(t, server.URL, "builder", "get_builder_assignment", `{}`)
		require.Contains(t, failure, "Wait for the assignment notice")
		check(t, "", "Wait for the assignment notice")
	})
	t.Run("copy status unreadable", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, openBuildRecordFile), []byte("{"), 0o600))
		check(t, "", "Highbay could not check whether your working copy is held for review")
	})
}

// checkBuilderDraftReply reads the wire result and makes the call it names.
// A hold that blocks the assignment read has no call. An unreadable hold
// permits a later assignment read, once storage is available again.
func checkBuilderDraftReply(t *testing.T, server, prompt, service, commit, wantWork, detail string) json.RawMessage {
	t.Helper()
	const wording = "Answer in French."
	arguments := fmt.Sprintf(`{"prompt_id":%q,"new_content":%q}`, prompt, wording)
	failure, result := mcpToolCall(t, server, "builder", "draft_override", arguments)
	require.Empty(t, failure)
	var reply struct {
		Version     string   `json:"prompt_version"`
		Message     string   `json:"message"`
		NextActions []string `json:"next_actions"`
	}
	require.NoError(t, json.Unmarshal(result, &reply))
	assert.Equal(t, textVersion(wording), reply.Version)
	owner := fmt.Sprintf("of prompt %q", prompt)
	if service != "" {
		owner += fmt.Sprintf(" on service %q", service)
	}
	assert.True(t, strings.HasPrefix(reply.Message, fmt.Sprintf("The app accepted version %s %s for commit %s.", reply.Version, owner, commit)), reply.Message)
	assert.Contains(t, reply.Message, "This changes only that running app. Your source files are unchanged.")
	assert.NotContains(t, reply.Message, "verify_change")
	assert.NotContains(t, reply.Message, "check_project")
	if detail != "" {
		assert.Contains(t, reply.Message, detail)
	}
	if wantWork == "" && strings.HasPrefix(detail, "Wait") {
		assert.Equal(t, []string{}, reply.NextActions)
		assert.NotContains(t, reply.Message, "get_builder_assignment")
		return nil
	}
	assert.Contains(t, reply.Message, "get_builder_assignment")
	require.Equal(t, []string{"get_builder_assignment"}, reply.NextActions)
	if wantWork != "" {
		failure, result = mcpToolCall(t, server, "builder", reply.NextActions[0], `{}`)
		require.Empty(t, failure)
		assert.JSONEq(t, fmt.Sprintf("%q", wantWork), jsonAt(t, result, "work", "state"))
		return result
	}
	return nil
}
