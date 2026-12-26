// This file tests a baseline whose verdict waits until Highbay verifies that
// the check's temporary files are removed.
package controlplane

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
)

type (
	// heldBaseline is a project server whose baseline helper fails to remove
	// the check's temporary folder in the way fault names.
	heldBaseline struct {
		cp        *ControlPlane
		opts      Options
		owner     context.Context
		architect context.Context
		commit    genhighbay.RepositoryCommit
		// goTests is the Go command every check helper runs.
		goTests *fakeCheckGo
		// team records the Architect's notices across server starts.
		team *firstNoticeSignal
		// parent is the folder that holds every check's temporary folder.
		parent string
		mu     sync.Mutex
		fault  string
	}

	// firstNoticeSignal is a team whose first closes once the Architect
	// received a request's first notice.
	firstNoticeSignal struct {
		*teamServiceFixture
		once  sync.Once
		first chan struct{}
	}
)

// TestHeldBaselineVerdictWaitsForItsCleanup saves the owner's request, whose
// baseline tests pass while the helper cannot remove their temporary folder
// because another folder took its name. The Architect has the request from
// its first notice. The verdict is saved as cleanup_pending with the passing
// verdict, the shared check slot is free, the Architect is told to wait for
// the person's retry, and Test this commit returns the hold without starting
// tests. A retry while the other folder keeps the name is refused and keeps
// the hold, and so does a server start; a reset preview lists the check as
// unconfirmed. Once the check's own folder is back at its name, the owner's
// retry, or the next server start after a reset preview verified the
// removal, uses the verdict, tells the Architect once that the checks passed
// and leaves no receipt. A later start tells it nothing again.
func TestHeldBaselineVerdictWaitsForItsCleanup(t *testing.T) {
	t.Parallel()
	for _, settle := range []string{"the owner's retry", "a server start after a reset preview"} {
		t.Run(settle, func(t *testing.T) {
			t.Parallel()
			h := newHeldBaseline(t, checkScratchFaultReplaced)
			request := h.saveRequest(t)
			settleChecks(t, h.cp)
			shown := h.view(t)
			assert.EqualValues(t, "retry_check_cleanup", shown.NextAction)
			require.NotNil(t, shown.Baseline)
			accepted := shown.Baseline
			opDir := filepath.Join(h.cp.checkWorkDir, accepted.OpID)
			assert.Equal(t, "cleanup_pending", shown.Baseline.State)
			assert.Equal(t, new(genhighbay.BaselineVerdict("passed")), shown.Baseline.Verdict)
			assert.Empty(t, h.slot(), "a held verdict leaves the check slot free")
			assert.FileExists(t, filepath.Join(opDir, checkHeldFile))
			first := []string{"wake:" + request}
			assert.Equal(t, first, h.wakes(request), "a held verdict tells the Architect nothing")
			assert.EqualValues(t, "retry_check_cleanup", h.architectWait(t, request))

			again, err := h.cp.RunBaselineCheck(h.owner, &genhighbay.RunBaselineCheckPayload{Commit: h.commit})
			require.NoError(t, err)
			assert.Equal(t, accepted.OpID, again.OpID, "Test this commit returns the hold")
			assert.Equal(t, "cleanup_pending", again.State)
			_, err = h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
			assertRefusalSays(t, err, "unprocessable", "Highbay couldn't confirm that the folder")
			h.restart(t)
			assert.Equal(t, "cleanup_pending", h.view(t).Baseline.State, "a start keeps a hold it cannot verify")
			assert.Equal(t, first, h.wakes(request))
			found, err := RecoverCheckOperations(h.cp.cards.dir)
			require.NoError(t, err)
			assert.Equal(t, []string{accepted.OpID}, found.Unconfirmed)
			assert.Empty(t, found.Kept)

			scratch := filepath.Join(h.parent, checkScratchLeaf(accepted.OpID))
			require.NoError(t, os.RemoveAll(scratch))
			require.NoError(t, os.Rename(scratch+checkScratchMovedSuffix, scratch))
			var settled *genhighbay.BaselineCheck
			if settle == "the owner's retry" {
				settled, err = h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
				require.NoError(t, err)
			} else {
				require.NoError(t, h.cp.Close())
				found, err = RecoverCheckOperations(h.cp.cards.dir)
				require.NoError(t, err)
				assert.Equal(t, CheckOperations{}, found, "the preview verifies the removal")
				assert.NoDirExists(t, scratch)
				assert.FileExists(t, filepath.Join(opDir, checkRemovedFile), "a project caller keeps the proof")
				h.cp = newControlPlane(t, h.opts)
				settleChecks(t, h.cp)
				settled = h.view(t).Baseline
			}
			settleChecks(t, h.cp)
			require.NotNil(t, settled)
			assert.Equal(t, "passed", settled.State)
			assert.Nil(t, settled.Verdict)
			shown = h.view(t)
			assert.Equal(t, settled, shown.Baseline)
			assert.NotEqual(t, genhighbay.WorkspaceNextAction("retry_check_cleanup"), shown.NextAction)
			assert.NoDirExists(t, scratch)
			ready := []string{"wake:" + request, "wake-brief-ready:" + request}
			assert.Equal(t, ready, h.wakes(request), "the used verdict tells the waiting Architect once")
			_, continues := h.architectStep(t, request).Action.AsContinueDesign()
			assert.True(t, continues, "the Architect continues the design")
			for _, receipt := range checkReceiptFiles[claimedCheckReceipt:] {
				assert.NoFileExists(t, filepath.Join(opDir, receipt), "a used verdict leaves no receipt")
			}
			_, err = h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
			assertRefusalSays(t, err, "conflict", "The baseline check or selected commit changed")
			h.restart(t)
			assert.Equal(t, ready, h.wakes(request), "a later start tells the Architect nothing again")
		})
	}
}

