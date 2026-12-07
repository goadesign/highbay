// This file tests the build queue: confirming queues a change, the user
// orders and pauses the queue, and the runner starts one build at a time.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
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
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// buildQueueSeedState caches the one-service Studio starter repository,
	// evaluated SystemEvaluation, and generated g0 outputs shared across
	// build_queue_test.go so queue scheduling tests run real g0 publishing and
	// copy setup without repeating Goa compilation per queued start.
	buildQueueSeedState struct {
		// once ensures the seed repository and evaluation are constructed at most once.
		once sync.Once
		// owner names the first test that initialized the seed.
		owner string
		// ready reports whether once.Do completed without aborting early.
		ready bool
		// entries holds the snapshotted initial starter repository files and .git tree.
		entries []cachedFixtureTreeEntry
		// goMod holds the tidied root go.mod text for the seed module.
		goMod string
		// files holds the authored 4-layer one-service Studio design files.
		files map[string]string
		// eval holds the evaluated SystemEvaluation for files.
		eval *designeval.SystemEvaluation
		// deps holds the resolved design dependency versions for files.
		deps map[string]string
		// generated holds the Goa/Highbay g0 outputs generated once for files.
		generated map[string][]byte
		// err records any initialization failure encountered inside once.Do.
		err error
	}
)

var (
	// buildQueueSeed stores the shared one-service Studio fixture for queue tests.
	buildQueueSeed buildQueueSeedState
)

// TestConfirmingQueuesTheChangeAndResumingStartsIt follows the default
// journey: agreeing queues the change at its agreed revision, nothing starts
// while the queue is paused, and resuming starts the build, which leaves the
// queue and becomes the open build.
func TestConfirmingQueuesTheChangeAndResumingStartsIt(t *testing.T) {
	t.Parallel()
	repo, _, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	agreed := confirmQueueChange(t, cp, repo, "chg")

	list, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.QueuedBuildItem{{ChangeID: "chg", RequestRevision: agreed.RequestRevision}}, list.BuildQueue)
	assert.True(t, list.BuildPaused)
	assert.Nil(t, list.OpenBuild)
	assert.False(t, cp.startNextQueued(t.Context()), "a paused queue starts nothing")
	_, err = cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Nil(t, openBuildOf(t, cp), "a paused queue starts nothing")

	resumed, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	assert.False(t, resumed.BuildPaused)
	assert.NotEqual(t, list.Version, resumed.Version)
	started := awaitOpenBuild(t, cp, "chg")
	assert.Equal(t, agreed.RequestRevision, started.RequestRevision)
	list, err = cp.ListChanges(user)
	require.NoError(t, err)
	assert.Empty(t, list.BuildQueue, "a started change leaves the queue")
}

// TestUserOrdersTheQueue reorders, removes and refuses queue entries, then
// checks that the queue survives a restart and that the first entry starts.
func TestUserOrdersTheQueue(t *testing.T) {
	t.Parallel()
	repo, opts, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	first := confirmQueueChange(t, cp, repo, "chg-a")
	second := confirmQueueChange(t, cp, repo, "chg-b")
	proposeQueueChange(t, cp, repo, "chg-c")

	list, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, []string{"chg-a", "chg-b"}, queuedChanges(list), "confirming appends in agreement order")

	reordered, err := cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b", "chg-a"}})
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
			_, err := cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: tc.ids})
			assertServiceError(t, err, tc.refusal)
			after, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, []string{"chg-b", "chg-a"}, queuedChanges(after), "a refused order changes nothing")
		})
	}

	held, err := cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"chg-b"}, queuedChanges(held), "a change left out leaves the queue")
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "chg-a"})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, card.Status, "and stays agreed")

	require.NoError(t, cp.Close())
	reopened, err := New(opts)
	require.NoError(t, err)
	reopened.studioGenerate = cloneQueueSeedGenerated
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	saved, err := reopened.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, []string{"chg-b"}, queuedChanges(saved), "the queue survives a restart")
	assert.True(t, saved.BuildPaused, "the paused queue state survives a restart")
	_, err = reopened.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	assert.Equal(t, second.RequestRevision, awaitOpenBuild(t, reopened, "chg-b").RequestRevision)
}

