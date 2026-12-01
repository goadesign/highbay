// This file exercises project-wide admission and exact replacement consent.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOneBuildAdmissionHasNoEffectsWithoutCurrentConsent exercises the public
// start and read consumers, including consent from an obsolete page.
func TestOneBuildAdmissionHasNoEffectsWithoutCurrentConsent(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	x := confirmTwoServiceBuild(t, cp, repo, "x")
	y := confirmTwoServiceBuild(t, cp, repo, "y")
	user := asCaller(studioOwner, CallerUser)
	first, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{ChangeID: "x", RequestRevision: x.RequestRevision})
	require.NoError(t, err)
	before := readBuildFile(t, cp, "x")
	refsBefore := productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/")
	stale, err := time.Parse(time.RFC3339Nano, first.Build.StartedAt)
	require.NoError(t, err)
	cases := []struct {
		name, changeID, revision, refusal string
		replaces                          *genhighbay.ReplacedBuild
	}{
		{name: "same change without consent", changeID: "x", revision: x.RequestRevision, refusal: "unfinished_build_open"},
		{name: "same change with obsolete start", changeID: "x", revision: x.RequestRevision, refusal: "unfinished_build_open", replaces: &genhighbay.ReplacedBuild{ChangeID: "x", StartedAt: stale.Add(-time.Second).Format(time.RFC3339Nano)}},
		{name: "same change with another identity", changeID: "x", revision: x.RequestRevision, refusal: "unfinished_build_open", replaces: &genhighbay.ReplacedBuild{ChangeID: "y", StartedAt: first.Build.StartedAt}},
		{name: "other change without consent", changeID: "y", revision: y.RequestRevision, refusal: "previous_change_open"},
		{name: "other change with consent to replace x", changeID: "y", revision: y.RequestRevision, refusal: "previous_change_open", replaces: &genhighbay.ReplacedBuild{ChangeID: "x", StartedAt: first.Build.StartedAt}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{ChangeID: tc.changeID, RequestRevision: tc.revision, Replaces: tc.replaces})
			var refusal *genhighbay.OpenBuildRefusal
			require.True(t, errors.As(err, &refusal), "%v", err)
			assert.Equal(t, tc.refusal, refusal.Name)
			assert.Equal(t, "x", refusal.ChangeID)
			require.NotNil(t, refusal.Build)
			assert.Equal(t, first.Build.StartedAt, refusal.Build.StartedAt)
			assert.Equal(t, genhighbay.BuildTakingKindBuilding, refusal.Build.Taking.Kind())
			assert.Equal(t, before, readBuildFile(t, cp, "x"))
			assert.Equal(t, refsBefore, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"),
				"refusal must precede publishing any new refs")
		})
	}
	other, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "y"})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildKindNotStarted, other.Build.Kind())
	assignments, err := cp.ListBuilderAssignments(asCaller(studioOwner, CallerBuilder))
	require.NoError(t, err)
	require.Len(t, assignments.Assignments, 1)
	assert.Equal(t, "x", assignments.Assignments[0].ChangeID)
}

