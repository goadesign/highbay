// This journey checks which project commit a started request can propose from.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStartedRequestUsesCurrentCommitAfterFirstMerge starts a request during
// setup and proposes it after another change became the project's first merge.
// The request keeps its saved Start while its draft follows the project.
func TestStartedRequestUsesCurrentCommitAfterFirstMerge(t *testing.T) {
	t.Parallel()
	checkGo := newFakeCheckGo(t)
	runtimeVersion, err := testmodule.AdoptedSuiteRuntimeVersion(filepath.Join("..", ".."))
	require.NoError(t, err)
	repo, cp, files, _, _ := adoptedStudioBuildProject(t, "example.com/my-service", func(opts *Options) {
		opts.CheckHelper = checkGo.checkHelper(t)
		opts.Verification = nil
		opts.ObserveWorkspace = ObserveLocalWorkspace
		opts.HighbayVersion = runtimeVersion
	})
	// An API outside the standard layout lets the owner choose how to start.
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "api/public"), 0o700))
	productionBuildGit(t, repo, "mv", "--", "design/design.go", "api/public/design.go")
	productionBuildGit(t, repo, "rm", "-r", "--", "eval")
	productionBuildGit(t, repo, "commit", "-m", "Keep the public API without a test module")
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	branch := productionBuildGit(t, repo, "symbolic-ref", "--short", "HEAD")
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)

	land := func() {
		saveLandingFixture(t, cp, genhighbay.RepositoryCommit(base))
		// A finished build keeps its numbered branches.
		for _, name := range []string{"highbay/base-1-g0", "highbay/build-1", "highbay/tests-1"} {
			productionBuildGit(t, repo, "branch", name, base)
		}
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		require.Nil(t, workspace.Adoption, "the first merge ends setup")
	}
	brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "7d6baf82-52cf-433c-afe4-3ccc7c0562e5",
		Brief:         "Describe where the service reports accepted pings.",
		Attachments:   []*genhighbay.TeamMessageAttachment{},
		Commit:        genhighbay.RepositoryCommit(base),
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(probe *assert.CollectT) {
		workspace, err := cp.GetWorkspace(user)
		if assert.NoError(probe, err) && assert.NotNil(probe, workspace.Adoption) {
			assert.Equal(probe, "send_request", string(workspace.Adoption.NextAction))
		}
	}, 60*time.Second, 100*time.Millisecond)
	changeID := brief.ChangeID
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	draft, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	const spec = "docs/design/alpha.md"
	edited := files[spec] + "\nThe dashboard reports accepted pings.\n"
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{spec: edited})
	commit := func(message string, written map[string]string) string {
		writeWorkspaceFiles(t, repo, written)
		for name := range written {
			productionBuildGit(t, repo, "add", "--", name)
		}
		productionBuildGit(t, repo, "commit", "-m", message)
		return productionBuildGit(t, repo, "rev-parse", "HEAD")
	}
	refreshed := func() *genhighbay.StoryRefresh {
		update, err := cp.UpdateDraft(guide)
		require.NoError(t, err)
		require.Empty(t, update.ToCorrect)
		refresh := mustRefreshStory(t, cp, guide)
		require.Equal(t, "succeeded", refresh.State)
		return refresh
	}
	propose := func(op *string) (*genhighbay.ChangeCard, error) {
		current, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
		require.NoError(t, err)
		return testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID: changeID, StoryRefreshOpID: op, OutcomesRevision: current.Revision,
			Analysis: &genhighbay.CP1Analysis{
				Summary: "Describe accepted pings.", Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples: []*genhighbay.CP1AnalysisExample{}, PreservedBehaviors: []string{},
			},
		}))
	}
	const stale = "used an older repository commit"
	current := commit("Add notes", map[string]string{"NOTES.md": "An unrelated change.\n"})
	before, found, err := cp.lookupOwnedBrief(studioOwner, changeID)
	require.NoError(t, err)
	require.True(t, found)
	// check calls the owner directly, because an earlier step refuses some of
	// these requests before it reaches this check.
	check := func(edit func(*briefDelivery, *architectureBriefWork)) error {
		delivery, work := *before.Delivery, architectureBriefWork{}
		target := *delivery.DesignTarget
		delivery.DesignTarget = &target
		edit(&delivery, &work)
		return cp.checkLaterProposalCommit(t.Context(), delivery, work, current)
	}
	unchanged := func(*briefDelivery, *architectureBriefWork) {}
	assert.ErrorContains(t, check(unchanged), stale, "setup keeps the exact Start commit")
	land()
	require.NoError(t, check(unchanged), "each refusal below comes from its own edit")
	for name, edit := range map[string]func(*briefDelivery, *architectureBriefWork){
		"plan only":      func(d *briefDelivery, _ *architectureBriefWork) { d.Planning = true },
		"migration":      func(d *briefDelivery, _ *architectureBriefWork) { d.Migration = &repositoryMigration{} },
		"no folder":      func(d *briefDelivery, _ *architectureBriefWork) { d.DesignTarget = nil },
		"drawing review": func(_ *briefDelivery, w *architectureBriefWork) { w.state = architectureBriefRepair },
		"refreshing":     func(_ *briefDelivery, w *architectureBriefWork) { w.state = architectureBriefRefresh },
	} {
		assert.ErrorContains(t, check(edit), stale, name)
	}
	assert.ErrorContains(t, check(func(d *briefDelivery, _ *architectureBriefWork) {
		d.DesignTarget.Inode++
	}), "replaced or removed")
	assert.ErrorContains(t, check(func(d *briefDelivery, _ *architectureBriefWork) {
		d.DesignTarget.Module = "example.com/other"
	}), "started in the Go module example.com/other")

	// A draft refreshed on a branch that does not contain the starting commit
	// is refused there, and is outdated once the project switches back.
	productionBuildGit(t, repo, "switch", "--orphan", "unrelated")
	productionBuildGit(t, repo, "restore", "--source", branch, "--staged", "--worktree", "--", ".")
	productionBuildGit(t, repo, "commit", "-m", "Unrelated history")
	unrelated := refreshed()
	_, err = propose(unrelated.OpID)
	assert.ErrorContains(t, err, "does not contain the commit this request started from")
	productionBuildGit(t, repo, "switch", branch)
	_, err = propose(unrelated.OpID)
	assert.ErrorContains(t, err, stale)
	proposed, err := propose(refreshed().OpID)
	require.NoError(t, err, "the same request recovers")
	assert.Equal(t, changeID, proposed.ChangeID)
	after, _, err := cp.lookupOwnedBrief(studioOwner, changeID)
	require.NoError(t, err)
	assert.Equal(t, before.Delivery, after.Delivery, "the saved Start is unchanged")
}