// TestAnOpenBuildHoldsTheQueueForItsOwnChange re-agrees to the change being
// built. Its open build may still pass and be merged, so the queue never
// replaces it: the new revision waits, without an error, until the user
// merges or drops the open build.
func TestAnOpenBuildHoldsTheQueueForItsOwnChange(t *testing.T) {
	t.Parallel()
	repo, _, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	agreed := confirmQueueChange(t, cp, repo, "chg")
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	awaitOpenBuild(t, cp, "chg")

	require.NotEmpty(t, agreed.Examples)
	edited := *agreed.Examples[0]
	edited.ExpectedOutcome = "Deploy controller rolls back canary within a minute"
	refined, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID:        "chg",
		RequestRevision: agreed.RequestRevision,
		Answers:         confirmedAnswerMap(agreed),
		Examples:        append([]*genhighbay.ExampleItem{&edited}, agreed.Examples[1:]...),
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	require.NotEqual(t, agreed.RequestRevision, refined.RequestRevision)

	assert.False(t, cp.startNextQueued(t.Context()), "an open build holds the queue")
	list, err := cp.ListChanges(user)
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
	repo, _, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	confirmQueueChange(t, cp, repo, "chg-a")
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	open := awaitOpenBuild(t, cp, "chg-a")
	waiting := confirmQueueChange(t, cp, repo, "chg-b")

	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: "chg-a", StartedAt: open.StartedAt})
	require.NoError(t, err)
	refused := awaitQueuedError(t, cp, "chg-b")
	assert.Equal(t, waiting.RequestRevision, refused.RequestRevision)
	assert.Contains(t, *refused.LastError, "A build was dropped after this revision was drafted")
	assert.Nil(t, openBuildOf(t, cp), "the refused change did not start")

	_, err = cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	cleared, err := cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b"}})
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
	user := asCaller(studioOwner, CallerUser)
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
			_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
			require.NoError(t, err)
		}, "", []string{"chg-a", "chg-b"}},
		{"remove", func(t *testing.T, cp *ControlPlane) {
			_, err := cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{}})
			require.NoError(t, err)
		}, "", []string{}},
		{"reorder", func(t *testing.T, cp *ControlPlane) {
			_, err := cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{"chg-b", "chg-a"}})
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
			repo, _, cp := newBuildQueueHarness(t)
			confirmQueueChange(t, cp, repo, "chg-a")
			confirmQueueChange(t, cp, repo, "chg-b")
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
			_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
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
			list, err := cp.ListChanges(user)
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
	repo, _, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	agreed := confirmQueueChange(t, cp, repo, "chg")
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	open := awaitOpenBuild(t, cp, "chg")
	_, err = cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	// The runner's start saved the build before it gave back the working
	// copies. Wait for that pass to end, so the start below reads the open
	// build instead of finding the copies busy; the queue is paused, so the
	// runner starts nothing more.
	awaitQueuePasses(t, cp)

	turn := queuedBuild{ChangeID: "chg", RequestRevision: agreed.RequestRevision}
	owner := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: buildQueueCaller, Kind: CallerUser})
	_, err = cp.startBuild(owner, &genhighbay.StartBuildPayload{ChangeID: "chg", RequestRevision: agreed.RequestRevision}, &turn)
	require.ErrorIs(t, err, errQueueHeld)
	assert.Equal(t, open, openBuildOf(t, cp), "the open build is not replaced")
}

// TestOnlyTheOwnerSeesAndChangesTheQueue checks that the queue belongs to the
// project owner whose team builds it: another principal can neither change
// nor read it.
func TestOnlyTheOwnerSeesAndChangesTheQueue(t *testing.T) {
	t.Parallel()
	repo, _, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	confirmQueueChange(t, cp, repo, "chg")
	bob := asCaller("bob@example.com", CallerUser)

	_, err := cp.SetBuildQueue(bob, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{}})
	assertServiceError(t, err, "forbidden")
	_, err = cp.SetBuildPaused(bob, &genhighbay.SetBuildPausedPayload{Paused: false})
	assertServiceError(t, err, "forbidden")
	seen, err := cp.ListChanges(bob)
	require.NoError(t, err)
	assert.Empty(t, seen.BuildQueue, "another principal sees no queue")

	owned, err := cp.ListChanges(user)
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
	repo, _, cp := newBuildQueueHarness(t)
	user := asCaller(studioOwner, CallerUser)
	confirmQueueChange(t, cp, repo, "chg")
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
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	awaitSignal(t, faulted, "the runner's first start fails with the fault")
	cp.wakeBuildQueue()
	awaitSignal(t, retrying, "the runner starts the entry again")

	list, err := cp.ListChanges(user)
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
	repo, _, cp := newBuildQueueHarness(t, func(opts *Options) {
		opts.Verification = cfg
	})
	user := asCaller(studioOwner, CallerUser)
	first := confirmQueueChange(t, cp, repo, "previous")
	started := saveAssignedBuildFixture(t, cp, first)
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
	at := started.StartedAt
	writeListedRunAt(t, cfg.RunsDir, studioOwner, first, strings.Repeat("a", 32), at.Add(time.Nanosecond), true, candidate)

	before, err := cp.ListChanges(user)
	require.NoError(t, err)
	require.Nil(t, before.OpenBuild, "the previous build is merged on the original branch")
	next := confirmQueueChange(t, cp, repo, "next")
	switched := make(chan error, 1)
	var once sync.Once
	cp.buildIdentityCheck = func(ctx context.Context, workspace string) error {
		once.Do(func() {
			switched <- exec.CommandContext(ctx, "git", "-C", workspace, "switch", "--quiet", "user-topic").Run()
		})
		return nil
	}
	_, err = cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)
	select {
	case err := <-switched:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the automatic start did not reach its Git identity check")
	}
	awaitQueuePasses(t, cp)
	require.Eventually(t, func() bool { return len(cp.builderCopyTurn) == 0 }, 30*time.Second, 10*time.Millisecond)
	assert.Equal(t, "user-topic", productionBuildGit(t, workspace, "branch", "--show-current"))
	after, err := cp.ListChanges(user)
	require.NoError(t, err)
	require.NotNil(t, after.OpenBuild)
	assert.Equal(t, first.ChangeID, after.OpenBuild.ChangeID, "the previous build holds the queue on the switched branch")
	assert.Equal(t, []*genhighbay.QueuedBuildItem{
		{ChangeID: next.ChangeID, RequestRevision: next.RequestRevision},
	}, after.BuildQueue, "the next change stays queued, without an error")
}

