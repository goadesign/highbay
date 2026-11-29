// This file tests the build queue: confirming queues a change, the user
// orders and pauses the queue, and the runner starts one build at a time.
package controlplane

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestConfirmingQueuesTheChangeAndResumingStartsIt follows the default
// journey: agreeing queues the change at its agreed revision, nothing starts
// while the queue is paused, and resuming starts the build, which leaves the
// queue and becomes the open build.
func TestConfirmingQueuesTheChangeAndResumingStartsIt(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")

	list, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.QueuedBuildItem{{ChangeID: "chg", RequestRevision: agreed.RequestRevision}}, list.BuildQueue)
	assert.True(t, list.BuildPaused)
	assert.Nil(t, list.OpenBuild)
	assert.False(t, cp.startNextQueued(t.Context()), "a paused queue starts nothing")
	_, err = cp.GetBuild(agreedUser, &genhighbay.GetBuildPayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Nil(t, openBuildOf(t, cp), "a paused queue starts nothing")

	resumed, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	assert.False(t, resumed.BuildPaused)
	assert.NotEqual(t, list.Version, resumed.Version)
	started := awaitOpenBuild(t, cp, "chg")
	assert.Equal(t, agreed.RequestRevision, started.RequestRevision)
	list, err = cp.ListChanges(agreedUser)
	require.NoError(t, err)
	assert.Empty(t, list.BuildQueue, "a started change leaves the queue")
}

// TestUserOrdersTheQueue reorders, removes and refuses queue entries, then
// checks that the queue survives a restart and that the first entry starts.
func TestUserOrdersTheQueue(t *testing.T) {
	t.Parallel()
	opts := buildFixtureOptions(t, Options{CardsDir: t.TempDir()})
	cp := newBuildControlPlane(t, opts)
	first := confirmAgreedTerms(t, cp, "chg-a")
	second := confirmAgreedTerms(t, cp, "chg-b")
	saveProposedCardFixture(t, cp, agreedOwner, "chg-c", "Refunds over $50 need a manager.", refundAnalysis("Refunds over $50 need a manager."))

	list, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	assert.Equal(t, []string{"chg-a", "chg-b"}, queuedChanges(list), "confirming appends in agreement order")

	reordered, err := cp.SetBuildQueue(agreedUser, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b", "chg-a"}})
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.QueuedBuildItem{
		{ChangeID: "chg-b", RequestRevision: second.RequestRevision},
		{ChangeID: "chg-a", RequestRevision: first.RequestRevision},
	}, reordered.BuildQueue)
	assert.NotEqual(t, list.Version, reordered.Version)

	for _, tc := range []struct {
		name, refusal string
		ids           []string
	}{
		{"unknown change", "not_found", []string{"chg-b", "missing"}},
		{"duplicate", "unprocessable", []string{"chg-b", "chg-b"}},
		{"not agreed", "conflict", []string{"chg-c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.SetBuildQueue(agreedUser, &genhighbay.SetBuildQueuePayload{ChangeIds: tc.ids})
			assertServiceError(t, err, tc.refusal)
			after, err := cp.ListChanges(agreedUser)
			require.NoError(t, err)
			assert.Equal(t, []string{"chg-b", "chg-a"}, queuedChanges(after), "a refused order changes nothing")
		})
	}

	held, err := cp.SetBuildQueue(agreedUser, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"chg-b"}, queuedChanges(held), "a change left out leaves the queue")
	card, err := cp.GetChange(agreedUser, &genhighbay.GetChangePayload{ChangeID: "chg-a"})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, card.Status, "and stays agreed")

	require.NoError(t, cp.Close())
	reopened := newBuildControlPlane(t, opts)
	saved, err := reopened.ListChanges(agreedUser)
	require.NoError(t, err)
	assert.Equal(t, []string{"chg-b"}, queuedChanges(saved), "the queue survives a restart")
	_, err = reopened.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	assert.Equal(t, second.RequestRevision, awaitOpenBuild(t, reopened, "chg-b").RequestRevision)
}