// TestUnverifiedBaselineNeedsAFreshCheck saves the owner's request, whose
// baseline tests pass while their temporary folder moves away with nothing
// left at its name. Nothing can verify its removal, so the verdict is saved
// as cleanup_unverified, the Architect is told to wait for the person's fresh
// check, a retry is refused, and only a fresh check replaces the hold. Its
// pass tells the Architect once that the checks passed, and a later start
// tells it nothing again. The fresh check keeps the earlier check's receipt,
// which a reset preview still lists.
func TestUnverifiedBaselineNeedsAFreshCheck(t *testing.T) {
	t.Parallel()
	h := newHeldBaseline(t, checkScratchFaultMoved)
	request := h.saveRequest(t)
	settleChecks(t, h.cp)
	shown := h.view(t)
	assert.EqualValues(t, "rerun_baseline", shown.NextAction)
	require.NotNil(t, shown.Baseline)
	accepted := shown.Baseline
	assert.Equal(t, "cleanup_unverified", shown.Baseline.State)
	assert.Equal(t, new(genhighbay.BaselineVerdict("passed")), shown.Baseline.Verdict)
	assert.Empty(t, h.slot())
	assert.Equal(t, []string{"wake:" + request}, h.wakes(request), "a held verdict tells the Architect nothing")
	assert.EqualValues(t, "rerun_baseline", h.architectWait(t, request))
	_, err := h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
	assertRefusalSays(t, err, "conflict", "The baseline check or selected commit changed")

	h.setFault("")
	fresh, err := h.cp.RerunBaselineCheck(h.owner, &genhighbay.RerunBaselineCheckPayload{OpID: accepted.OpID})
	require.NoError(t, err)
	assert.NotEqual(t, accepted.OpID, fresh.OpID)
	settleChecks(t, h.cp)
	shown = h.view(t)
	require.NotNil(t, shown.Baseline)
	assert.Equal(t, fresh.OpID, shown.Baseline.OpID)
	assert.Equal(t, "passed", shown.Baseline.State)
	assert.Nil(t, shown.PreviousBaseline, "a hold is no earlier failure")
	ready := []string{"wake:" + request, "wake-brief-ready:" + request}
	assert.Equal(t, ready, h.wakes(request), "the fresh check's pass tells the waiting Architect once")
	h.restart(t)
	assert.Equal(t, ready, h.wakes(request), "a later start tells the Architect nothing again")
	assert.FileExists(t, filepath.Join(h.cp.checkWorkDir, accepted.OpID, checkHeldFile))
	found, err := RecoverCheckOperations(h.cp.cards.dir)
	require.NoError(t, err)
	assert.Equal(t, []string{accepted.OpID}, found.Unconfirmed)
}