// initBuildQueueSeed constructs the shared one-service Studio repository and
// evaluated SystemEvaluation once using the shared compiler cache.
func initBuildQueueSeed(t *testing.T) {
	t.Helper()
	cacheDir := testmodule.CompilerCache(t)
	buildQueueSeed.once.Do(func() {
		buildQueueSeed.owner = t.Name()
		tmpDir, err := os.MkdirTemp("", "highbay-build-queue-seed-*")
		if err != nil {
			buildQueueSeed.err = err
			return
		}
		defer func() {
			if rmErr := os.RemoveAll(tmpDir); rmErr != nil && buildQueueSeed.err == nil {
				buildQueueSeed.err = rmErr
			}
		}()

		oneFiles := buildMinimalStudioDesign([]string{"alpha"})
		modInput := maps.Clone(oneFiles)
		modInput["go.mod"] = "module example.com/studiobuild\n\ngo 1.24\n\nrequire (\n" +
			"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
			"\tgithub.com/kr/text " + testmodule.KRTextVersion + "\n" +
			"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
			"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
			"\tgoa.design/model " + testmodule.HighbayVersion(t, "goa.design/model") + "\n" +
			")\n"
		tidied := testmodule.Tidy(t, modInput)
		buildQueueSeed.goMod = tidied["go.mod"]
		goSum := tidied["go.sum"]

		evalGoMod := "module example.com/studiobuild/eval\n\ngo 1.24\n\nrequire (\n" +
			"\tgithub.com/kr/text " + testmodule.KRTextVersion + "\n" +
			"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
			"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
			")\n"
		evalTidied := testmodule.Tidy(t, map[string]string{
			"go.mod":           evalGoMod,
			"design/design.go": "package design\n\nimport (\n\t_ \"goa.design/goa-ai/dsl\"\n\t. \"goa.design/goa/v3/dsl\"\n)\n\nvar _ = API(\"studiobuild_eval\", func() {})\n",
		})

		starterFiles := map[string]string{
			"go.mod":                buildQueueSeed.goMod,
			"go.sum":                goSum,
			"eval/go.mod":           evalTidied["go.mod"],
			"eval/go.sum":           evalTidied["go.sum"],
			"eval/design/design.go": "package design\n",
		}
		for rel, content := range starterFiles {
			full := filepath.Join(tmpDir, filepath.FromSlash(rel))
			if mkErr := os.MkdirAll(filepath.Dir(full), 0o700); mkErr != nil {
				buildQueueSeed.err = mkErr
				return
			}
			if wErr := os.WriteFile(full, []byte(content), 0o600); wErr != nil {
				buildQueueSeed.err = wErr
				return
			}
		}
		productionBuildGit(t, tmpDir, "init", "-b", "main")
		productionBuildGit(t, tmpDir, "add", ".")
		productionBuildGit(t, tmpDir, "commit", "-m", "Initial starter layout")
		buildQueueSeed.entries, buildQueueSeed.err = snapshotFixtureTree(tmpDir)
		if buildQueueSeed.err != nil {
			return
		}

		ev, evErr := designeval.NewEvaluatorWithCache(tmpDir, cacheDir)
		if evErr != nil {
			buildQueueSeed.err = evErr
			return
		}
		defer func() {
			if cErr := ev.Close(); cErr != nil && buildQueueSeed.err == nil {
				buildQueueSeed.err = cErr
			}
		}()
		manifests := map[string]string{"go.mod": buildQueueSeed.goMod, "go.sum": goSum}
		buildQueueSeed.files = oneFiles
		buildQueueSeed.eval, buildQueueSeed.err = ev.EvaluateSystem(context.Background(), oneFiles, manifests)
		if buildQueueSeed.err != nil {
			return
		}
		buildQueueSeed.deps = maps.Clone(buildQueueSeed.eval.DesignDeps)
		genInput := map[string]string{
			"go.mod": buildQueueSeed.goMod,
			"go.sum": goSum,
		}
		for k, v := range oneFiles {
			if strings.HasSuffix(k, ".go") {
				genInput[k] = v
			}
		}
		buildQueueSeed.generated, buildQueueSeed.err = ev.Generate(context.Background(), genInput)
		if buildQueueSeed.err != nil {
			return
		}
		buildQueueSeed.ready = true
	})
	require.NoError(t, buildQueueSeed.err)
	require.Truef(t, buildQueueSeed.ready, "build queue seed setup failed in %s", buildQueueSeed.owner)
}