// TestOneBuildRestartUsesFreshNumberAtSameBase proves that restarting the
// same revision clears the previous assignment read and preserves the
// project base, including when no run directory is configured.
func TestOneBuildRestartUsesFreshNumberAtSameBase(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "x")
	user := asCaller(studioOwner, CallerUser)
	builder := asCaller(studioOwner, CallerBuilder)
	first, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	assignment, err := cp.GetBuilderAssignment(builder, &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.True(t, assignment.Read)
	old := mustOpenBuildFile(t, cp)
	restarted, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Replaces: &genhighbay.ReplacedBuild{ChangeID: card.ChangeID, StartedAt: first.Build.StartedAt},
	})
	require.NoError(t, err)
	assert.False(t, restarted.Build.Builder.Read)
	assert.False(t, restarted.Build.TestWriter.Read)
	assert.NotEqual(t, first.Build.StartedAt, restarted.Build.StartedAt)
	current := mustOpenBuildFile(t, cp)
	assert.Greater(t, current.Number, old.Number)
	assert.NotEqual(t, old.AttemptID, current.AttemptID)
	assert.False(t, current.Slices[0].Read)
	assert.Equal(t, old.Base, current.Base)
	assert.Equal(t, old.MadeFrom, current.MadeFrom)
	_, err = cp.StartBuild(user, &genhighbay.StartBuildPayload{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	var refusal *genhighbay.OpenBuildRefusal
	require.True(t, errors.As(err, &refusal))
	assert.Equal(t, "unfinished_build_open", refusal.Name)
	assert.Equal(t, restarted.Build.StartedAt, refusal.Build.StartedAt)
}

// TestOneBuildRefusesLegacyMetadataBeforeEffects keeps old cards readable but
// requires a real refreshed revision before creating their first new build.
func TestOneBuildRefusesLegacyMetadataBeforeEffects(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := confirmedChange(t, cp, "old")
	cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) {
		t.Fatal("legacy metadata refusal must precede copy creation")
		return nil, nil
	}
	_, err := cp.StartBuild(asCaller("alice@example.com", CallerUser), &genhighbay.StartBuildPayload{ChangeID: "old", RequestRevision: card.RequestRevision})
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "The agreed revision records no design")
	assert.ErrorContains(t, err, "Ask your coding agent to propose a revision from its draft, adopt it, then build.")
	_, statErr := os.Stat(filepath.Join(cp.cards.dir, openBuildRecordFile))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
	read, err := cp.GetChange(asCaller("alice@example.com", CallerGuide), &genhighbay.GetChangePayload{ChangeID: "old"})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, read.RequestRevision)
}

// TestBuildAndTeamStartSurfaceBoundedPolicyRefusal gives every operation that
// can start an agent the team owner's refusal naming the coding client's
// setting that blocks it. start_build keeps the saved build and returns the
// setting's repair as the team step; start_team_agents and send_team_message,
// which starts a missing guide, answer unprocessable with the same repair,
// each ending with its own retry.
func TestBuildAndTeamStartSurfaceBoundedPolicyRefusal(t *testing.T) {
	t.Parallel()
	refusals := []struct {
		name       string
		refusal    *TeamPolicyRefusal
		wantSubstr string
	}{
		{
			name: "codex untrusted project",
			refusal: &TeamPolicyRefusal{
				Kind:   PolicyCodexProjectUntrusted,
				Client: "codex",
				Detail: "untrusted",
			},
			wantSubstr: `Set trust_level = "trusted" for it in your Codex config.toml`,
		},
		{
			name: "cursor wildcard permission with long detail clamped within BuildStartStep",
			refusal: &TeamPolicyRefusal{
				Kind:   PolicyCursorPermission,
				Client: "cursor",
				Server: "highbay",
				List:   "deny",
				Detail: "Mcp(*:get_builder_assignment_" + string(make([]byte, 300)) + ")",
			},
			wantSubstr: "Remove or narrow that entry in permissions.deny in ~/.cursor/cli-config.json",
		},
		{
			name: "gemini excluded tool",
			refusal: &TeamPolicyRefusal{
				Kind:   PolicyGeminiToolFiltered,
				Client: "gemini",
				Server: "highbay",
				List:   "excludeTools",
				Detail: "get_builder_assignment",
			},
			wantSubstr: "excludeTools in your Gemini settings.json",
		},
		{
			name: "unusable client configuration file",
			refusal: &TeamPolicyRefusal{
				Kind:   PolicyConfigUnusable,
				Client: "claude",
				Detail: "settings.json",
			},
			wantSubstr: "Claude Code configuration file settings.json could not be read or safely used.",
		},
	}

	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			team := &teamServiceFixture{
				start: func(context.Context) (*genhighbay.ProjectTeam, error) {
					return nil, tc.refusal
				},
				send: func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
					return nil, fmt.Errorf("start the guide: %w", tc.refusal)
				},
				restartErr: fmt.Errorf("restart the role: %w", tc.refusal),
			}
			cp := newBuildControlPlane(t, Options{
				Team: &TeamBinding{Owner: "alice@example.com", Service: team},
			})
			card := buildableChange(t, cp, "x")
			user := asCaller("alice@example.com", CallerUser)

			started, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
				ChangeID:        "x",
				RequestRevision: card.RequestRevision,
			})
			require.NoError(t, err)
			unavailable, ok := started.Team.AsUnavailable()
			require.True(t, ok, "expected BuildTeamUnavailable outcome")
			assert.Contains(t, string(unavailable.Step), tc.wantSubstr)
			assert.Contains(t, string(unavailable.Step), "Start the agents on the views page to start the team agents for this saved build")
			assert.NotContains(t, string(unavailable.Step), "The project team could not be prepared.")
			_, encodeErr := genhighbay.EncodeStartBuildResult(started)
			require.NoError(t, encodeErr, "BuildStartStep must satisfy 1..512 UTF-8 schema bounds")

			_, teamErr := cp.StartTeamAgents(user, &genhighbay.StartTeamAgentsPayload{})
			assertRefused(t, teamErr, "unprocessable")
			assert.ErrorContains(t, teamErr, tc.wantSubstr)
			assert.ErrorContains(t, teamErr, "then choose Start the agents again.")

			_, sendErr := cp.SendTeamMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Add a refund receipt."})
			assertRefused(t, sendErr, "unprocessable")
			assert.ErrorContains(t, sendErr, tc.wantSubstr)
			if assert.Error(t, sendErr) {
				assert.True(t, strings.HasSuffix(sendErr.Error(), "then send your message again."), sendErr.Error())
				assert.NotContains(t, sendErr.Error(), "Start the agents")
			}

			restartErr := cp.RestartTeamRole(user, &genhighbay.RestartTeamRolePayload{Role: "builder"})
			assertRefused(t, restartErr, "unprocessable")
			assert.ErrorContains(t, restartErr, tc.wantSubstr)
			assert.ErrorContains(t, restartErr, "then choose Restart again.")
		})
	}
}

