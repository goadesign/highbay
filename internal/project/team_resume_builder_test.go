// This test covers automatic recovery without starting a replacement for a user's session.
package project

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// TestAutomaticBuilderResume checks the exact assigned role, retry bound, and
// fresh pause check through the project team's terminal owner.
func TestAutomaticBuilderResume(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: t.TempDir(), ServiceKey: "catalog"},
			{Slot: 2, Folder: t.TempDir(), ServiceKey: "loans"},
		},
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
			{Role: "builder", Handle: first, Generation: "repair-a"},
			{Role: "builder", Handle: second, Generation: "repair-a"},
		},
	}
	latest := current
	read := func(context.Context) (controlplane.TeamAssignments, error) { return latest, nil }
	var resumes builderResumes
	latest.Paused = true
	server.resumeManagedBuilders(t.Context(), read, current, &resumes)
	assert.Empty(t, resumes.attempted, "a pause saved after the observation wins")
	assert.Empty(t, fakes.core.runs)

	latest.Paused = false
	fakes.core.runErr = errors.New("launch failed")
	server.resumeManagedBuilders(t.Context(), read, current, &resumes)
	assert.Equal(t, map[string]string{first: "repair-a"}, resumes.attempted)
	_, found := fakes.core.record("ended-builder")
	assert.True(t, found, "a failed launch leaves the ended managed session visible")

	fakes.core.runErr = nil
	server.resumeManagedBuilders(t.Context(), read, current, &resumes)
	assert.Empty(t, fakes.core.runs, "a failed launch is tried only once for the same assignment")

	current.Unread[0].Generation = "repair-b"
	server.resumeManagedBuilders(t.Context(), read, current, &resumes)
	require.Len(t, fakes.core.runs, 1)
	assert.Equal(t, first, fakes.core.runs[0].Labels["chorus.handle"])
	_, found = fakes.core.record("ended-builder")
	assert.False(t, found, "successful recovery removes the finished managed terminal")
	attached, found := fakes.core.record("user-session")
	require.True(t, found)
	assert.Equal(t, hc.StateLive, attached.State)
	assert.Equal(t, labels(second), attached.Labels)
}
