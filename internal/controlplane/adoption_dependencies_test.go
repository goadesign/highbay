// This file tests how a saved dependency check resumes after its server
// stopped, and what it saves when its Go commands were never confirmed stopped.
package controlplane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// savedDependencyCheck is a project server with a dependency check saved as
// checking for its checkout, as an earlier run of the server left it.
type savedDependencyCheck struct {
	cp      *ControlPlane
	user    context.Context
	repo    string
	insp    repoclass.Inspection
	target  adoptionTarget
	pending adoptionDependencies
	// dir is the pending check's operation folder.
	dir string
}

// TestSavedDependencyCheckResumesOnlyWhenItsGoCommandsStopped covers a check
// an earlier run of the server left checking. While a helper from that run
// still holds the check's folder, the check keeps its slot and shows as
// running; once the helper exits, the saved request starts the check afresh.
// A folder whose Go commands were never confirmed stopped saves
// cleanup_failed without starting Go, and only the person's retry clears it.
func TestSavedDependencyCheckResumesOnlyWhenItsGoCommandsStopped(t *testing.T) {
	t.Run("a helper still holds the folder", func(t *testing.T) {
		s := newSavedDependencyCheck(t, testCheckHelper(t))
		// The resumed check runs the controlled Go, set after the fixture
		// resolved its module with the developer's.
		_, bin := newFakeEvaluatorGo(t)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		require.NoError(t, os.Mkdir(s.dir, 0o700))
		fd, err := unix.Open(s.dir, openDirFlags, 0)
		require.NoError(t, err)
		require.NoError(t, unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB))
		require.NoError(t, s.claim())

		s.cp.mu.RLock()
		active := s.cp.activeAdoptionBaseline
		s.cp.mu.RUnlock()
		assert.Equal(t, s.pending.OpID, active)
		saved := s.load(t)
		assert.Equal(t, s.pending, *saved.Dependencies)
		assert.EqualValues(t, "checking_design_dependencies",
			s.cp.adoptionForDesign(s.insp, s.target, saved, active).NextAction)
		// A request saved meanwhile waits for the held check.
		brief, err := s.cp.StartRepositoryBrief(s.user, &genhighbay.StartRepositoryBriefPayload{
			SubmissionKey: "5c1d6e0b-2f9e-4a37-9d63-2b0f61c4a8e1", Commit: s.target.Commit,
			Brief: "Add an order lookup.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			Attachments: []*genhighbay.TeamMessageAttachment{},
		})
		require.NoError(t, err)
		assert.EqualValues(t, "queued", brief.Delivery.State)

		// The earlier helper exits.
		require.NoError(t, unix.Close(fd))
		s.cp.work.wait(checkWork)
		resumed := s.load(t).Dependencies
		require.NotNil(t, resumed)
		assert.NotEqual(t, s.pending.OpID, resumed.OpID, "the request starts the check afresh")
		assert.Equal(t, "failed", resumed.State, "the controlled Go cannot list the module graph")
		assert.Equal(t, "Highbay could not resolve the committed design dependencies. Check go.mod and go.sum, then retry.",
			resumed.Message)
	})
	t.Run("the folder never confirmed its Go commands stopped", func(t *testing.T) {
		s := newSavedDependencyCheck(t, func() *exec.Cmd {
			t.Error("the check started a helper while its earlier Go commands may still run")
			return exec.Command("false")
		})
		require.NoError(t, os.Mkdir(s.dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(s.dir, activeCheckFile), nil, 0o600))
		require.NoError(t, s.claim())
		s.cp.work.wait(checkWork)

		saved := s.load(t)
		stuck := s.pending
		stuck.State, stuck.Message = "cleanup_failed", unconfirmedStopMessage("dependency check")
		assert.Equal(t, stuck, *saved.Dependencies)
		adoption := s.cp.adoptionForDesign(s.insp, s.target, saved, "")
		assert.EqualValues(t, "retry_design_dependencies", adoption.NextAction)
		require.NotNil(t, adoption.DependencyCheckFailure)
		assert.Equal(t, stuck.Message, *adoption.DependencyCheckFailure)
		assert.Equal(t, firstUseWaits, s.cp.nextFirstUseStep(adoption, saved, s.target, true))
		// Another restart leaves it for the person.
		require.NoError(t, s.claim())
		assert.Equal(t, stuck, *s.load(t).Dependencies)

		s.cp.mu.Lock()
		err := s.cp.acceptDesignCheckRetry(&briefDelivery{DesignTarget: &s.target})
		s.cp.mu.Unlock()
		require.NoError(t, err)
		assert.Nil(t, s.load(t).Dependencies, "the person's retry clears the check")
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile), "the folder stays for the person to verify")
	})
}