// cloneQueueSeedGenerated returns a deep copy of the seed's generated g0 files.
func cloneQueueSeedGenerated(_ context.Context, _ map[string]string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(buildQueueSeed.generated))
	for k, v := range buildQueueSeed.generated {
		out[k] = append([]byte(nil), v...)
	}
	return out, nil
}

// newBuildQueueHarness creates a paused one-service Studio repository and
// ControlPlane backed by the shared compiler cache and returns its options.
func newBuildQueueHarness(t *testing.T, configure ...func(*Options)) (string, Options, *ControlPlane) {
	t.Helper()
	initBuildQueueSeed(t)
	baseDir := realTempDir(t)
	repo := filepath.Join(baseDir, "repo")
	require.NoError(t, materializeFixtureTree(repo, buildQueueSeed.entries))
	productionBuildGit(t, repo, "config", "user.name", "Responder")
	productionBuildGit(t, repo, "config", "user.email", studioOwner)

	baseFixture := &teamServiceFixture{}
	tracker := &studioTeamTracker{teamServiceFixture: baseFixture}
	baseFixture.register = func(_ context.Context, folders BuildFolders) error {
		tracker.mu.Lock()
		tracker.registered = folders
		tracker.mu.Unlock()

		baseFixture.mu.Lock()
		defer baseFixture.mu.Unlock()
		var roles []*genhighbay.TeamRoleState
		switch f := folders.(type) {
		case SliceBuilders:
			for _, b := range f.Builders {
				handle := "builder"
				if b.Slot > 0 {
					handle = fmt.Sprintf("builder-%d", b.Slot)
				}
				svc := b.ServiceKey
				roles = append(roles, &genhighbay.TeamRoleState{
					Role:       "builder",
					Handle:     handle,
					ServiceKey: &svc,
				})
			}
			if f.TestWriterFolder != "" {
				roles = append(roles, &genhighbay.TeamRoleState{Role: "test_writer", Handle: "tester"})
			}
		case TestWriterOnly:
			roles = append(roles, &genhighbay.TeamRoleState{Role: "test_writer", Handle: "tester"})
		}
		baseFixture.snapshot.Roles = roles
		return nil
	}

	opts := Options{
		CardsDir:      filepath.Join(baseDir, "cards"),
		WorkspaceDir:  repo,
		Team:          &TeamBinding{Owner: studioOwner, Service: tracker},
		Checker:       candidate.NewContainerRunner(),
		CheckHelper:   testCheckHelper(t),
		CheckTimeout:  3 * time.Minute,
		BuildCacheDir: testmodule.CompilerCache(t),
	}
	for _, set := range configure {
		set(&opts)
	}
	cp, err := New(opts)
	require.NoError(t, err)
	cp.studioGenerate = cloneQueueSeedGenerated
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	pauseCtx := asCaller(studioOwner, CallerUser)
	_, err = cp.SetBuildPaused(pauseCtx, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	return repo, opts, cp
}

// proposeQueueChange proposes an evaluated one-service Studio Change Card at
// repo's HEAD commit and leaves it unconfirmed.
func proposeQueueChange(t *testing.T, cp *ControlPlane, repo, changeID string) *genhighbay.ChangeCardResult {
	t.Helper()
	initBuildQueueSeed(t)
	files := maps.Clone(buildQueueSeed.files)
	evaluation := buildQueueSeed.eval
	dependencies := maps.Clone(buildQueueSeed.deps)
	goMod := buildQueueSeed.goMod
	baseCommit := productionBuildGit(t, repo, "rev-parse", "HEAD")

	encoded, err := designSourceFromModuleSnapshot(files)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(encoded))
	digest := hex.EncodeToString(sum[:])

	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	_, committed, err := committedDraftDesign(t.Context(), wsDir)
	require.NoError(t, err)

	canonicalCommitted := make(map[string]string, len(committed))
	for file, text := range committed {
		canonical, cErr := designversion.Canonical(file, text)
		require.NoError(t, cErr)
		canonicalCommitted[file] = canonical
	}

	cp.mu.Lock()
	prov, provExists, provErr := cp.cards.loadMadeFrom()
	if provErr == nil && (!provExists || prov.Start.ProjectCommit != baseCommit || len(prov.Entries) == 0) {
		prov.Write++
		original := make(map[string]string, len(canonicalCommitted))
		entries := make(map[string][]madeFromVersion, len(canonicalCommitted))
		for file, canonical := range canonicalCommitted {
			ver, sErr := cp.cards.saveDesignVersionForPath(file, canonical)
			if sErr != nil {
				provErr = sErr
				break
			}
			original[file] = ver
			entries[file] = []madeFromVersion{{Version: ver, Entered: prov.Write}}
		}
		if provErr == nil {
			prov.Start = madeFromStart{
				Write:          prov.Write,
				ProjectCommit:  baseCommit,
				FolderVersions: original,
				Dropped:        prov.Start.Dropped,
			}
			prov.Entries = entries
			prov.Taken = nil
			prov.Pending = nil
			provErr = cp.cards.saveMadeFrom(prov)
		}
	}
	var snapMadeFrom *madeFromSnapshot
	if provErr == nil {
		snapMadeFrom = cloneMadeFromSnapshot(&madeFromSnapshot{
			Start:   prov.Start,
			Entries: prov.Entries,
		})
	}
	cp.mu.Unlock()
	require.NoError(t, provErr)

	opID := strings.ReplaceAll(changeID, "-", "")
	if len(opID) < 32 {
		opID = (opID + strings.Repeat("a", 32))[:32]
	} else {
		opID = opID[:32]
	}
	key := storyRefreshKey{
		owner:        studioOwner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    evaluation.Outcome,
		snapshotDigest: digest,
		stories:        evaluation.Stories,
		architecture:   &savedArchitecture{DesignDigest: digest, SystemName: "Studio Build System"},
		systemEval:     evaluation,
		files:          decodeFixtureDesign(t, encoded, goMod),
		designDeps:     dependencies,
		madeFrom:       snapMadeFrom,
	}
	cp.storyRefreshMu.Unlock()

	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	card, err := proposeWithBriefFixture(t, cp, guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         changeID,
		Prompt:           "Build " + changeID,
		StoryRefreshOpID: &opID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	return card
}

// confirmQueueChange proposes and confirms an evaluated one-service Studio
// Change Card at repo's HEAD commit.
func confirmQueueChange(t *testing.T, cp *ControlPlane, repo, changeID string) *genhighbay.ChangeCardResult {
	t.Helper()
	card := proposeQueueChange(t, cp, repo, changeID)
	userCtx := asCaller(studioOwner, CallerUser)
	confirmed, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        changeID,
		RequestRevision: card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        card.Examples,
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	return confirmed
}

// openBuildOf returns the change list's open build, or nil.
func openBuildOf(t *testing.T, cp *ControlPlane) *genhighbay.OpenBuildSummary {
	t.Helper()
	list, err := cp.ListChanges(asCaller(studioOwner, CallerUser))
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
	}, 60*time.Second, 20*time.Millisecond)
	return open
}

// awaitQueuedError waits for the runner to record a refusal on changeID.
func awaitQueuedError(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.QueuedBuildItem {
	t.Helper()
	var entry *genhighbay.QueuedBuildItem
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		list, err := cp.ListChanges(asCaller(studioOwner, CallerUser))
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
	}, 60*time.Second, 20*time.Millisecond)
	return entry
}

// awaitSignal waits for the runner to close reached, which a test's identity
// check does when the runner's start gets to it; what names that moment in
// the failure.
func awaitSignal(t *testing.T, reached <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(60 * time.Second):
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
		case <-time.After(60 * time.Second):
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
