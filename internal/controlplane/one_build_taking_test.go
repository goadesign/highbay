// This file checks which durable verification runs finish one build start.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOneBuildSelectsTheNewestMatchingPassedRun exercises the real run reader,
// including passes hidden by a newer failure and the exact start boundary.
func TestOneBuildSelectsTheNewestMatchingPassedRun(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	// Named fixture records keep the scenarios readable without depending on
	// the run writer's report representation.
	type savedRun struct {
		id, owner, revision string
		after               time.Duration
		passed              bool
	}
	scenarios := []struct {
		name string
		runs []savedRun
		want string
	}{
		{name: "no runs"},
		{name: "pass before restart does not count", runs: []savedRun{{id: "a", after: -time.Nanosecond, passed: true}}},
		{name: "pass at exact start counts", runs: []savedRun{{id: "a", passed: true}}, want: "a"},
		{name: "later failure preserves pass", runs: []savedRun{{id: "a", passed: true}, {id: "b", after: time.Second}}, want: "a"},
		{name: "newest pass wins", runs: []savedRun{{id: "a", passed: true}, {id: "b", after: time.Second, passed: true}}, want: "b"},
		{name: "another revision does not count", runs: []savedRun{{id: "a", revision: "other", passed: true}}},
		{name: "another owner does not count", runs: []savedRun{{id: "a", owner: "bob@example.com", passed: true}}},
		{name: "equal time uses stable run order", runs: []savedRun{{id: "b", passed: true}, {id: "a", passed: true}}, want: "a"},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			runs := t.TempDir()
			cp := newBuildControlPlane(t, Options{RunsDir: runs})
			card := buildableChange(t, cp, "x")
			saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
			saved.StartedAt = start
			cp.mu.RLock()
			story, err := cp.acceptedVerificationStory(saved, saved.newestAcceptedTarget(), nil)
			cp.mu.RUnlock()
			require.NoError(t, err)
			for _, fixture := range tc.runs {
				snapshot := *card
				owner := "alice@example.com"
				if fixture.owner != "" {
					owner = fixture.owner
				}
				if fixture.revision != "" {
					snapshot.RequestRevision = fixture.revision
				}
				writeListedRunAt(t, runs, owner, &snapshot, strings.Repeat(fixture.id, 32),
					start.Add(fixture.after), fixture.passed, strings.Repeat("1", 40), story)
			}
			got, err := cp.newestPassedBuild(t.Context(), "alice@example.com", saved)
			require.NoError(t, err)
			if tc.want == "" {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, strings.Repeat(tc.want, 32), got.Request.RunID)
		})
	}
}

// TestOneBuildDoesNotTreatUnreadableEvidenceAsUnfinished ensures a damaged
// matching run fails the read instead of silently allowing a replacement.
func TestOneBuildDoesNotTreatUnreadableEvidenceAsUnfinished(t *testing.T) {
	t.Parallel()
	runs := t.TempDir()
	cp := newBuildControlPlane(t, Options{RunsDir: runs})
	card := buildableChange(t, cp, "x")
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	cp.mu.RLock()
	story, err := cp.acceptedVerificationStory(saved, saved.newestAcceptedTarget(), nil)
	cp.mu.RUnlock()
	require.NoError(t, err)
	id := strings.Repeat("a", 32)
	writeListedRunAt(t, runs, "alice@example.com", card, id, saved.StartedAt, true, strings.Repeat("1", 40), story)
	require.NoError(t, os.WriteFile(filepath.Join(runs, id, "result.json"), []byte("{"), 0o600))
	got, err := cp.newestPassedBuild(t.Context(), "alice@example.com", saved)
	assert.Error(t, err)
	assert.Nil(t, got)

	// The listing still answers: this change is marked verification_
	// unreadable with no latest run instead of refusing the whole list,
	// while the single-change readers above refuse.
	list, err := cp.ListChanges(asCaller("alice@example.com", CallerUser))
	require.NoError(t, err)
	require.Len(t, list.Changes, 1)
	assert.Equal(t, card.ChangeID, list.Changes[0].ChangeID)
	assert.True(t, list.Changes[0].VerificationUnreadable)
	assert.Nil(t, list.Changes[0].LatestVerification)
}