// TestDependencyCheckWhoseGoCommandsMayStillRunWaitsForThePerson verifies
// that a check whose helper ended while the check's folder still says its Go
// commands may be running saves cleanup_failed, even while the server shuts
// down or after the checkout moved, so no later run starts it on its own.
func TestDependencyCheckWhoseGoCommandsMayStillRunWaitsForThePerson(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, s savedDependencyCheck)
	}{
		{name: "while serving", before: func(*testing.T, savedDependencyCheck) {}},
		{name: "while the server shuts down", before: func(_ *testing.T, s savedDependencyCheck) { s.cp.cancelServer() }},
		{name: "after the checkout moved", before: func(t *testing.T, s savedDependencyCheck) {
			adoptionTestGit(t, s.repo, "commit", "--allow-empty", "-m", "Advance while checking dependencies")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The helper marks the operation's Go commands as started and
			// exits without a result, as a helper killed mid-check does.
			script := filepath.Join(realTempDir(t), "check-run")
			s := newSavedDependencyCheck(t, func() *exec.Cmd { return exec.Command(script) })
			require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n: > "+
				shellQuoteForTest(filepath.Join(s.dir, activeCheckFile))+"\nexit 1\n"), 0o700))
			s.cp.mu.Lock()
			s.cp.activeAdoptionBaseline = s.pending.OpID
			s.cp.mu.Unlock()
			tc.before(t, s)

			require.NoError(t, s.cp.finishAdoptionDependencyCheck(s.user, s.insp, s.pending))
			stuck := s.pending
			stuck.State, stuck.Message = "cleanup_failed", unconfirmedStopMessage("dependency check")
			assert.Equal(t, stuck, *s.load(t).Dependencies)
			s.cp.mu.RLock()
			assert.Empty(t, s.cp.activeAdoptionBaseline)
			s.cp.mu.RUnlock()
			assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
		})
	}
}

// TestDependencyCheckReadsOnlyTheVerifiedRepository verifies that the check
// refuses a Git root path that no longer contains the checkout's verified
// folder, as when another repository replaced the path after inspection.
func TestDependencyCheckReadsOnlyTheVerifiedRepository(t *testing.T) {
	s := newSavedDependencyCheck(t, func() *exec.Cmd {
		t.Error("the check started a helper on another repository")
		return exec.Command("false")
	})
	replaced := s.insp
	replaced.GitRoot = newCommittedDesignModule(t)
	op := &checkOperation{grantFD: -1, workspaceFD: -1}
	err := s.cp.openCheckedRepository(op, replaced, s.target)
	require.NoError(t, op.closeLive())
	assert.ErrorIs(t, err, ErrWorkspaceReplaced)
}

// newSavedDependencyCheck starts a project server with helper as its check
// helper on a committed design module, and saves a dependency check for its
// checkout as checking, without starting it.
func newSavedDependencyCheck(t *testing.T, helper CheckHelper) savedDependencyCheck {
	t.Helper()
	repo := newCommittedDesignModule(t)
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	cp := newControlPlane(t, Options{
		WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: helper, CheckTimeout: time.Minute,
	})
	insp, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	pending := adoptionDependencies{Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "checking"}
	adoption, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	adoption.Dependencies = &pending
	require.NoError(t, cp.cards.saveAdoption(adoption))
	return savedDependencyCheck{
		cp: cp, user: user, repo: repo, insp: insp, target: target, pending: pending,
		dir: filepath.Join(cp.checkWorkDir, pending.OpID),
	}
}

// claim takes the request's dependency step as a restart does, under the
// workspace read lock and the card lock.
func (s savedDependencyCheck) claim() error {
	s.cp.workspaceMu.RLock()
	defer s.cp.workspaceMu.RUnlock()
	s.cp.mu.Lock()
	defer s.cp.mu.Unlock()
	return s.cp.claimAdoptionDependencyCheck(s.user, s.insp, s.target)
}

// load reads the saved adoption.
func (s savedDependencyCheck) load(t *testing.T) savedAdoption {
	t.Helper()
	saved, err := s.cp.cards.loadAdoption()
	require.NoError(t, err)
	return saved
}