// TestAnOpenBuildHoldsTheQueueForItsOwnChange re-agrees to the change being
// built. Its open build may still pass and be merged, so the queue never
// replaces it: the new revision waits, without an error, until the user
// merges or drops the open build.
func TestAnOpenBuildHoldsTheQueueForItsOwnChange(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	_, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	awaitOpenBuild(t, cp, "chg")

	edited := *agreed.Examples[0]
	edited.ExpectedOutcome = "Instant refund to the original card within a minute"
	refined, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: agreed.RequestRevision,
		Answers:  confirmedAnswerMap(agreed),
		Examples: append([]*genhighbay.ExampleItem{&edited}, agreed.Examples[1:]...),
	})
	require.NoError(t, err)
	require.NotEqual(t, agreed.RequestRevision, refined.RequestRevision)

	assert.False(t, cp.startNextQueued(t.Context()), "an open build holds the queue")
	list, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.QueuedBuildItem{{ChangeID: "chg", RequestRevision: refined.RequestRevision}}, list.BuildQueue,
		"the new revision waits without an error")
	require.NotNil(t, list.OpenBuild)
	assert.Equal(t, agreed.RequestRevision, list.OpenBuild.RequestRevision, "the open build is not replaced")
}

// TestQueueRecordsARefusedStart drops the open build while another change
// waits. That change was drafted before the drop, so its start is refused
// with a step only the user and the guide can take: the queue records why on
// the entry instead of retrying, and a reorder clears the reason.
func TestQueueRecordsARefusedStart(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	confirmAgreedTerms(t, cp, "chg-a")
	_, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	open := awaitOpenBuild(t, cp, "chg-a")
	waiting := confirmAgreedTerms(t, cp, "chg-b")

	_, err = cp.DropBuild(agreedUser, &genhighbay.DropBuildPayload{ChangeID: "chg-a", StartedAt: open.StartedAt})
	require.NoError(t, err)
	refused := awaitQueuedError(t, cp, "chg-b")
	assert.Equal(t, waiting.RequestRevision, refused.RequestRevision)
	assert.Contains(t, *refused.LastError, "A build was dropped after this revision was drafted")
	assert.Nil(t, openBuildOf(t, cp), "the refused change did not start")

	_, err = cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	cleared, err := cp.SetBuildQueue(agreedUser, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b"}})
	require.NoError(t, err)
	require.Len(t, cleared.BuildQueue, 1)
	assert.Nil(t, cleared.BuildQueue[0].LastError, "reordering lets the queue try again")
}

// TestUserActionWinsOverAQueuedStartInProgress pauses, empties or reorders
// the queue while the runner's start of the first entry is past its checks
// but not yet saved, and that start then succeeds or is refused. The user's
// action always wins: the start saves nothing, its refusal belongs to no
// entry, and the queue takes a fresh turn.
func TestUserActionWinsOverAQueuedStartInProgress(t *testing.T) {
	t.Parallel()
	type action struct {
		name string
		// act is the user's action while the start is in progress.
		act func(t *testing.T, cp *ControlPlane)
		// want is the change the queue starts afterwards, or "" for none.
		want  string
		queue []string
	}
	var cases []struct {
		action
		refused bool
	}
	for _, a := range []action{
		{"pause", func(t *testing.T, cp *ControlPlane) {
			_, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: true})
			require.NoError(t, err)
		}, "", []string{"chg-a", "chg-b"}},
		{"remove", func(t *testing.T, cp *ControlPlane) {
			_, err := cp.SetBuildQueue(agreedUser, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{}})
			require.NoError(t, err)
		}, "", []string{}},
		{"reorder", func(t *testing.T, cp *ControlPlane) {
			_, err := cp.SetBuildQueue(agreedUser, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b", "chg-a"}})
			require.NoError(t, err)
		}, "chg-b", []string{"chg-a"}},
	} {
		for _, refused := range []bool{false, true} {
			cases = append(cases, struct {
				action
				refused bool
			}{a, refused})
		}
	}
	for _, tc := range cases {
		name := tc.name
		if tc.refused {
			name += " then refused"
		}
		t.Run(name, func(t *testing.T) {
			cp := newBuildControlPlane(t, Options{})
			confirmAgreedTerms(t, cp, "chg-a")
			confirmAgreedTerms(t, cp, "chg-b")
			// The runner's first start waits in its identity check, past its
			// other checks and before it saves, until the user has acted.
			inProgress, acted := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(acted) })
			t.Cleanup(release)
			var first sync.Once
			cp.buildIdentityCheck = func(context.Context, string) error {
				var err error
				first.Do(func() {
					close(inProgress)
					<-acted
					if tc.refused {
						err = testwriter.ErrIdentityMissing
					}
				})
				return err
			}
			// Resuming wakes the runner, which starts the first entry. The
			// runner makes every pass here: a pass the test made itself could
			// overlap one the runner still owes an earlier wake.
			_, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
			require.NoError(t, err)
			awaitSignal(t, inProgress, "the runner starts the first entry")
			tc.act(t, cp)
			release()
			awaitQueuePasses(t, cp)

			if tc.want == "" {
				assert.Nil(t, openBuildOf(t, cp), "the start in progress saved nothing")
			} else {
				awaitOpenBuild(t, cp, tc.want)
			}
			list, err := cp.ListChanges(agreedUser)
			require.NoError(t, err)
			assert.Equal(t, tc.queue, queuedChanges(list), "the queue reflects the user's action")
			for _, item := range list.BuildQueue {
				assert.Nil(t, item.LastError, "a changed turn is not an entry's refusal")
			}
		})
	}
}