// TestStartRefusesOverOpenBuildWithUnknownLatestResult checks that
// starting a new build while the open build's newest target has an
// unknown latest result (its only run unreadable) refuses with the
// check-again recovery instead of silently starting over it.
func TestStartRefusesOverOpenBuildWithUnknownLatestResult(t *testing.T) {
	t.Parallel()
	runs := t.TempDir()
	cp := newBuildControlPlane(t, Options{RunsDir: runs})
	card := buildableChange(t, cp, "x")
	next := buildableChange(t, cp, "y")
	saved := saveAssignedBuildFixture(t, cp, card)
	cp.mu.RLock()
	story, err := cp.acceptedVerificationStory(saved, saved.newestAcceptedTarget(), nil)
	cp.mu.RUnlock()
	require.NoError(t, err)
	id := strings.Repeat("a", 32)
	writeListedRunAt(t, runs, "alice@example.com", card, id, saved.StartedAt, true, strings.Repeat("1", 40), story)
	require.NoError(t, os.WriteFile(filepath.Join(runs, id, "result.json"), []byte("{"), 0o600))
	_, err = addSingleAgreement(cp, asCaller("alice@example.com", CallerUser), &genhighbay.BuildAgreement{
		ChangeID: next.ChangeID, RequestRevision: next.RequestRevision,
	})
	require.Error(t, err, "starting over a build whose latest result is unknown must refuse")
	assert.Contains(t, err.Error(), "The latest verification run couldn't be read; check again")
}

// TestOneBuildPassRemainsReadableAfterItsBranchMovesOrDisappears uses real Git
// history with a durable fixture report. Moving a ref after the report passed
// must not erase that pass, make the page unreadable, or require new consent.
// The stacked native journey separately proves the actual verification run.
// This test starts from a saved target bound to the fixture's Git branch.
// TestRepeatingAddDuringATestCheckKeepsTheTarget exercises the original acceptance and replay.
func TestOneBuildPassRemainsReadableAfterItsBranchMovesOrDisappears(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"moved", "deleted"} {
		t.Run(action, func(t *testing.T) {
			cfg := verificationConfig(t)
			cp := newBuildControlPlane(t, Options{Verification: cfg})
			workspace := cp.currentWorkspaceDir()
			card := buildableChange(t, cp, "x")
			user := asCaller("alice@example.com", CallerUser)
			initial := fixtureOpenBuild(t, cp, card, buildRolesBuilderOnly)
			initial.Targets[0].ProjectBranch = productionBuildGit(t, workspace, "branch", "--show-current")
			require.NotEmpty(t, initial.Targets[0].ProjectBranch)
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &initial})
			makeBuildFixtureBuilderCopy(t, cp)
			first := mustStartedBuild(t, cp, user, card.ChangeID)
			require.NotNil(t, first.TargetProgress)
			require.Equal(t, genhighbay.BuildSetupStateKindReady, first.TargetProgress.Setup.Progress.Kind())

			saved := assembleCheckedStudioFixture(t, cp, workspace, "candidate change")
			candidate := saved.AssembledCommit
			branch := testwriter.BuilderRole.Branch(saved.Number)
			runID := strings.Repeat("a", 32)
			plan := cfg.Plan
			plan.Tests = verify.TestsEvaluator
			writeStudioPassFixture(t, cp, saved, plan, runID, time.Nanosecond)
			before, err := cp.ListChanges(user)
			require.NoError(t, err)
			if action == "moved" {
				productionBuildGit(t, workspace, "branch", "--force", branch, saved.Base)
			} else {
				productionBuildGit(t, workspace, "branch", "--delete", "--force", branch)
			}
			read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
			require.NoError(t, err)
			started, ok := read.Build.AsStarted()
			require.True(t, ok)
			passed, ok := started.Taking.AsPassed()
			require.True(t, ok)
			assert.Equal(t, runID, passed.RunID)
			assert.Equal(t, candidate, passed.CandidateCommit)
			assert.Equal(t, branch, passed.CandidateBranch)
			assert.True(t, passed.BaseInBranch)
			assert.Nil(t, started.Builder.HeadCommit, "a passed build names its verified commit, not the branch's current one")
			after, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, before.Version, after.Version)
			restarted, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
				Agreements: []*genhighbay.BuildAgreement{{ChangeID: "x", RequestRevision: card.RequestRevision}},
				Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
			})
			require.NoError(t, err, "repeating the original Add returns the same target")
			require.NotNil(t, restarted)
			assert.Equal(t, first.TargetProgress.Target, restarted.Target)
			savedAfter := mustStartedBuild(t, cp, user, card.ChangeID)
			require.NotNil(t, savedAfter.TargetProgress)
			assert.Equal(t, first.TargetProgress.Target, savedAfter.TargetProgress.Target)
			assert.Equal(t, first.StartedAt, savedAfter.StartedAt)
		})
	}
}
