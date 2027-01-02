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
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/suite"
)

// TestRoleAttentionConsistentAcrossAllEndpoints checks every terminal attention
// and error state across GetWorkspace, BuildTargetProgress, and ProjectStatus.
func TestRoleAttentionConsistentAcrossAllEndpoints(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"

	newOpenBuildControlPlane := func(
		t *testing.T,
		paused bool,
		builderUnassigned bool,
		team WorkspaceTeam,
	) (*ControlPlane, storedChangeCard, buildFile, genhighbay.BuildTargetID) {
		t.Helper()
		fixture := &teamServiceFixture{
			snapshot:            *team.Snapshot,
			endedManagedWorkers: team.EndedManagedWorkers,
		}
		cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: fixture}})
		card := buildableChange(t, cp, "refunds")
		build := numberedTargetFixture(t, cp, card, 1)
		for _, role := range team.Snapshot.Roles {
			if role.Role == "builder" && !builderUnassigned {
				build.WorkerSlots[0].Handle, build.Slices[0].WorkerHandle = role.Handle, role.Handle
				break
			}
		}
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
			name              string
			role              *genhighbay.TeamRoleState
			paused            bool
			briefMissing      bool
			builderUnassigned bool
			builderOpened     bool
			restarting        bool
			wantKind          string
			wantBlockerKind   string
			wantReason        string
			wantStatus        string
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
				name:              "permission with no_work reaches workspace and status but stays out of worker_blockers",
				role:              &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "no_work"},
				builderUnassigned: true,
				wantKind:          "permission",
				wantBlockerKind:   "",
				wantStatus:        "The Builder needs your attention.",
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
				name:              "unknown blocked with no_work remains visible outside Build",
				role:              &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "unknown", Assignment: "no_work"},
				builderUnassigned: true,
				wantKind:          "unknown",
				wantStatus:        "The Builder needs your attention.",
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
				name:              "error with no_work stays quiet",
				role:              &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "no_work"},
				builderUnassigned: true,
			},
			{
				name:       "restarting worker stays quiet across all endpoints",
				role:       &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", State: "ended", Availability: "stopped", Attention: "none", Assignment: "unread"},
				restarting: true,
			},
			{
				name:            "ended Builder that opened its slice needs recovery",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", State: "ended", Availability: "stopped", Attention: "none", Assignment: "unread"},
				builderOpened:   true,
				wantKind:        "error",
				wantBlockerKind: "ended_managed",
				wantStatus:      "The Builder needs your attention.",
			},
			{
				name:            "a live prompt remains visible during recovery",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "unknown", Assignment: "unread"},
				restarting:      true,
				wantKind:        "unknown",
				wantBlockerKind: "needs_attention",
				wantReason:      "unknown",
				wantStatus:      "The Builder needs your attention.",
			},
			{
				name:       "paused build keeps the live prompt reachable without a Build blocker",
				role:       &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "unread"},
				paused:     true,
				wantKind:   "permission",
				wantStatus: "The Builder needs your attention.",
			},
			{
				name:   "paused build keeps worker error quiet across all endpoints",
				role:   &genhighbay.TeamRoleState{Role: "test_writer", Handle: "t1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "unread"},
				paused: true,
			},
			{
				name:         "paused build of an unreadable change leaves worker attention on the workspace and status",
				role:         &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "unread"},
				paused:       true,
				briefMissing: true,
				wantKind:     "permission",
				wantStatus:   "The Builder needs your attention.",
			},
			{
				name:            "failed Builder still owes its assignment when the original brief is unreadable",
				role:            &genhighbay.TeamRoleState{Role: "builder", Handle: "b1", ServiceKey: new("previous-service"), Availability: "stopped", State: "error", Attention: "none", Assignment: "no_work"},
				briefMissing:    true,
				wantKind:        "error",
				wantBlockerKind: "unavailable",
				wantStatus:      "The Builder session failed.",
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
				cp, rec, saved, targetID := newOpenBuildControlPlane(t, tc.paused, tc.builderUnassigned, team)
				fixture := cp.team.Service.(*teamServiceFixture)
				observedTarget := targetID
				if tc.role.Assignment == "no_work" {
					// The supervisor has not seen the current slot assignment yet.
					observedTarget = ""
				}
				team.ObservedWork = map[string]ObservedWorkspaceWork{
					tc.role.Handle: withFixturePrompt(tc.role, ObservedWorkspaceWork{AssignedTarget: observedTarget}),
				}
				fixture.observedWork = team.ObservedWork
				if tc.briefMissing {
					require.NoError(t, os.Remove(filepath.Join(
						cp.cards.dir, briefsDirectory, briefDirectoryName(rec.card.ChangeID), briefManifest,
					)))
				}
				if tc.restarting {
					fixture.endedManagedWorkers = map[string]WorkerRestartAttempt{
						tc.role.Handle: {TargetID: targetID, Generation: "earlier-work", AwaitingTerminal: true},
					}
				}
				if tc.builderOpened {
					saved.Slices[0].Read = true
					saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
					fixture.endedManagedWorkers = map[string]WorkerRestartAttempt{tc.role.Handle: {}}
				}

				ws, err := cp.GetWorkspace(userCtx)
				require.NoError(t, err)
				progress, err := cp.observeBuildTarget(t.Context(), cp.team.Service, string(targetID))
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
				if tc.briefMissing {
					assert.Nil(t, ws.OpenBuild)
				}
				if tc.briefMissing && tc.wantKind == "error" {
					assignments, err := cp.assignmentGenerations(t.Context())
					require.NoError(t, err)
					assert.True(t, assignments.WorkerHasWork[tc.role.Handle])
					// Service-scoped Restart resolves the handle from this live map.
					service := assignments.WorkerSlices[tc.role.Handle]
					require.Equal(t, "shop", service)
					assert.Equal(t, &service, agentRequests[0].ServiceKey, "Needs you uses the service resolved by Restart")
					require.Len(t, ws.Team.Roles, 1)
					assert.Equal(t, &service, ws.Team.Roles[0].ServiceKey)
					require.Len(t, progress.AssignedWorkers, 1)
					assert.Equal(t, &service, progress.AssignedWorkers[0].ServiceKey)
					recovery, needsRecovery := ws.Team.Roles[0].AgentState.AsRecovery()
					require.True(t, needsRecovery)
					assert.Equal(t, "session_failed", recovery.Reason)
					_, restart := ws.Team.Roles[0].LaunchAction.AsRestart()
					assert.True(t, restart)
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
				case "ended_managed":
					require.Len(t, progress.WorkerBlockers, 1, "BuildTargetProgress should offer recovery for the ended Builder")
					_, ok := progress.WorkerBlockers[0].Blocker.AsEndedManaged()
					assert.True(t, ok)
				}

				assert.Equal(t, tc.wantStatus, status.Attention, "ProjectStatus attention must agree")
			})
		}
	})

	t.Run("a live Architect prompt survives a finished task, and an error needs owed work", func(t *testing.T) {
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
			status, err := cp.ProjectStatus(t.Context())
			require.NoError(t, err)
			if tc.state == "needs_you" {
				require.Len(t, ws.Waiting, 1)
				assert.Equal(t, tc.status, status.Attention)
			} else {
				assert.Empty(t, ws.Waiting)
				assert.Empty(t, status.Attention)
			}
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

	t.Run("unspecified Skeptic prompt survives a settled assignment", func(t *testing.T) {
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
		require.Len(t, wsIdle.Waiting, 1)
		statusIdle, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "The Skeptic needs your attention.", statusIdle.Attention)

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
		cp, rec, _, _ := newOpenBuildControlPlane(t, false, false, team)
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
			Role: "builder", Handle: "builder-shop", ServiceKey: new("shop"),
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
		build.WorkerSlots[0].Handle, build.Slices[0].WorkerHandle = role.Handle, role.Handle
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
		assert.Equal(t, role.Handle, agentReqs[0].Handle)

		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		require.NoError(t, genproject.ValidateProjectStatusValue(status))
		assert.Equal(t, "check", status.Stage)
		assert.NotEmpty(t, status.Attention)
		require.Len(t, status.Roles, 1)
		assert.Equal(t, "needs_terminal_input", status.Roles[0].State)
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

// seedTesterCheckOp creates a saved Tester check operation directory in the
// requested state ("unconfirmed", "held", "idle", or "confirmed").
func seedTesterCheckOp(t *testing.T, cp *ControlPlane, build buildFile, mode string) *testerCheckOperation {
	t.Helper()
	op := &testerCheckOperation{
		ID: newOperationID(), BuildNumber: build.Number, Report: reportIdentityOf(build),
		StartedAt: time.Date(2026, time.April, 2, 12, 0, 0, 0, time.UTC), Confirmed: mode == "confirmed",
	}
	dir := cp.testerCheckDir(op.ID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	if mode == "unconfirmed" || mode == "held" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, activeCheckFile), nil, 0o600))
	}
	if mode == "held" {
		lock, held, err := lockCheckOperation(dir)
		require.NoError(t, err)
		require.False(t, held)
		t.Cleanup(func() { assert.NoError(t, releaseCheckLock(lock)) })
	}
	return op
}

