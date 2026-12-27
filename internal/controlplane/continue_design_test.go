// This file proves Continue: the notice a request waits for after checks of
// its commit passed while the checkout was on another commit. The fixture
// steps it adds to heldBaselineProject also serve the migration tests.
package controlplane

import (
	"errors"
	"sync"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestContinueDesign follows a request whose baseline passed while the
// checkout was on another branch. Back on the checked commit, Continue sends
// exactly the notice the step after the baseline would have sent, keeps the
// request's scope and answers, and starts no check. A page that no longer
// matches gets a conflict that sends nothing, and a post that fails stays for
// the owner's Retry.
func TestContinueDesign(t *testing.T) {
	t.Parallel()
	t.Run("an owed follow-up continues on return", func(t *testing.T) {
		t.Parallel()
		p := newHeldBaselineProject(t)
		owed := p.start(t, "c1d6c0e2-5a4b-4f0e-9d0c-1b7a6e2f3a41")
		received := p.start(t, "5e0b7d1c-2f4a-4c3e-8b6d-9a1f0e2c3d4b")
		p.awaitWakes(t, "wake:"+owed, 1)
		p.awaitWakes(t, "wake:"+received, 1)
		tellArchitectToWait(t, p, owed)
		p.passAway(t)

		assert.Equal(t, "start+plan", offeredActions(p.read(t, owed).Actions),
			"away from its commit, the request offers its start or a plan on the current one")
		assert.Equal(t, "conflict", goaErrorName(p.continueDesign(owed, p.commit)),
			"the checkout is on another commit")

		p.returnToChecked(t)
		before := savedRequest(t, p, owed)
		require.Equal(t, "owed", before.Delivery.Resume)
		assert.Equal(t, "continue", offeredActions(p.read(t, owed).Actions))
		assert.Equal(t, "none", offeredActions(p.read(t, received).Actions),
			"the Architect's next read reports the passed baseline")
		baseline := savedBaselineOp(t, p)
		assert.Equal(t, "conflict", goaErrorName(p.continueDesign(owed, p.away)), "the page showed another commit")
		assert.Equal(t, "conflict", goaErrorName(p.continueDesign(received, p.commit)), "nothing waits")
		assert.Equal(t, "not_found", goaErrorName(p.continueDesign("change-unknown", p.commit)))
		assert.Zero(t, p.wakes("wake-brief-ready:"+owed))

		require.NoError(t, p.continueDesign(owed, p.commit))
		assert.Equal(t, 1, p.wakes("wake:"+owed))
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+owed))
		assert.Zero(t, p.wakes("wake-brief-ready:"+received), "Continue sends only the request it names")
		after := savedRequest(t, p, owed)
		settled := *before.Delivery
		settled.Resume = ""
		assert.Equal(t, &settled, after.Delivery, "Continue keeps the scope and settles the follow-up")
		assert.Equal(t, before.ArchitectReadAt, after.ArchitectReadAt)
		assert.Equal(t, before.Outcomes, after.Outcomes)
		assert.Equal(t, "none", offeredActions(p.read(t, owed).Actions))

		assert.Equal(t, "conflict", goaErrorName(p.continueDesign(owed, p.commit)),
			"a second click from the same page sends nothing")
		// The step a later check of this commit takes finds nothing owed.
		p.cp.advanceRepositoryBriefs(p.user, p.commit, "")
		p.cp.work.wait(checkWork)
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+owed))
		assert.Equal(t, baseline, savedBaselineOp(t, p), "Continue starts no check")
	})

	t.Run("a failed post stays for Retry", func(t *testing.T) {
		t.Parallel()
		p := newHeldBaselineProject(t)
		owed := p.start(t, "0a9b8c7d-6e5f-4a3b-9c2d-1e0f9a8b7c6d")
		p.awaitWakes(t, "wake:"+owed, 1)
		tellArchitectToWait(t, p, owed)
		p.passAway(t)
		p.returnToChecked(t)

		p.setWakeErr(errors.New("the team call was interrupted"))
		require.ErrorContains(t, p.continueDesign(owed, p.commit), "the team call was interrupted")
		assert.Equal(t, "retry", savedRequest(t, p, owed).Delivery.Resume)
		assert.Equal(t, "retry", offeredActions(p.read(t, owed).Actions))
		p.setWakeErr(nil)
		assert.Equal(t, "conflict", goaErrorName(p.continueDesign(owed, p.commit)),
			"Continue never resends a notice Highbay could not confirm")
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+owed), "only the failed post")

		require.NoError(t, p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: owed}))
		assert.Equal(t, 2, p.wakes("wake-brief-ready:"+owed))
		assert.Empty(t, savedRequest(t, p, owed).Delivery.Resume)
	})

	t.Run("a restart while away keeps the notice for Continue", func(t *testing.T) {
		t.Parallel()
		p := newHeldBaselineProject(t)
		owed := p.start(t, "7f6e5d4c-3b2a-4190-8f7e-6d5c4b3a2918")
		p.awaitWakes(t, "wake:"+owed, 1)
		tellArchitectToWait(t, p, owed)
		p.passAway(t)
		p.reopen(t)
		p.returnToChecked(t)

		assert.Equal(t, "continue", offeredActions(p.read(t, owed).Actions))
		require.NoError(t, p.continueDesign(owed, p.commit))
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+owed))
	})

	t.Run("two requests each continue once", func(t *testing.T) {
		t.Parallel()
		p := newHeldBaselineProject(t)
		first := p.start(t, "3c2b1a09-8f7e-4d6c-b5a4-938271605f4e")
		second := p.start(t, "9e8d7c6b-5a49-4382-a716-f5e4d3c2b1a0")
		p.awaitWakes(t, "wake:"+first, 1)
		p.awaitWakes(t, "wake:"+second, 1)
		tellArchitectToWait(t, p, first)
		tellArchitectToWait(t, p, second)
		p.passAway(t)
		p.returnToChecked(t)

		require.NoError(t, p.continueDesign(second, p.commit))
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+second))
		assert.Zero(t, p.wakes("wake-brief-ready:"+first), "the other request still waits for its own Continue")
		assert.Equal(t, "continue", offeredActions(p.read(t, first).Actions))

		// Two clicks on the first request at once: the claim admits one.
		var clicks sync.WaitGroup
		results := make([]error, 2)
		for i := range results {
			clicks.Go(func() { results[i] = p.continueDesign(first, p.commit) })
		}
		clicks.Wait()
		accepted := 0
		for _, err := range results {
			if err == nil {
				accepted++
				continue
			}
			assert.Equal(t, "conflict", goaErrorName(err))
		}
		assert.Equal(t, 1, accepted)
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+first))
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+second))
	})
}

