// These tests verify that GetWorkspace, BuildTargetProgress, and ProjectStatus
// share one canonical role-attention and error-recovery contract.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/verify"
)

// TestRoleAttentionConsistentAcrossAllEndpoints checks every terminal attention
// and error state across GetWorkspace, BuildTargetProgress, and ProjectStatus.
func TestRoleAttentionConsistentAcrossAllEndpoints(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"

	newOpenBuildControlPlane := func(
		t *testing.T,
		paused bool,
		team WorkspaceTeam,
	) (*ControlPlane, storedChangeCard, buildFile, genhighbay.BuildTargetID) {
		t.Helper()
		fixture := &teamServiceFixture{
			snapshot:          *team.Snapshot,
			restartingWorkers: team.RestartingWorkers,
		}
		cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: fixture}})
		card := buildableChange(t, cp, "refunds")
		build := numberedTargetFixture(t, cp, card, 1)
		base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
		build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
		build.Paused = paused
		build.TargetSetup = buildTargetSetup{State: "ready"}
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
		rec, ok, err := cp.cards.load(card.ChangeID)
		require.NoError(t, err)
		require.True(t, ok)
		return cp, rec, build, genhighbay.BuildTargetID(build.newestAcceptedTarget().ID)
	}

	userCtx := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})

	t.Run("builder and tester attention matrix", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			role            *genhighbay.TeamRoleState
			paused          bool
			briefMissing    bool
			restarting      bool
			wantKind        string
			wantBlockerKind string
			wantReason      string
			wantStatus      string
		}{
			{
				name:            "auth needs user",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "auth", Assignment: "unread"},
				wantKind:        "auth",
				wantBlockerKind: "needs_attention",
				wantReason:      "auth",
				wantStatus:      "The Builder needs your attention.",
			},
			{
				name:            "permission needs user",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "nothing_owed"},
				wantKind:        "permission",
				wantBlockerKind: "needs_attention",
				wantReason:      "permission",
				wantStatus:      "The Builder needs your attention.",
			},
			{
				name:            "permission with no_work reaches workspace and status but stays out of worker_blockers",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "no_work"},
				wantKind:        "permission",
				wantBlockerKind: "",
				wantStatus:      "The Builder needs your attention.",
			},
			{
				name:            "question needs user",
				role:            &genhighbay.TeamRoleState{Role: "test_writer", Handle: "t1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "question", Assignment: "unread"},
				wantKind:        "question",
				wantBlockerKind: "needs_attention",
				wantReason:      "question",
				wantStatus:      "The Tester needs your attention.",
			},
			{
				name:            "unknown blocked needs user",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "unknown", Assignment: "nothing_owed"},
				wantKind:        "unknown",
				wantBlockerKind: "needs_attention",
				wantReason:      "unknown",
				wantStatus:      "The Builder needs your attention.",
			},
			{
				name: "unknown blocked with no_work stays quiet",
				role: &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "unknown", Assignment: "no_work"},
			},
			{
				name: "unreported live Builder with a read assignment stays quiet across all endpoints",
				role: &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "unknown", Attention: "none", Assignment: "nothing_owed"},
			},
			{
				name: "unreported live Builder with an unread assignment stays quiet across all endpoints",
				role: &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "unknown", Attention: "none", Assignment: "unread"},
			},
			{
				name:            "error with active assignment needs recovery",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "unread"},
				wantKind:        "error",
				wantBlockerKind: "needs_attention",
				wantReason:      "error",
				wantStatus:      "The Builder session failed.",
			},
			{
				name:            "error without terminal reports unavailable blocker and recovery",
				role:            &genhighbay.TeamRoleState{Role: "test_writer", Handle: "t1", HasTerminal: false, TerminalManaged: false, State: "error", Attention: "none", Assignment: "nothing_owed"},
				wantKind:        "error",
				wantBlockerKind: "unavailable",
				wantStatus:      "The Tester session failed.",
			},
			{
				name: "error with no_work stays quiet",
				role: &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "no_work"},
			},
			{
				name:       "restarting worker stays quiet across all endpoints",
				role:       &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "unread"},
				restarting: true,
			},
			{
				name:       "restarting worker with unknown attention stays quiet across all endpoints",
				role:       &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "unknown", Assignment: "unread"},
				restarting: true,
			},
			{
				name:   "paused build keeps worker attention quiet across all endpoints",
				role:   &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "unread"},
				paused: true,
			},
			{
				name:   "paused build keeps worker error quiet across all endpoints",
				role:   &genhighbay.TeamRoleState{Role: "test_writer", Handle: "t1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "unread"},
				paused: true,
			},
			{
				// GetWorkspace shows no open build for a change whose original
				// brief is unreadable, so the pause quiets the worker only on
				// the build's own progress.
				name:         "paused build of an unreadable change leaves worker attention on the workspace and status",
				role:         &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "unread"},
				paused:       true,
				briefMissing: true,
				wantKind:     "permission",
				wantStatus:   "The Builder needs your attention.",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				team := WorkspaceTeam{
					Snapshot: &genhighbay.TeamSnapshot{
						Team:  "test-project",
						Roles: []*genhighbay.TeamRoleState{tc.role},
					},
				}
				cp, rec, build, targetID := newOpenBuildControlPlane(t, tc.paused, team)
				if tc.briefMissing {
					require.NoError(t, os.Remove(filepath.Join(
						cp.cards.dir, briefsDirectory, briefDirectoryName(rec.card.ChangeID), briefManifest,
					)))
				}
				if tc.restarting {
					team.RestartingWorkers = map[string]genhighbay.BuildTargetID{tc.role.Handle: targetID}
					cp.team.Service.(*teamServiceFixture).restartingWorkers = team.RestartingWorkers
				}

				ws, err := cp.GetWorkspace(userCtx)
				require.NoError(t, err)
				progress, err := cp.targetProgress(t.Context(), cp.currentWorkspaceDir(), build, rec, team, nil, genhighbay.BuildDispositionKindBuilding)
				require.NoError(t, err)
				status, err := cp.ProjectStatus(t.Context())
				require.NoError(t, err)
				require.NoError(t, genproject.ValidateProjectStatusValue(status))

				var agentRequests []*genhighbay.WorkspaceAgentRequest
				for _, item := range ws.Waiting {
					if req, ok := item.Request.AsAgent(); ok {
						agentRequests = append(agentRequests, req)
					}
				}
				if tc.wantKind == "" {
					assert.Empty(t, agentRequests, "GetWorkspace should stay quiet")
				} else {
					require.Len(t, agentRequests, 1, "GetWorkspace should surface one agent request")
					assert.Equal(t, tc.wantKind, agentRequests[0].Kind)
					assert.Equal(t, tc.role.Handle, agentRequests[0].Handle)
				}

				switch tc.wantBlockerKind {
				case "":
					assert.Empty(t, progress.WorkerBlockers, "BuildTargetProgress should stay quiet")
				case "needs_attention":
					require.Len(t, progress.WorkerBlockers, 1, "BuildTargetProgress should surface one needs_attention blocker")
					att, ok := progress.WorkerBlockers[0].Blocker.AsNeedsAttention()
					require.True(t, ok)
					assert.Equal(t, tc.wantReason, att.Reason)
				case "unavailable":
					require.Len(t, progress.WorkerBlockers, 1, "BuildTargetProgress should surface one unavailable blocker")
					_, ok := progress.WorkerBlockers[0].Blocker.AsUnavailable()
					assert.True(t, ok)
				}

				assert.Equal(t, tc.wantStatus, status.Attention, "ProjectStatus attention must agree")
			})
		}
	})

	t.Run("architect generic attention surfaces only for owed work", func(t *testing.T) {
		t.Parallel()
		role := &genhighbay.TeamRoleState{
			Role: "guide", Handle: "guide-1", HasTerminal: true, TerminalManaged: true,
			State: "unknown", Attention: "none", Assignment: "no_work",
		}
		fixture := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
			Team: "test-project", Roles: []*genhighbay.TeamRoleState{role},
		}}
		cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: fixture}})

		cases := []struct {
			state, attention, kind, status string
		}{
			{"needs_you", "unknown", "unknown", "The Architect needs your attention."},
			{"error", "none", "error", "The Architect session failed."},
		}
		for _, tc := range cases {
			role.State, role.Attention = tc.state, tc.attention
			ws, err := cp.GetWorkspace(userCtx)
			require.NoError(t, err)
			assert.Empty(t, ws.Waiting, tc.kind)
			status, err := cp.ProjectStatus(t.Context())
			require.NoError(t, err)
			assert.Empty(t, status.Attention, tc.kind)
		}
		// An explicit interaction still needs attention without a design assignment.
		role.State, role.Attention = "needs_you", "auth"
		ws, err := cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		require.Len(t, ws.Waiting, 1)
		request, ok := ws.Waiting[0].Request.AsAgent()
		require.True(t, ok)
		assert.Equal(t, "auth", request.Kind)

		// The same generic observations matter after the Architect owes a brief.
		saveBriefFixture(t, cp, owner, "refunds", "Cap daily refunds")
		for _, tc := range cases {
			role.State, role.Attention = tc.state, tc.attention
			ws, err := cp.GetWorkspace(userCtx)
			require.NoError(t, err)
			require.Len(t, ws.Waiting, 1)
			request, ok := ws.Waiting[0].Request.AsAgent()
			require.True(t, ok)
			assert.Equal(t, tc.kind, request.Kind)
			assert.Equal(t, role.Handle, request.Handle)
			status, err := cp.ProjectStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.status, status.Attention)
		}
	})

	t.Run("unspecified Skeptic prompt surfaces for unread and nothing_owed assignments", func(t *testing.T) {
		t.Parallel()
		skeptic := &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", HasTerminal: true, TerminalManaged: true,
			State: "needs_you", Attention: "unknown", Assignment: "no_work",
		}
		fixture := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
			Team: "test-project", Roles: []*genhighbay.TeamRoleState{skeptic},
		}}
		cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: fixture}})

		wsIdle, err := cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		assert.Empty(t, wsIdle.Waiting)
		statusIdle, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		assert.Empty(t, statusIdle.Attention)

		for _, assignment := range []string{"unread", "nothing_owed"} {
			skeptic.Assignment = assignment
			wsActive, err := cp.GetWorkspace(userCtx)
			require.NoError(t, err)
			require.Len(t, wsActive.Waiting, 1, "assignment %s must surface the Skeptic prompt", assignment)
			req, ok := wsActive.Waiting[0].Request.AsAgent()
			require.True(t, ok)
			assert.Equal(t, "unknown", req.Kind)
			statusActive, err := cp.ProjectStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, "The Skeptic needs your attention.", statusActive.Attention)
		}
	})

	t.Run("project status survives an unrelated damaged change card", func(t *testing.T) {
		t.Parallel()
		role := &genhighbay.TeamRoleState{
			Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true,
			State: "needs_you", Attention: "unknown", Assignment: "nothing_owed",
		}
		team := WorkspaceTeam{
			Snapshot: &genhighbay.TeamSnapshot{
				Team:  "test-project",
				Roles: []*genhighbay.TeamRoleState{role},
			},
		}
		cp, rec, _, _ := newOpenBuildControlPlane(t, false, team)
		unrelated := saveStatusProposal(t, cp, owner, "unrelated-damaged")
		require.NoError(t, os.WriteFile(cp.cards.path(unrelated.ChangeID), []byte("{"), 0o600))

		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		require.NoError(t, genproject.ValidateProjectStatusValue(status))
		assert.Equal(t, "build", status.Stage)
		assert.Equal(t, rec.card.ChangeID, status.ChangeID)
		assert.Equal(t, "The Builder needs your attention.", status.Attention)
	})

	t.Run("unknown blocked worker during failed verification surfaces across all endpoints", func(t *testing.T) {
		t.Parallel()
		role := &genhighbay.TeamRoleState{
			Role: "builder", Handle: "builder-loans", ServiceKey: new("loans"),
			HasTerminal: true, TerminalManaged: true,
			State: "needs_you", Attention: "unknown", Assignment: "unread",
		}
		fixture := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
			Team: "test-project", Roles: []*genhighbay.TeamRoleState{role},
		}}
		runsDir := realTempDir(t)
		cp := newBuildControlPlane(t, Options{
			Team: &TeamBinding{Owner: owner, Service: fixture},
		})
		cp.runsDir = runsDir
		cp.verifier = storedVerification{cfg: &VerificationConfig{
			Plan: verify.Plan{SuiteCommit: strings.Repeat("2", 40)},
		}}
		card := buildableChange(t, cp, "loans")
		build := numberedTargetFixture(t, cp, card, 1)
		build.Roles = buildRolesBuilderOnly
		build.TargetSetup = buildTargetSetup{State: "ready"}
		build.AssembledCommit = strings.Repeat("a", 40)
		for i := range build.Slices {
			build.Slices[i].State = "checked"
			build.Slices[i].BaseGeneration = build.BaseGeneration
			build.Slices[i].SliceCommit = strings.Repeat("b", 40)
			build.Slices[i].TreeDigest = strings.Repeat("c", 40)
			build.Slices[i].ProofDigest = strings.Repeat("d", 64)
		}
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
		cp.mu.RLock()
		story, err := cp.acceptedVerificationStory(build, build.newestAcceptedTarget(), nil)
		cp.mu.RUnlock()
		require.NoError(t, err)
		failedAt := build.StartedAt.Add(2 * time.Second)
		writeListedRunAt(t, runsDir, owner, card, strings.Repeat("f", 32), failedAt, false, build.AssembledCommit, story)

		ws, err := cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		require.NotNil(t, ws.OpenBuild)
		require.NotNil(t, ws.OpenBuild.TargetProgress)
		assert.Equal(t, "verification_failed", ws.OpenBuild.TargetProgress.Phase)
		require.Len(t, ws.OpenBuild.TargetProgress.WorkerBlockers, 1)
		att, ok := ws.OpenBuild.TargetProgress.WorkerBlockers[0].Blocker.AsNeedsAttention()
		require.True(t, ok)
		assert.Equal(t, "unknown", att.Reason)

		var agentReqs []*genhighbay.WorkspaceAgentRequest
		for _, item := range ws.Waiting {
			if req, ok := item.Request.AsAgent(); ok {
				agentReqs = append(agentReqs, req)
			}
		}
		require.Len(t, agentReqs, 1)
		assert.Equal(t, "unknown", agentReqs[0].Kind)
		assert.Equal(t, "builder-loans", agentReqs[0].Handle)

		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		require.NoError(t, genproject.ValidateProjectStatusValue(status))
		assert.Equal(t, "check", status.Stage)
		assert.NotEmpty(t, status.Attention)
		require.Len(t, status.Roles, 1)
		assert.Equal(t, "needs_you", status.Roles[0].State)
		assert.Equal(t, "unknown", status.Roles[0].Attention)
	})
}