// TestTesterAbsenceWorkerBlockersFollowActionableWork proves that
// BuildTargetProgress.WorkerBlockers reports Tester absence only when the
// Tester currently owes an actionable assignment (service startup proposal or
// test assignment with an available copy), while keeping live prompts,
// working-copy reviews, manual contact, Builder blockers, and handler
// agreement intact.
func TestTesterAbsenceWorkerBlockersFollowActionableWork(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	userCtx := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	now := time.Date(2026, time.April, 2, 12, 0, 0, 0, time.UTC)

	stoppedRole := func(role, handle, state string) *genhighbay.TeamRoleState {
		return &genhighbay.TeamRoleState{
			Role: role, Handle: handle, State: state, Availability: "stopped",
			Attention: "none", Assignment: "nothing_owed",
		}
	}
	unreadFinished := func(card *genhighbay.ChangeCard, build buildFile) []finishedBuild {
		return []finishedBuild{{
			Number: 1, ChangeID: card.ChangeID, StartedAt: build.StartedAt.Add(-time.Hour),
			TestWriterState: testsReported, TestWriterRevision: card.RequestRevision, TestWriterReport: 1,
			Targets: []buildTarget{{
				ID: strings.Repeat("1", 32), ProjectCommit: strings.Repeat("a", 40),
				DesignCommit: strings.Repeat("b", 40), Cause: buildTargetAgreement,
				Agreements: []buildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
			}},
		}}
	}
	copyUpdateFor := func(build buildFile) workingCopyUpdate {
		return workingCopyUpdate{
			ID: newOperationID(), Slot: testerCopySlot, BuildNumber: build.Number,
			AttemptID: build.AttemptID, TargetID: build.newestAcceptedTarget().ID,
			Base: build.CurrentBaseCommit(), ReportNumber: build.ReportNumber, TestsState: build.TestWriter.State,
			Advance: testwriter.CopyAdvance{
				Branch: testwriter.TestsRole.Branch(build.Number), From: strings.Repeat("1", 40), To: strings.Repeat("2", 40),
				Folder: testwriter.WorkingCopyFolder{Device: 1, Inode: 101}, Registration: testwriter.WorkingCopyFolder{Device: 1, Inode: 102},
			},
		}
	}
	copyReviewFor := func(build buildFile) *workingCopyReview {
		branch := testwriter.TestsRole.Branch(build.Number)
		return &workingCopyReview{
			TargetID: build.newestAcceptedTarget().ID,
			Advance:  &workingCopyAdvance{Result: strings.Repeat("3", 40), Folder: testwriter.WorkingCopyFolder{Device: 1, Inode: 201}},
			Evidence: genhighbay.WorkingCopyReview{
				ID: genhighbay.WorkingCopyReviewID(newOperationID()), Folder: testwriter.TestsRole.Folder,
				Checkout: genhighbay.NewWorkingCopyCheckoutOnBranch(&genhighbay.WorkingCopyBranch{Name: branch}),
				Commit:   genhighbay.RepositoryCommit(strings.Repeat("4", 40)), ExpectedBranch: branch,
				ExpectedBase: genhighbay.RepositoryCommit(build.CurrentBaseCommit()),
				Paths:        []string{"notes.local"}, PathCount: 1, IgnoredPathCount: new(1), ObservedAt: now.Format(time.RFC3339Nano),
			},
		}
	}
	setup := func(
		t *testing.T, fixture *teamServiceFixture, inventory string,
		mutate func(*ControlPlane, *genhighbay.ChangeCard, *projectBuilds),
	) (*ControlPlane, *genhighbay.ChangeCard, string) {
		t.Helper()
		cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: fixture}})
		card := buildableChange(t, cp, "refunds")
		build := numberedTargetFixture(t, cp, card, 1)
		base := writeAssignmentInventoryFixture(t, cp, build.Base, inventory)
		build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
		build.TargetSetup = buildTargetSetup{State: "ready"}
		state := projectBuilds{Current: &build}
		if mutate != nil {
			mutate(cp, card, &state)
		}
		saveProjectTargetFixture(t, cp, state)
		return cp, card, state.Current.newestAcceptedTarget().ID
	}

	t.Run("absence and prompt matrix", func(t *testing.T) {
		t.Parallel()
		setStopped := func(state *projectBuilds, twState, step string) {
			state.Current.ReportNumber = 1
			state.Current.TestWriter = testWriterAssignment{
				State: twState, Read: true, CheckedAt: now, Reason: "The earlier check stopped.", Step: step,
			}
		}
		cases := []struct {
			name, wantKind, wantReason, wantHandle string
			roles                                  []*genhighbay.TeamRoleState
			endedManaged                           map[string]WorkerRestartAttempt
			restarting, wantManualContact          bool
			mutate                                 func(*ControlPlane, *genhighbay.ChangeCard, *projectBuilds)
		}{
			{
				name:              "could_not_run unconfirmed hides stopped Tester and keeps manual contact",
				wantManualContact: true,
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepConfirmTesterCheckStop)
					s.TesterCheck = seedTesterCheckOp(t, cp, *s.Current, "unconfirmed")
				},
			},
			{
				name: "could_not_run held lock hides ended managed Tester", endedManaged: map[string]WorkerRestartAttempt{"t1": {}},
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepTesterCheckFinishing)
					s.TesterCheck = seedTesterCheckOp(t, cp, *s.Current, "held")
				},
			},
			{
				name:              "could_not_run removed evidence hides stopped Tester and keeps manual contact",
				wantManualContact: true,
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepAskTesterReportAgain)
					s.TesterCheck = seedTesterCheckOp(t, cp, *s.Current, "idle")
				},
			},
			{
				name: "awaiting_check_cleanup hides stopped Tester",
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsAwaitingCheckCleanup, "")
					s.TesterCheck = seedTesterCheckOp(t, cp, *s.Current, "confirmed")
				},
			},
			{
				name: "ready_to_resubmit blocks not_started Tester", wantKind: "unavailable", wantHandle: "t1",
				roles: []*genhighbay.TeamRoleState{stoppedRole("test_writer", "t1", "not_started")},
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsReadyToResubmit, "")
				},
			},
			{
				name: "ready_to_resubmit blocks ended_managed Tester", wantKind: "ended_managed", wantHandle: "t1",
				endedManaged: map[string]WorkerRestartAttempt{"t1": {}},
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsReadyToResubmit, "")
				},
			},
			{
				name:  "ready_to_resubmit stays quiet for running Tester",
				roles: []*genhighbay.TeamRoleState{{Role: "test_writer", Handle: "t1", HasTerminal: true, TerminalManaged: true, State: "working", Availability: "running", Attention: "none", Assignment: "unread"}},
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsReadyToResubmit, "")
				},
			},
			{
				name: "reported hides stopped Tester",
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.ReportNumber = 1
					s.Current.TestWriter = testWriterAssignment{State: testsReported, Read: true}
					s.TesterCheck = seedTesterCheckOp(t, cp, *s.Current, "held")
				},
			},
			{name: "assigned free copy blocks stopped Tester", wantKind: "unavailable", wantHandle: "t1"},
			{
				name: "needs_changes free copy blocks stopped Tester", wantKind: "unavailable", wantHandle: "t1",
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.ReportNumber = 1
					s.Current.TestWriter = testWriterAssignment{State: testsNeedChanges, CheckedAt: now, Findings: []string{"Cover the refund cap."}}
				},
			},
			{
				name: "assigned copy update hides stopped Tester",
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					s.CopyUpdates = []workingCopyUpdate{copyUpdateFor(*s.Current)}
				},
			},
			{
				name: "assigned earlier held check hides stopped Tester",
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					prior := *s.Current
					prior.ReportNumber = 1
					s.TesterCheck = seedTesterCheckOp(t, cp, prior, "held")
				},
			},
			{
				name: "assigned earlier confirmed check hides stopped Tester",
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					prior := *s.Current
					prior.ReportNumber = 1
					s.TesterCheck = seedTesterCheckOp(t, cp, prior, "confirmed")
				},
			},
			{
				name: "assigned unread replaced cycle blocks stopped Tester when copy is free", wantKind: "unavailable", wantHandle: "t1",
				mutate: func(_ *ControlPlane, card *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.Number = 2
					s.Finished = unreadFinished(card, *s.Current)
				},
			},
			{
				name: "assigned unread replaced cycle hides stopped Tester when copy is held",
				mutate: func(_ *ControlPlane, card *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.Number = 2
					s.Finished = unreadFinished(card, *s.Current)
					s.CopyUpdates = []workingCopyUpdate{copyUpdateFor(*s.Current)}
				},
			},
			{
				name: "existing-suite unread replaced cycle hides stopped Tester",
				mutate: func(_ *ControlPlane, card *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.Number = 2
					s.Current.Roles = buildRolesBuilderOnly
					s.Current.Targets[0].UsesExistingSuite = true
					s.Finished = unreadFinished(card, *s.Current)
				},
			},
			{
				name: "accepted without startup hides stopped Tester",
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.ReportNumber = 1
					s.Current.TestWriter = testWriterAssignment{State: testsAccepted, Read: true, Commit: strings.Repeat("c", 40), CheckedAt: now}
				},
			},
			{
				name: "could_not_run preserves live terminal prompt", wantKind: "needs_attention", wantReason: "permission", wantHandle: "t1",
				roles: []*genhighbay.TeamRoleState{{Role: "test_writer", Handle: "t1", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "permission", Assignment: "nothing_owed"}},
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepConfirmTesterCheckStop)
					s.TesterCheck = seedTesterCheckOp(t, cp, *s.Current, "unconfirmed")
				},
			},
			{
				name: "could_not_run preserves live terminal error", wantKind: "needs_attention", wantReason: "error", wantHandle: "t1",
				roles: []*genhighbay.TeamRoleState{{Role: "test_writer", Handle: "t1", HasTerminal: true, TerminalManaged: true, State: "error", Attention: "none", Assignment: "nothing_owed"}},
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepAskTesterReportAgain)
				},
			},
			{
				name:  "could_not_run suppresses terminal-less error blocker",
				roles: []*genhighbay.TeamRoleState{{Role: "test_writer", Handle: "t1", State: "error", Attention: "none", Assignment: "nothing_owed"}},
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepAskTesterReportAgain)
				},
			},
			{
				name: "could_not_run preserves working_copy_review", wantKind: "working_copy_review", wantHandle: "t1",
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepAskTesterReportAgain)
					s.Current.TesterCopyReview = copyReviewFor(*s.Current)
				},
			},
			{
				name: "paused or restarting build keeps ready_to_resubmit quiet", restarting: true,
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsReadyToResubmit, "")
					s.Current.Paused = true
				},
			},
			{
				name: "builder absence stays blocked during could_not_run", wantKind: "unavailable", wantHandle: "builder",
				roles: []*genhighbay.TeamRoleState{stoppedRole("test_writer", "t1", "ended"), stoppedRole("builder", "builder", "ended")},
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					setStopped(s, testsCouldNotRun, stepAskTesterReportAgain)
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				roles := tc.roles
				if len(roles) == 0 {
					roles = []*genhighbay.TeamRoleState{stoppedRole("test_writer", "t1", "ended")}
				}
				fixture := &teamServiceFixture{
					snapshot: genhighbay.TeamSnapshot{Team: "test-project", Roles: roles}, endedManagedWorkers: tc.endedManaged,
				}
				cp, _, targetID := setup(t, fixture, shopInventoryFixture, tc.mutate)
				if tc.restarting {
					fixture.endedManagedWorkers = map[string]WorkerRestartAttempt{
						"t1": {TargetID: genhighbay.BuildTargetID(targetID), Generation: "earlier-work", AwaitingTerminal: true},
					}
				}
				ws, err := cp.GetWorkspace(userCtx)
				require.NoError(t, err)
				require.NotNil(t, ws.OpenBuild)
				blockers := ws.OpenBuild.TargetProgress.WorkerBlockers
				if tc.wantKind == "" {
					assert.Empty(t, blockers)
				} else {
					require.Len(t, blockers, 1)
					assert.Equal(t, tc.wantHandle, blockers[0].Worker.Handle)
					assert.Equal(t, tc.wantKind, string(blockers[0].Blocker.Kind()))
					if tc.wantReason != "" {
						att, ok := blockers[0].Blocker.AsNeedsAttention()
						require.True(t, ok)
						assert.Equal(t, tc.wantReason, att.Reason)
					}
				}
				if tc.wantManualContact {
					assignments, err := cp.assignmentGenerations(t.Context())
					require.NoError(t, err)
					assert.True(t, assignments.TestWriterHasWork)
				}
			})
		}
	})

	t.Run("service startup preparing vs reviewed", func(t *testing.T) {
		t.Parallel()
		projectInventory := strings.Replace(shopInventoryFixture, `"composition":"highbay"`, `"composition":"project"`, 1)
		fixture := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
			Team:  "test-project",
			Roles: []*genhighbay.TeamRoleState{stoppedRole("test_writer", "t1", "ended")},
		}}
		cp, _, targetID := setup(t, fixture, projectInventory, func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
			s.Current.ReportNumber = 1
			s.Current.TestWriter = testWriterAssignment{State: testsAccepted, Read: true, Commit: strings.Repeat("c", 40), CheckedAt: now}
		})
		ws, err := cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.ServiceStartupProgressKindPreparing, ws.OpenBuild.TargetProgress.ServiceStartup.Progress.Kind())
		require.Len(t, ws.OpenBuild.TargetProgress.WorkerBlockers, 1)
		assert.Equal(t, genhighbay.BuildWorkerBlockKindUnavailable, ws.OpenBuild.TargetProgress.WorkerBlockers[0].Blocker.Kind())

		proposal, err := cp.ProposeServiceStartup(asCaller(owner, CallerTestWriter), &genhighbay.ProposeServiceStartupPayload{
			TargetID: genhighbay.BuildTargetID(targetID),
			Setup: launchSetupResult(suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{
				"shop": {
					Listeners: []suite.ListenerKind{suite.HTTPListener},
					Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
					Sources:   []suite.StartupCitation{{File: "gen/highbay_imports.json", Section: "shop"}},
				},
			}}),
		})
		require.NoError(t, err)
		ws, err = cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.ServiceStartupProgressKindFirstReview, ws.OpenBuild.TargetProgress.ServiceStartup.Progress.Kind())
		assert.Empty(t, ws.OpenBuild.TargetProgress.WorkerBlockers)

		_, err = cp.ApproveServiceStartup(userCtx, &genhighbay.ApproveServiceStartupPayload{
			TargetID: genhighbay.BuildTargetID(targetID), Version: proposal.Version,
		})
		require.NoError(t, err)
		ws, err = cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.ServiceStartupProgressKindApproved, ws.OpenBuild.TargetProgress.ServiceStartup.Progress.Kind())
		assert.Empty(t, ws.OpenBuild.TargetProgress.WorkerBlockers)
	})

	t.Run("handler agreement", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			wantBlocked bool
			mutate      func(*ControlPlane, *genhighbay.ChangeCard, *projectBuilds)
		}{
			{
				name: "ready_to_resubmit blocked", wantBlocked: true,
				mutate: func(_ *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					s.Current.ReportNumber = 1
					s.Current.TestWriter = testWriterAssignment{State: testsReadyToResubmit, CheckedAt: now, Reason: "The earlier check stopped."}
				},
			},
			{
				name: "assigned with held earlier check quiet",
				mutate: func(cp *ControlPlane, _ *genhighbay.ChangeCard, s *projectBuilds) {
					prior := *s.Current
					prior.ReportNumber = 1
					s.TesterCheck = seedTesterCheckOp(t, cp, prior, "held")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				fixture := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
					Team: "test-project", Roles: []*genhighbay.TeamRoleState{stoppedRole("test_writer", "t1", "ended")},
				}}
				cp, card, targetID := setup(t, fixture, shopInventoryFixture, tc.mutate)
				ws, err := cp.GetWorkspace(userCtx)
				require.NoError(t, err)
				gb, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
				require.NoError(t, err)
				started, ok := gb.Build.AsStarted()
				require.True(t, ok)
				obs, err := cp.observeBuildTarget(t.Context(), fixture, targetID)
				require.NoError(t, err)
				for label, progress := range map[string]*genhighbay.BuildTargetProgress{
					"GetWorkspace": ws.OpenBuild.TargetProgress, "GetBuild": started.TargetProgress, "observeBuildTarget": obs,
				} {
					if tc.wantBlocked {
						require.Len(t, progress.WorkerBlockers, 1, label)
						assert.Equal(t, genhighbay.BuildWorkerBlockKindUnavailable, progress.WorkerBlockers[0].Blocker.Kind(), label)
					} else {
						assert.Empty(t, progress.WorkerBlockers, label)
					}
				}
			})
		}
	})
}
