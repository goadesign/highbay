// This file exercises project-wide admission and exact replacement consent.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	_, err := addSingleAgreement(cp, asCaller("alice@example.com", CallerUser), &genhighbay.BuildAgreement{ChangeID: "old", RequestRevision: card.RequestRevision})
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
// setting that blocks it. Add saves a ready target although the owner refuses
// its automatic worker start. Each refusal then reports the specific setting
// to change before retrying and leaves the saved build unchanged, so all of
// them are checked against that one target.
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
			name: "cursor wildcard permission with long detail",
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
			name: "unusable client configuration file",
			refusal: &TeamPolicyRefusal{
				Kind:   PolicyConfigUnusable,
				Client: "claude",
				Detail: "settings.json",
			},
			wantSubstr: "Claude Code configuration file settings.json could not be read or safely used.",
		},
	}

	repo, team, cp := newStudioBuildHarness(t)
	// refuse makes the team owner refuse every agent start, message and
	// restart with refusal. The fixture reads these hooks under its own lock,
	// so they are replaced under that lock.
	refuse := func(refusal *TeamPolicyRefusal) {
		fixture := team.teamServiceFixture
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		fixture.start = func(context.Context) (*genhighbay.ProjectTeam, error) { return nil, refusal }
		fixture.send = func(context.Context, *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
			return nil, fmt.Errorf("start the guide: %w", refusal)
		}
		fixture.restartErr = fmt.Errorf("restart the role: %w", refusal)
	}
	refuse(refusals[0].refusal)
	card := confirmTwoServiceBuild(t, cp, repo, "x")
	useStudioTwoServiceGeneration(t, cp)
	user := asCaller(studioOwner, CallerUser)
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID:        "x",
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindReady, started.Progress.Setup.Progress.Kind())
	saved := mustOpenBuildFile(t, cp)

	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			refuse(tc.refusal)
			_, err := cp.StartBuildWorkers(user, &genhighbay.StartBuildWorkersPayload{TargetID: started.Progress.Target.ID})
			assertRefused(t, err, "unprocessable")
			assert.ErrorContains(t, err, tc.wantSubstr)
			assert.ErrorContains(t, err, "then choose Start the agents again.")

			_, teamErr := cp.StartTeamAgents(user, &genhighbay.StartTeamAgentsPayload{})
			assertRefused(t, teamErr, "unprocessable")
			assert.ErrorContains(t, teamErr, tc.wantSubstr)
			assert.ErrorContains(t, teamErr, "then retry starting the agents.")

			_, sendErr := cp.SendTeamMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Add a refund receipt."})
			assertRefused(t, sendErr, "unprocessable")
			assert.ErrorContains(t, sendErr, tc.wantSubstr)
			if assert.Error(t, sendErr) {
				assert.True(t, strings.HasSuffix(sendErr.Error(), "then send your message again."), sendErr.Error())
				assert.NotContains(t, sendErr.Error(), "retry starting the agents")
			}

			restartErr := cp.RestartTeamRole(user, &genhighbay.RestartTeamRolePayload{Role: "builder"})
			assertRefused(t, restartErr, "unprocessable")
			assert.ErrorContains(t, restartErr, tc.wantSubstr)
			assert.ErrorContains(t, restartErr, "then choose Restart again.")
			assert.Equal(t, saved, mustOpenBuildFile(t, cp), "a refused start leaves the saved build unchanged")
		})
	}
}