// TestRetryCleanupWaitsForShutdownAdmission refuses an owner whose retry
// reaches the workspace lock before shutdown but cannot enter until afterward.
// The verified scratch and saved hold remain available to the next server.
func TestRetryCleanupWaitsForShutdownAdmission(t *testing.T) {
	h := newHeldBaseline(t, checkScratchFaultReplaced)
	h.saveRequest(t)
	settleChecks(t, h.cp)
	baseline := h.view(t).Baseline
	require.NotNil(t, baseline)
	require.Equal(t, "cleanup_pending", baseline.State)
	scratch := filepath.Join(h.parent, checkScratchLeaf(baseline.OpID))
	require.NoError(t, os.RemoveAll(scratch))
	require.NoError(t, os.Rename(scratch+checkScratchMovedSuffix, scratch))
	reply := make(chan error, 1)
	func() {
		h.cp.workspaceMu.Lock()
		defer h.cp.workspaceMu.Unlock()
		defer h.cp.cancelServer()
		go func() {
			_, err := h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: baseline.OpID})
			reply <- err
		}()

		// Wait for the specific retry to block on RLock before canceling,
		// so a shutdown check preceding that lock has already passed.
		stack := make([]byte, 128*1024)
		require.Eventually(t, func() bool {
			n := runtime.Stack(stack, true)
			for _, goroutine := range strings.Split(string(stack[:n]), "\n\n") {
				if strings.Contains(goroutine, "TestRetryCleanupWaitsForShutdownAdmission.") &&
					strings.Contains(goroutine, "sync.(*RWMutex).RLock") &&
					strings.Contains(goroutine, "(*ControlPlane).RetryCheckCleanup") {
					return true
				}
			}
			return false
		}, 5*time.Second, 5*time.Millisecond)
	}()
	select {
	case err := <-reply:
		assertRefusalSays(t, err, "unavailable", "the project server is shutting down")
	case <-time.After(5 * time.Second):
		t.Fatal("the retry did not return after shutdown")
	}
	saved, err := h.cp.cards.loadAdoption()
	require.NoError(t, err)
	assert.Equal(t, baseline, saved.Baseline)
	assert.DirExists(t, scratch)
	assert.FileExists(t, filepath.Join(h.cp.checkWorkDir, baseline.OpID, checkHeldFile))
}

// newHeldBaseline starts a project server on a committed Go module whose
// check helper fails to remove each check's temporary folder in the way
// fault names. It skips on a host without a short temporary folder on the
// data volume, where the check claims no folder outside its operation.
func newHeldBaseline(t *testing.T, fault string) *heldBaseline {
	t.Helper()
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":  "module example.com/shop\n\ngo 1.27\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	team := testTeamBinding()
	h := &heldBaseline{
		owner:     WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser}),
		architect: WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "architect", Kind: CallerGuide}),
		commit:    genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")),
		goTests:   newFakeCheckGo(t),
		team: &firstNoticeSignal{
			teamServiceFixture: team.Service.(*teamServiceFixture), first: make(chan struct{}),
		},
		fault: fault,
	}
	start := h.goTests.checkHelper(t)
	h.opts = Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: team.Owner, Service: h.team},
		ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: func() *exec.Cmd {
			cmd := start()
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.fault != "" {
				cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+h.fault)
			}
			return cmd
		},
		CheckTimeout: time.Minute, checkRecoveryRetry: 10 * time.Millisecond,
	}
	h.cp = newControlPlane(t, h.opts)
	parent, err := abspath.Eval(tempLinkRoot)
	require.NoError(t, err)
	h.parent = parent
	probe := &checkOperation{id: newOperationID()}
	probe.dir = filepath.Join(h.cp.checkWorkDir, probe.id)
	require.NoError(t, os.MkdirAll(h.cp.checkWorkDir, 0o700))
	lock, err := lockNewOperationDir(probe.dir)
	require.NoError(t, err)
	require.NoError(t, probe.prepareScratch(lock, ""))
	claimed := probe.scratchDir != ""
	require.NoError(t, discardUnstartedCheck(lock))
	require.NoError(t, os.RemoveAll(probe.dir))
	if !claimed {
		t.Skip("the test host has no short executable directory on the data volume")
	}
	t.Cleanup(func() {
		for _, entry := range h.leftovers(t) {
			assert.NoError(t, os.RemoveAll(entry))
		}
	})
	return h
}

