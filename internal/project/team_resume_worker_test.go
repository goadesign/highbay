// This test covers automatic recovery without starting a replacement for a user's session.
package project

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// TestAutomaticWorkerResume checks the exact assigned role, retry bound, and
// fresh pause check through the project team's terminal owner.
func TestAutomaticWorkerResume(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: t.TempDir(), ServiceKey: "catalog"},
			{Slot: 2, Folder: t.TempDir(), ServiceKey: "loans"},
		},
		TestWriterFolder: t.TempDir(),
	}))
	first := teamName("builder-1", record.ID)
	second := teamName("builder-2", record.ID)
	labels := func(handle string) map[string]string {
		return map[string]string{labelProject: record.ID, labelRole: "builder", "chorus.handle": handle}
	}
	managed := labels(first)
	managed[labelManaged] = "true"
	fakes.core.add(hc.Terminal{Address: "ended-builder", State: hc.StateFinished, Labels: managed})
	fakes.core.add(hc.Terminal{Address: "user-session", State: hc.StateLive, Labels: labels(second)})
	observeCore(t, server, fakes)
	current := controlplane.TeamAssignments{
		Target: &genhighbay.BuildTarget{ID: "target"}, TargetReady: true,
		WorkerHasWork: map[string]bool{first: true, second: true},
		Unread: []controlplane.AssignmentGeneration{
			{Role: "builder", Handle: first, Generation: "repair-a", Delivery: controlplane.AssignmentUnreadWork},
			{Role: "builder", Handle: second, Generation: "repair-a", Delivery: controlplane.AssignmentUnreadWork},
		},
	}
	news := current
	news.Paused, news.WorkerWorkBlocked = true, true
	news.Unread = []controlplane.AssignmentGeneration{
		{Role: "builder", Handle: first, Generation: "closed-a", NoticeKind: controlplane.NoticeBuilderBuildEnded},
		{Role: "builder", Handle: second, Generation: "closed-b", NoticeKind: controlplane.NoticeBuilderBuildEnded},
	}
	channel := "#" + record.Team
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Agents = []*genchorus.Agent{{Handle: second, Channels: []string{channel}}}
	})
	observeChorus(t, server, fakes)
	readNews := func(context.Context) (controlplane.TeamAssignments, error) { return news, nil }
	paused, known := server.refreshAssignments(t.Context(), readNews)
	require.True(t, known)
	server.resumeManagedWorkers(t.Context(), readNews, paused)
	posted := fakes.chorus.posted()
	require.Len(t, posted, 1, "an attached, listening Builder gets the closure while the build is paused")
	assert.Contains(t, posted[0].Text, "@"+second+" Highbay: your build stopped or was replaced")
	assert.Empty(t, fakes.core.runs, "news cannot start the ended managed Builder")
	news.Paused, news.WorkerWorkBlocked = false, false
	ready, known := server.refreshAssignments(t.Context(), readNews)
	require.True(t, known)
	server.resumeManagedWorkers(t.Context(), readNews, ready)
	assert.Empty(t, fakes.core.runs, "the same news still cannot start a Builder when the build becomes ready")
	stopped, found := fakes.core.record("ended-builder")
	require.True(t, found)
	assert.Equal(t, hc.StateFinished, stopped.State)

	latest := current
	read := func(context.Context) (controlplane.TeamAssignments, error) { return latest, nil }
	server.team.observed.assignmentsRead(current, true)
	observed, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	attempt, ended := observed.EndedManagedWorkers[first]
	require.True(t, ended)
	assert.Empty(t, attempt, "the terminal ended before any automatic start")
	assert.NotContains(t, observed.EndedManagedWorkers, second)
	latest.Paused = true
	server.resumeManagedWorkers(t.Context(), read, current)
	assert.Empty(t, server.team.observed.resumes, "a pause saved after the observation wins")
	assert.Empty(t, fakes.core.runs)

	latest.Paused = false
	fakes.core.runErr = errors.New("launch failed")
	assert.True(t, server.resumeManagedWorkers(t.Context(), read, current), "a recorded failed attempt leaves manual recovery")
	assert.Equal(t, map[string]workerResume{first: {generation: "repair-a"}}, server.team.observed.resumes)
	observed, err = server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, controlplane.WorkerRestartAttempt{TargetID: current.Target.ID, Generation: "repair-a"},
		observed.EndedManagedWorkers[first], "a failed launch reports the exact attempted assignment")
	_, found = fakes.core.record("ended-builder")
	assert.True(t, found, "a failed launch leaves the ended managed session visible")

	fakes.core.runErr = nil
	server.resumeManagedWorkers(t.Context(), read, current)
	assert.Empty(t, fakes.core.runs, "a failed launch is tried only once for the same assignment")

	var tester string
	_, roles := server.currentTeam()
	for _, role := range roles {
		if role.Role == "test_writer" {
			tester = role.Handle
		}
	}
	require.NotEmpty(t, tester)
	fakes.core.add(hc.Terminal{Address: "ended-tester", State: hc.StateFinished, Labels: map[string]string{
		labelProject: record.ID, labelRole: "test_writer", "chorus.handle": tester, labelManaged: "true",
	}})
	observeCore(t, server, fakes)
	current.Unread = []controlplane.AssignmentGeneration{
		{Role: "builder", Handle: first, Generation: "repair-b", Delivery: controlplane.AssignmentUnreadWork},
		{Role: "test_writer", Generation: "test-repair", Delivery: controlplane.AssignmentUnreadWork},
	}
	current.TestWriterHasWork = true
	latest = current
	server.team.observed.assignmentsRead(current, true)
	server.resumeManagedWorkers(t.Context(), read, current)
	require.Len(t, fakes.core.runs, 2)
	assert.Equal(t, first, fakes.core.runs[0].Labels["chorus.handle"])
	assert.Equal(t, tester, fakes.core.runs[1].Labels["chorus.handle"])
	observed, err = server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, controlplane.WorkerRestartAttempt{
		TargetID: current.Target.ID, Generation: "repair-b", AwaitingTerminal: true,
	}, observed.EndedManagedWorkers[first], "the observation still shows the terminal the successful launch replaced")
	observeCore(t, server, fakes)
	observed, err = server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, observed.EndedManagedWorkers, first)
	_, found = fakes.core.record("ended-builder")
	assert.False(t, found, "successful recovery removes the finished managed terminal")
	attached, found := fakes.core.record("user-session")
	require.True(t, found)
	assert.Equal(t, hc.StateLive, attached.State)
	assert.Equal(t, labels(second), attached.Labels)
}