// passAway switches the checkout to a new branch with one more commit while
// the held baseline test runs, then lets it pass, so the baseline saves its
// pass for the checked commit while the checkout is on away.
func (p *heldBaselineProject) passAway(t *testing.T) {
	t.Helper()
	p.awaitStart(t)
	adoptionTestGit(t, p.opts.WorkspaceDir, "switch", "--create", "away")
	adoptionTestGit(t, p.opts.WorkspaceDir, "commit", "--allow-empty", "-m", "Work on another branch")
	p.away = genhighbay.RepositoryCommit(adoptionTestGit(t, p.opts.WorkspaceDir, "rev-parse", "HEAD"))
	p.pass()
	saved, err := p.cp.cards.loadAdoption()
	require.NoError(t, err)
	require.NotNil(t, saved.Baseline)
	require.Equal(t, p.commit, saved.Baseline.Commit)
	require.Equal(t, "passed", saved.Baseline.State)
}

// returnToChecked switches the checkout back to the branch of the checked commit.
func (p *heldBaselineProject) returnToChecked(t *testing.T) {
	t.Helper()
	adoptionTestGit(t, p.opts.WorkspaceDir, "switch", "main")
}

// reopen closes the project server and opens it again on the same saved
// state, as after a restart. The team fixture keeps its recorded calls.
func (p *heldBaselineProject) reopen(t *testing.T) {
	t.Helper()
	require.NoError(t, p.cp.Close())
	p.cp = newControlPlane(t, p.opts)
	p.cp.work.wait(checkWork)
}

// continueDesign is the owner's Continue for one change on one commit.
func (p *heldBaselineProject) continueDesign(changeID string, commit genhighbay.RepositoryCommit) error {
	return p.cp.ContinueRepositoryDesign(p.user, &genhighbay.ContinueRepositoryDesignPayload{
		ChangeID: changeID, Commit: commit,
	})
}

// tellArchitectToWait has the Architect read the request and report its
// outcomes while the baseline runs. Highbay tells it to wait, which leaves
// one follow-up owed for when the baseline passes.
func tellArchitectToWait(t *testing.T, p *heldBaselineProject, changeID string) {
	t.Helper()
	_, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	recorded, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(changeID))
	require.NoError(t, err)
	require.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, recorded.NextAction.Action.Kind())
}

// savedRequest reads the saved request record, whose Resume the owner's API
// never returns.
func savedRequest(t *testing.T, p *heldBaselineProject, changeID string) briefRecord {
	t.Helper()
	brief, found, err := p.cp.cards.loadBrief(changeID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, brief.Delivery)
	return brief
}

// savedBaselineOp names the saved baseline's operation, which changes only
// when a new baseline starts.
func savedBaselineOp(t *testing.T, p *heldBaselineProject) string {
	t.Helper()
	saved, err := p.cp.cards.loadAdoption()
	require.NoError(t, err)
	require.NotNil(t, saved.Baseline)
	return saved.Baseline.OpID
}
