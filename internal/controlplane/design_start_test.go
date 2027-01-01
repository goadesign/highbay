package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testchange"
)

// TestFirstUseDraftWaitsForAStartOnTheCheckout covers the Architect's draft
// in a project with no design of its own yet, once its setup is ready.
// Until the person starts a request on the checkout's commit, begin_change
// hands the step to the person, the Architect can still record the scope and
// outcomes, and update_draft and refresh_story run nothing. The person's
// Start of that same begun request tells the Architect once and allows both
// on that commit. After a new commit and a Start there, refresh_story first
// has the draft made from the earlier commit brought to the new one.
func TestFirstUseDraftWaitsForAStartOnTheCheckout(t *testing.T) {
	t.Parallel()
	commands := newFakeCheckGo(t)
	commands.setOnRun(func(*checkGoCommand) (string, string, int) { return "ok", "", 0 })
	repo := realTempDir(t)
	// A serving entrypoint leaves no service for the person to choose.
	const serving = "package main\n\nimport \"net/http\"\n\n" +
		"func main() { panic(http.ListenAndServe(\"127.0.0.1:8080\", nil)) }\n"
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		"go.sum":                  "",
		"main.go":                 serving,
		"eval/go.mod":             "module example.com/shop/eval\n\ngo 1.27\n",
		"design/design.go":        "package design\n\nconst ReportTitle = \"Reports\"\n",
		"services/shop/shop.go":   "package shop\n",
		importguard.InventoryPath: shopInventoryFixture,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	team := testTeamBinding()
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team,
		CheckHelper: commands.checkHelper(t), CheckTimeout: time.Minute,
		ObserveWorkspace: func(ctx context.Context, root string) (WorkspaceObservation, error) {
			view, err := ObserveLocalWorkspace(ctx, root)
			view.Inspection.Class = repoclass.ClassGoaGoldenPath
			return view, err
		},
	})
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide, CallerID: "architect"})
	// ready saves passing setup checks for the checkout's commit.
	ready := func() genhighbay.RepositoryCommit {
		t.Helper()
		_, target, err := cp.inspectAdoption(user)
		require.NoError(t, err)
		require.NoError(t, cp.cards.saveAdoption(savedAdoption{
			Baseline: &genhighbay.BaselineCheck{
				OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "passed",
			},
			BaselineTarget: target, ImportScan: importsChecked,
			Dependencies: &adoptionDependencies{
				Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed",
			},
		}))
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		require.Equal(t, genhighbay.WorkspaceNextAction("send_request"), workspace.Adoption.NextAction)
		return target.Commit
	}
	first := ready()
	// architectNotices lists the notices Highbay has sent the Architect.
	architectNotices := func() []string {
		fixture := team.Service.(*teamServiceFixture)
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(fixture.calls), func(call string) bool {
			return !strings.HasPrefix(call, "wake")
		})
	}
	// waitsForStart asserts the step that hands this request to the person's Start.
	waitsForStart := func(next *genhighbay.BriefNextActionOutcome, msg string) {
		t.Helper()
		require.NotNil(t, next, msg)
		assert.Equal(t, [2]any{"person", genhighbay.BriefNextActionKindStartRequest},
			[2]any{next.Actor, next.Action.Kind()}, msg)
	}

	// Nothing runs the committed design before the person's Start. With no
	// saved request, the Architect plans from the committed files.
	_, err := cp.UpdateDraft(guide)
	assertRefusalSays(t, err, "unprocessable", "the person starts a request, or a migration, on this commit")
	begin := &genhighbay.BeginChangePayload{Brief: "Add an order report."}
	for _, call := range []string{"begin", "replay"} {
		result, err := cp.BeginChange(guide, begin)
		require.NoError(t, err, call)
		begun, ok := result.Request.AsOpened()
		require.True(t, ok, call)
		waitsForStart(begun.NextAction, call)
		view, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: begun.ChangeID})
		require.NoError(t, err)
		assert.Nil(t, view.ArchitectReadAt, "the person still has to start this request")
	}
	begun, err := testchange.OpenedRequest(cp.BeginChange(guide, begin))
	require.NoError(t, err)
	planned, err := cp.RecordBriefOutcomes(guide, healthOutcomes(begun.ChangeID))
	require.NoError(t, err, "planning needs no evaluation")
	waitsForStart(planned.NextAction, "planned")
	// With a saved request, the refusal sends the Architect to the change's
	// own next step.
	const waitsForTheChange = "the person has not started a request, or a migration, on it. " +
		"Call get_brief for the change you are designing and follow its next_action"
	_, err = cp.UpdateDraft(guide)
	assertRefusalSays(t, err, "unprocessable", waitsForTheChange)
	_, err = cp.RefreshStory(guide)
	assertRefusalSays(t, err, "unprocessable", waitsForTheChange)
	assert.Empty(t, architectNotices(), "nothing tells the Architect before the Start")

	// The person's Start of that same request tells the Architect once and
	// allows drafting on its commit.
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start", ChangeID: begun.ChangeID, Commit: first,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + begun.ChangeID}, architectNotices())
	// The outcomes recorded before the Start are the Architect's to recheck
	// on the started commit before it drafts.
	started, err := testchange.OpenedRequest(cp.BeginChange(guide, begin))
	require.NoError(t, err)
	assert.Equal(t, [2]any{"architect", genhighbay.BriefNextActionKindRecheckOutcomes},
		[2]any{started.NextAction.Actor, started.NextAction.Action.Kind()})
	_, err = cp.UpdateDraft(guide)
	require.NoError(t, err)

	// A Start on a new commit leaves the draft on the first one until
	// update_draft brings it there.
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Next commit")
	second := ready()
	_, err = cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress: "start", SubmissionKey: "6b0e2f4a-8c1d-4e3f-a5b7-9d2c4e6f8a10", Commit: second,
		Brief: "Add a refund report.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	_, err = cp.RefreshStory(guide)
	assertRefusalSays(t, err, "conflict", "the draft was made from commit "+string(first))
	_, err = cp.UpdateDraft(guide)
	require.NoError(t, err)
	refresh, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	assert.NotNil(t, refresh.OpID)
	cp.work.wait(storyRefreshWork)
}