// TestArchitectOwesWorkFollowsItsLastStep checks the owed-work predicate both
// recovery prompts use against the step Highbay last gave the Architect: a
// wait for Highbay or the person, or a follow-up only the owner can resend,
// is no Architect work, while a request it was sent or opened, a follow-up in
// flight and a correction it can address are.
func TestArchitectOwesWorkFollowsItsLastStep(t *testing.T) {
	t.Parallel()
	const commit genhighbay.RepositoryCommit = "1111111111111111111111111111111111111111"
	readAt := time.Now().UTC()
	for _, tc := range []struct {
		name, state, resume string
		read                bool
		correction          briefCorrectionState
		owes                bool
	}{
		{name: "queued", state: "queued"},
		{name: "first notice failed", state: "retry"},
		{name: "sent before its checks finish", state: "sent", resume: "checking", owes: true},
		{name: "opened to record outcomes", state: "sent", resume: "checking", read: true, owes: true},
		{name: "opened to continue design", state: "sent", read: true, owes: true},
		{name: "told to wait for checks or the person", state: "sent", resume: "owed", read: true},
		{name: "follow-up in flight", state: "sent", resume: "sending", read: true, owes: true},
		{name: "follow-up awaits the owner's retry", state: "sent", resume: "retry", read: true},
		{name: "correction to address while waiting", state: "sent", resume: "owed", read: true,
			correction: correctionPending, owes: true},
		{name: "correction awaits the person", state: "sent", read: true, correction: correctionClarify},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			delivery := queuedRepositoryDelivery(commit, genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}))
			delivery.State, delivery.Resume = tc.state, tc.resume
			brief := briefRecord{ChangeID: "refunds", Delivery: delivery}
			if tc.read {
				brief.ArchitectReadAt = &readAt
			}
			if tc.correction != "" {
				brief.Outcomes = &genhighbay.BriefOutcomes{Revision: 1}
				brief.Corrections = []briefCorrection{{ID: "correction-1", Original: "Refund within a day.", State: tc.correction}}
			}
			assert.Equal(t, tc.owes, architectOwesWork([]briefRecord{brief}, nil, nil))
		})
	}
	assert.True(t, architectOwesWork([]briefRecord{{ChangeID: "begun"}}, nil, nil),
		"a request without a delivery is the Architect's until it proposes")
}