// TestStartBuildRefusesStaleReplacesAcrossPassedAndMergedBuilds proves that
// supplying replaces when no open build exists, or when a passed or merged open
// build was already replaced by a newer build, is refused with conflict before
// any working-copy effects run.
func TestStartBuildRefusesStaleReplacesAcrossPassedAndMergedBuilds(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: cfg})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	staleTime := "2026-01-01T00:00:00Z"

	// 1. No open build exists yet: supplying replaces must be refused.
	_, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID:        "x",
		RequestRevision: card.RequestRevision,
		Replaces:        &genhighbay.ReplacedBuild{ChangeID: "x", StartedAt: staleTime},
	})
	assertRefused(t, err, "conflict")

	// 2. Start Build A and record a passing candidate commit so Taking == Passed.
	saveStoredBuildFixture(t, cp, card)
	startedA := mustOpenBuildFile(t, cp).StartedAt
	workspace, _, _ := cp.currentWorkspaceTarget()
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate-b")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("candidate\n"), 0o600))
	productionBuildGit(t, workspace, "add", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Candidate")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	writeListedRunAt(t, cfg.RunsDir, "alice@example.com", card, strings.Repeat("a", 32), startedA.Add(time.Millisecond), true, candidate)

	// A newer start replaced A and recorded its own passing run.
	saveStoredBuildFixture(t, cp, card)
	startedB := mustOpenBuildFile(t, cp).StartedAt
	writeListedRunAt(t, cfg.RunsDir, "alice@example.com", card, strings.Repeat("b", 32), startedB.Add(time.Millisecond), true, candidate)

	readPassed, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	passedNow, ok := readPassed.Build.AsStarted()
	require.True(t, ok)
	require.Equal(t, genhighbay.BuildTakingKindPassed, passedNow.Taking.Kind())

	// Delayed rebuild from a tab still showing Build A must fail against Passed Build B.
	_, err = cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID:        "x",
		RequestRevision: card.RequestRevision,
		Replaces:        &genhighbay.ReplacedBuild{ChangeID: "x", StartedAt: startedA.Format(time.RFC3339Nano)},
	})
	assertRefused(t, err, "conflict")

	// 3. Merge candidate onto workspace HEAD so Build B becomes Taking == Merged;
	// stale replaces naming Build A must still fail with conflict.
	productionBuildGit(t, workspace, "merge", "--squash", "candidate-b")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Merge candidate")
	readMerged, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	mergedNow, ok := readMerged.Build.AsStarted()
	require.True(t, ok)
	require.Equal(t, genhighbay.BuildTakingKindMerged, mergedNow.Taking.Kind())

	_, err = cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID:        "x",
		RequestRevision: card.RequestRevision,
		Replaces:        &genhighbay.ReplacedBuild{ChangeID: "x", StartedAt: startedA.Format(time.RFC3339Nano)},
	})
	assertRefused(t, err, "conflict")
}
