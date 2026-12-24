// This file tests a baseline whose verdict waits until Highbay verifies that
// the check's temporary files are removed.
package controlplane

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
		cp     *ControlPlane
		opts   Options
		owner  context.Context
		commit genhighbay.RepositoryCommit
		// parent is the folder that holds every check's temporary folder.
		parent string
		mu     sync.Mutex
		fault  string
	}
)

// TestHeldBaselineVerdictWaitsForItsCleanup runs baseline tests that pass
// while the helper cannot remove their temporary folder because another
// folder took its name. The verdict is saved as cleanup_pending with the
// passing verdict, the shared check slot is free, and Test this commit
// returns the hold without starting tests. A retry while the other folder
// keeps the name is refused and keeps the hold, and so does a server start;
// a reset preview lists the check as unconfirmed. Once the check's own folder
// is back at its name, the owner's retry, or the next server start after a
// reset preview verified the removal, uses the verdict and leaves no receipt.
func TestHeldBaselineVerdictWaitsForItsCleanup(t *testing.T) {
	t.Parallel()
	for _, settle := range []string{"the owner's retry", "a server start after a reset preview"} {
		t.Run(settle, func(t *testing.T) {
			t.Parallel()
			h := newHeldBaseline(t, checkScratchFaultReplaced)
			accepted, err := h.cp.RunBaselineCheck(h.owner, &genhighbay.RunBaselineCheckPayload{Commit: h.commit})
			require.NoError(t, err)
			settleChecks(t, h.cp)
			opDir := filepath.Join(h.cp.checkWorkDir, accepted.OpID)
			shown := h.view(t)
			assert.EqualValues(t, "retry_check_cleanup", shown.NextAction)
			require.NotNil(t, shown.Baseline)
			assert.Equal(t, "cleanup_pending", shown.Baseline.State)
			assert.Equal(t, new(genhighbay.BaselineVerdict("passed")), shown.Baseline.Verdict)
			assert.Empty(t, h.slot(), "a held verdict leaves the check slot free")
			assert.FileExists(t, filepath.Join(opDir, checkHeldFile))

			again, err := h.cp.RunBaselineCheck(h.owner, &genhighbay.RunBaselineCheckPayload{Commit: h.commit})
			require.NoError(t, err)
			assert.Equal(t, accepted.OpID, again.OpID, "Test this commit returns the hold")
			assert.Equal(t, "cleanup_pending", again.State)
			_, err = h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
			assertRefusalSays(t, err, "unprocessable", "Highbay couldn't confirm that the folder")
			h.restart(t)
			assert.Equal(t, "cleanup_pending", h.view(t).Baseline.State, "a start keeps a hold it cannot verify")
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
			for _, receipt := range checkReceiptFiles[claimedCheckReceipt:] {
				assert.NoFileExists(t, filepath.Join(opDir, receipt), "a used verdict leaves no receipt")
			}
			_, err = h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
			assertRefusalSays(t, err, "conflict", "The baseline check or selected commit changed")
		})
	}
}

// TestUnverifiedBaselineNeedsAFreshCheck runs baseline tests that pass while
// their temporary folder moves away with nothing left at its name. Nothing
// can verify its removal, so the verdict is saved as cleanup_unverified, a
// retry is refused, and only a fresh check replaces it. The fresh check keeps
// the earlier check's receipt, which a reset preview still lists.
func TestUnverifiedBaselineNeedsAFreshCheck(t *testing.T) {
	t.Parallel()
	h := newHeldBaseline(t, checkScratchFaultMoved)
	accepted, err := h.cp.RunBaselineCheck(h.owner, &genhighbay.RunBaselineCheckPayload{Commit: h.commit})
	require.NoError(t, err)
	settleChecks(t, h.cp)
	shown := h.view(t)
	assert.EqualValues(t, "rerun_baseline", shown.NextAction)
	require.NotNil(t, shown.Baseline)
	assert.Equal(t, "cleanup_unverified", shown.Baseline.State)
	assert.Equal(t, new(genhighbay.BaselineVerdict("passed")), shown.Baseline.Verdict)
	assert.Empty(t, h.slot())
	_, err = h.cp.RetryCheckCleanup(h.owner, &genhighbay.RetryCheckCleanupPayload{OpID: accepted.OpID})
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
	assert.FileExists(t, filepath.Join(h.cp.checkWorkDir, accepted.OpID, checkHeldFile))
	found, err := RecoverCheckOperations(h.cp.cards.dir)
	require.NoError(t, err)
	assert.Equal(t, []string{accepted.OpID}, found.Unconfirmed)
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
		owner:  WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser}),
		commit: genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")),
		fault:  fault,
	}
	start := newFakeCheckGo(t).checkHelper(t)
	h.opts = Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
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
	shown, err := h.cp.readWorkspaceAdoption(h.owner)
	require.NoError(t, err)
	return shown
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