// TestAQueuedStartWaitsForTheOpenBuildItReads starts the queue's turn for a
// change whose earlier build is still open. The start's own read of the open
// build holds it, even though that build is the same change's: it saves
// nothing and records no refusal, and the open build stays as it was.
func TestAQueuedStartWaitsForTheOpenBuildItReads(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	agreed := confirmAgreedTerms(t, cp, "chg")
	_, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	open := awaitOpenBuild(t, cp, "chg")
	_, err = cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	// The runner's start saved the build before it gave back the working
	// copies. Wait for that pass to end, so the start below reads the open
	// build instead of finding the copies busy; the queue is paused, so the
	// runner starts nothing more.
	awaitQueuePasses(t, cp)

	turn := queuedBuild{ChangeID: "chg", RequestRevision: agreed.RequestRevision}
	owner := WithPrincipal(t.Context(), Principal{ID: agreedOwner, CallerID: buildQueueCaller, Kind: CallerUser})
	_, err = cp.startBuild(owner, &genhighbay.StartBuildPayload{ChangeID: "chg", RequestRevision: agreed.RequestRevision}, &turn)
	require.ErrorIs(t, err, errQueueHeld)
	assert.Equal(t, open, openBuildOf(t, cp), "the open build is not replaced")
}

// openBuildOf returns the change list's open build, or nil.
func openBuildOf(t *testing.T, cp *ControlPlane) *genhighbay.OpenBuildSummary {
	t.Helper()
	list, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	return list.OpenBuild
}

// awaitOpenBuild waits for the runner to start changeID's build.
func awaitOpenBuild(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.OpenBuildSummary {
	t.Helper()
	var open *genhighbay.OpenBuildSummary
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		open = openBuildOf(t, cp)
		if assert.NotNil(c, open) {
			assert.Equal(c, changeID, open.ChangeID)
		}
	}, 30*time.Second, 20*time.Millisecond)
	return open
}

// awaitQueuedError waits for the runner to record a refusal on changeID.
func awaitQueuedError(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.QueuedBuildItem {
	t.Helper()
	var entry *genhighbay.QueuedBuildItem
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		list, err := cp.ListChanges(agreedUser)
		if !assert.NoError(c, err) {
			return
		}
		entry = nil
		for _, item := range list.BuildQueue {
			if item.ChangeID == changeID {
				entry = item
			}
		}
		if assert.NotNil(c, entry) {
			assert.NotNil(c, entry.LastError)
		}
	}, 30*time.Second, 20*time.Millisecond)
	return entry
}

// awaitSignal waits for the runner to close reached, which a test's identity
// check does when the runner's start gets to it; what names that moment in
// the failure.
func awaitSignal(t *testing.T, reached <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "timed out waiting: "+what)
	}
}

// awaitQueuePasses returns once every pass the queue runner had begun has
// ended. The runner takes a wake only between passes and holds one more at
// most, so the second of two wakes is accepted only after the runner took the
// first, which it does after the pass it was in. The passes these two wakes
// cause may still be running.
func awaitQueuePasses(t *testing.T, cp *ControlPlane) {
	t.Helper()
	for range 2 {
		select {
		case cp.buildQueueWake <- struct{}{}:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "timed out waiting for the queue runner to end its pass")
		}
	}
}

// queuedChanges lists the queue's change IDs in order.
func queuedChanges(list *genhighbay.ChangeList) []string {
	ids := make([]string, len(list.BuildQueue))
	for i, item := range list.BuildQueue {
		ids[i] = item.ChangeID
	}
	return ids
}

// confirmedAnswerMap re-sends card's confirmed answers unchanged.
func confirmedAnswerMap(card *genhighbay.ChangeCardResult) map[string]string {
	answers := make(map[string]string, len(card.Answers))
	for id, answer := range card.Answers {
		answers[id] = answer
	}
	return answers
}

