// This file tests Studio multi-builder registration, per-handle terminal
// isolation, slice terminal tickets and restarts, and pruning orphaned worker
// terminals when a replacement build shrinks builder cardinality.
package project

import (
	"context"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStudioMultiBuilderTerminalIsolationAndShrink verifies:
//   - Registering 3 parallel Studio Builders launches isolated terminals keyed by
//     chorus.handle, scopes CreateBuilderSliceTerminalTicket and
//     RestartBuilderSlice to one slice, and isolates per-handle activity.
//   - Replacing that build with a 1-Builder build prunes the 3 stale managed
//     parallel terminals and starts slot 0's builder-<id> without aliasing.
//   - Replacing with a TestWriterOnly build prunes the stale builder terminal.
func TestStudioMultiBuilderTerminalIsolationAndShrink(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	slot1Dir, slot2Dir, slot3Dir, slot0Dir, testsDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()

	// 1. Start a 3-service parallel build.
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: slot1Dir, ServiceKey: "intake"},
			{Slot: 2, Folder: slot2Dir, ServiceKey: "correlator"},
			{Slot: 3, Folder: slot3Dir, ServiceKey: "remediator"},
		},
		TestWriterFolder: testsDir,
	}))
	h1 := teamName("builder-1", record.ID)
	h2 := teamName("builder-2", record.ID)
	h3 := teamName("builder-3", record.ID)
	build1 := controlplane.BuildIdentity{ChangeID: "chg-1", StartedAt: time.Unix(1_700_000_000, 0)}
	currentAssignments := controlplane.TeamAssignments{
		BuildIdentity:     &build1,
		BuilderHasWork:    true,
		TestWriterHasWork: true,
		WorkerHasWork:     map[string]bool{h1: true, h2: true, h3: true},
		WorkerSlices:      map[string]string{h1: "intake", h2: "correlator", h3: "remediator"},
	}
	server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
		return currentAssignments, nil
	})

	_, err := server.StartAgents(userContext(server.state), nil)
	require.NoError(t, err)
	require.Len(t, fakes.core.runs, 4, "3 parallel builders + 1 test_writer")

	// Feed observed terminals and verify per-handle activity isolation.
	var snap []hc.Terminal
	for _, term := range fakes.core.terminals {
		snap = append(snap, term)
	}
	server.team.observed.replaceTerminals(snap)
	server.team.observed.assignmentsRead(currentAssignments, true)
	server.RecordRoleActivity("builder", h2, "chg-1", "Checking correlator", &build1)(true, "")

	teamSnap, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	activities := map[string]string{}
	for _, r := range teamSnap.Roles {
		if r.Role == "builder" && r.Activity != nil {
			activities[r.Handle] = *r.Activity
		}
	}
	assert.Equal(t, map[string]string{h2: "Checking correlator"}, activities, "activity must stay scoped to h2")

	// Bare builder terminal ticket is refused when multiple builders exist; slice ticket succeeds.
	_, err = server.CreateTerminalTicket(userContext(server.state), "builder")
	require.Error(t, err)
	assert.Equal(t, "terminal_unavailable", errorName(err))

	ticket, err := server.CreateBuilderSliceTerminalTicket(userContext(server.state), "correlator")
	require.NoError(t, err)
	assert.NotEmpty(t, ticket.Ticket)

	// RestartBuilderSlice("correlator") replaces only h2's terminal, keeping h1 and h3 untouched.
	runsBeforeRestart := len(fakes.core.runs)
	require.NoError(t, server.RestartBuilderSlice(userContext(server.state), "correlator", nil))
	assert.Len(t, fakes.core.runs, runsBeforeRestart+1)
	assert.Equal(t, h2, fakes.core.runs[len(fakes.core.runs)-1].Labels["chorus.handle"])
	liveHandles := map[string]int{}
	for _, term := range fakes.core.terminals {
		if term.State == hc.StateLive && term.Labels[labelRole] == "builder" {
			liveHandles[term.Labels["chorus.handle"]]++
		}
	}
	assert.Equal(t, map[string]int{h1: 1, h2: 1, h3: 1}, liveHandles)

	// 2. Replace in-place with a 1-Builder build (slot 0 -> builder-<id>).
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders:         []controlplane.BuilderWorkerSlot{{Slot: 0, Folder: slot0Dir, ServiceKey: "alpha"}},
		TestWriterFolder: testsDir,
	}))
	h0 := teamName("builder", record.ID)
	build2 := controlplane.BuildIdentity{ChangeID: "chg-2", StartedAt: time.Unix(1_700_000_100, 0)}
	currentAssignments = controlplane.TeamAssignments{
		BuildIdentity:     &build2,
		BuilderHasWork:    true,
		TestWriterHasWork: true,
		WorkerHasWork:     map[string]bool{h0: true},
		WorkerSlices:      map[string]string{h0: "alpha"},
	}
	_, err = server.StartAgents(userContext(server.state), nil)
	require.NoError(t, err)

	// All 3 stale parallel builder terminals must be removed and h0 must be running.
	liveAfterShrink := map[string]int{}
	for _, term := range fakes.core.terminals {
		if term.State == hc.StateLive && term.Labels[labelRole] == "builder" {
			liveAfterShrink[term.Labels["chorus.handle"]]++
		}
	}
	assert.Equal(t, map[string]int{h0: 1}, liveAfterShrink, "stale builder-1..3 terminals must be pruned and slot 0 started")

	// 3. Replace in-place with a TestWriterOnly build (0 builders; test_writer already running).
	var snap2 []hc.Terminal
	for _, term := range fakes.core.terminals {
		snap2 = append(snap2, term)
	}
	server.team.observed.replaceTerminals(snap2)
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.TestWriterOnly{TestWriterFolder: testsDir}))
	build3 := controlplane.BuildIdentity{ChangeID: "chg-3", StartedAt: time.Unix(1_700_000_200, 0)}
	currentAssignments = controlplane.TeamAssignments{
		BuildIdentity:     &build3,
		BuilderHasWork:    false,
		TestWriterHasWork: true,
	}
	_, err = server.StartAgents(userContext(server.state), nil)
	require.NoError(t, err)
	for _, term := range fakes.core.terminals {
		assert.NotEqual(t, "builder", term.Labels[labelRole], "stale builder terminal must be pruned on TestWriterOnly build")
	}
}