// view reads the owner's Discover state.
func (h *heldBaseline) view(t *testing.T) *genhighbay.WorkspaceAdoption {
	t.Helper()
	reading, err := h.cp.readWorkspaceAdoption(h.owner)
	shown := reading.adoption
	require.NoError(t, err)
	return shown
}

// saveRequest saves the owner's request on the commit and returns its change
// ID. The request admits the baseline, whose tests wait until the Architect
// received the request's first notice, which Highbay sends while the
// request's checks run.
func (h *heldBaseline) saveRequest(t *testing.T) string {
	t.Helper()
	h.goTests.setBeforeRun(func(ctx context.Context, command string) {
		if command != "test" {
			return
		}
		select {
		case <-h.team.first:
		case <-ctx.Done():
		}
	})
	saved, err := h.cp.StartRepositoryBrief(h.owner, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "8e2b4f6a-1c3d-4e5f-9a7b-0c1d2e3f4a5b", Commit: h.commit,
		Brief: "Add a readiness endpoint.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		Service:     genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	return saved.ChangeID
}

// architectStep reads the step the Architect is given for the request
// changeID.
func (h *heldBaseline) architectStep(t *testing.T, changeID string) *genhighbay.BriefNextActionOutcome {
	t.Helper()
	opened, err := h.cp.GetBrief(h.architect, &genhighbay.GetBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	require.NotNil(t, opened.NextAction)
	return opened.NextAction
}

// architectWait reads the Discover step the Architect is told to wait for
// the person to take for the request changeID.
func (h *heldBaseline) architectWait(t *testing.T, changeID string) genhighbay.WorkspaceNextAction {
	t.Helper()
	step := h.architectStep(t, changeID)
	assert.Equal(t, "person", step.Actor)
	wait, ok := step.Action.AsWorkspace()
	require.True(t, ok, "the Architect waits for the person")
	return wait.Action
}

// wakes lists the notices the Architect received for the request changeID,
// across server starts.
func (h *heldBaseline) wakes(changeID string) []string {
	var wakes []string
	for _, call := range h.team.recorded() {
		if strings.HasPrefix(call, "wake") && strings.HasSuffix(call, ":"+changeID) {
			wakes = append(wakes, call)
		}
	}
	return wakes
}

// slot reads the operation that holds the shared check slot.
func (h *heldBaseline) slot() string {
	h.cp.mu.RLock()
	defer h.cp.mu.RUnlock()
	return h.cp.activeAdoptionBaseline
}

// setFault changes how the helpers started from now on fail their cleanup;
// an empty fault lets them remove their files.
func (h *heldBaseline) setFault(fault string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fault = fault
}

// restart closes the project server and starts another on the same state.
func (h *heldBaseline) restart(t *testing.T) {
	t.Helper()
	require.NoError(t, h.cp.Close())
	h.cp = newControlPlane(t, h.opts)
	settleChecks(t, h.cp)
}

// leftovers lists the temporary folders the faults left for this server's
// checks, so the test removes them.
func (h *heldBaseline) leftovers(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(h.cp.checkWorkDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var paths []string
	for _, entry := range entries {
		leaf := filepath.Join(h.parent, checkScratchLeaf(entry.Name()))
		paths = append(paths, leaf, leaf+checkScratchMovedSuffix)
	}
	return paths
}

// WakeArchitect records the notice, then reports a request's first notice.
func (f *firstNoticeSignal) WakeArchitect(
	ctx context.Context, notice ArchitectNotice, adoption *genhighbay.WorkspaceAdoption,
) error {
	err := f.teamServiceFixture.WakeArchitect(ctx, notice, adoption)
	if notice.Task.Kind == ArchitectBrief {
		f.once.Do(func() { close(f.first) })
	}
	return err
}