// TestOnlyTheOwnerSeesAndChangesTheQueue checks that the queue belongs to the
// project owner whose team builds it: another principal can neither change
// nor read it.
func TestOnlyTheOwnerSeesAndChangesTheQueue(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	confirmAgreedTerms(t, cp, "chg")
	bob := asCaller("bob@example.com", CallerUser)

	_, err := cp.SetBuildQueue(bob, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{}})
	assertServiceError(t, err, "forbidden")
	_, err = cp.SetBuildPaused(bob, &genhighbay.SetBuildPausedPayload{Paused: false})
	assertServiceError(t, err, "forbidden")
	seen, err := cp.ListChanges(bob)
	require.NoError(t, err)
	assert.Empty(t, seen.BuildQueue, "another principal sees no queue")

	owned, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	assert.Equal(t, []string{"chg"}, queuedChanges(owned), "the owner's queue is unchanged")
	assert.True(t, owned.BuildPaused)
}

// TestQueueRetriesAFaultWithoutBlamingTheEntry makes the first automatic
// start fail with a fault, which the user cannot resolve. The entry keeps no
// last_error and nothing opens, and the runner's next pass starts it. The
// runner makes that pass on its own after buildQueueRetry; the test wakes it
// instead of waiting that long.
func TestQueueRetriesAFaultWithoutBlamingTheEntry(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	confirmAgreedTerms(t, cp, "chg")
	// The first start fails with the fault. The second waits in its identity
	// check, which shows the first pass has ended, until the test has read
	// what that pass left.
	faulted, retrying, read := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(read) })
	t.Cleanup(release)
	var starts atomic.Int32
	cp.buildIdentityCheck = func(context.Context, string) error {
		switch starts.Add(1) {
		case 1:
			close(faulted)
			return errors.New("the disk was briefly unavailable")
		case 2:
			close(retrying)
			<-read
		}
		return nil
	}
	// Resuming wakes the runner, which makes every pass here: a pass the
	// test made itself could overlap one the runner still owes an earlier wake.
	_, err := cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	awaitSignal(t, faulted, "the runner's first start fails with the fault")
	cp.wakeBuildQueue()
	awaitSignal(t, retrying, "the runner starts the entry again")

	list, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	require.Len(t, list.BuildQueue, 1)
	assert.Nil(t, list.BuildQueue[0].LastError, "a fault is not the entry's refusal")
	assert.Nil(t, list.OpenBuild)

	release()
	awaitOpenBuild(t, cp, "chg")
}

// TestAQueuedStartRechecksTheProjectAfterABranchSwitch merges the previous
// build on the original branch, then switches to a branch without that merge
// while the queue's start of the next change is past its Git reads. On the
// switched branch the previous build holds the queue again, so the start
// saves nothing and the next change stays queued.
func TestAQueuedStartRechecksTheProjectAfterABranchSwitch(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{Verification: cfg})
	first := buildableChange(t, cp, "previous")
	started, err := cp.StartBuild(agreedUser, &genhighbay.StartBuildPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
	})
	require.NoError(t, err)
	workspace, _, _ := cp.currentWorkspaceTarget()
	originalBranch := productionBuildGit(t, workspace, "branch", "--show-current")
	productionBuildGit(t, workspace, "branch", "user-topic", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "fixture-passing")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("passed candidate\n"), 0o600))
	productionBuildGit(t, workspace, "add", "--", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Create passing candidate")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", originalBranch)
	productionBuildGit(t, workspace, "merge", "--ff-only", candidate)
	at, err := time.Parse(time.RFC3339Nano, started.Build.StartedAt)
	require.NoError(t, err)
	writeListedRunAt(t, cfg.RunsDir, agreedOwner, first, strings.Repeat("a", 32), at.Add(time.Nanosecond), true, candidate)

	before, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	require.Nil(t, before.OpenBuild, "the previous build is merged on the original branch")
	next := buildableChange(t, cp, "next")
	switched := make(chan error, 1)
	var once sync.Once
	cp.buildIdentityCheck = func(ctx context.Context, workspace string) error {
		once.Do(func() {
			switched <- exec.CommandContext(ctx, "git", "-C", workspace, "switch", "--quiet", "user-topic").Run()
		})
		return nil
	}
	_, err = cp.SetBuildPaused(agreedUser, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	select {
	case err := <-switched:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the automatic start did not reach its Git identity check")
	}
	require.Eventually(t, func() bool { return len(cp.builderCopyTurn) == 0 }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, "user-topic", productionBuildGit(t, workspace, "branch", "--show-current"))
	after, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	require.NotNil(t, after.OpenBuild)
	assert.Equal(t, first.ChangeID, after.OpenBuild.ChangeID, "the previous build holds the queue on the switched branch")
	assert.Equal(t, []*genhighbay.QueuedBuildItem{
		{ChangeID: next.ChangeID, RequestRevision: next.RequestRevision},
	}, after.BuildQueue, "the next change stays queued, without an error")
}
