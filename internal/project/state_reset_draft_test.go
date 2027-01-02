// This file checks that a project can design again after a reset: the old
// draft folder is kept beside the one the new project makes.
package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResetKeepsTheDraftAndLetsTheNextProjectDesign resets a project whose
// Architect has unsaved design edits. The first try stops right after it moved
// the draft, and the second finishes. The new project's first design check
// then makes its own draft from the project's files.
func TestResetKeepsTheDraftAndLetsTheNextProjectDesign(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, "design"), 0o700))
	for name, content := range map[string]string{
		"go.mod":           "module example.com/orders\n\ngo 1.24\n",
		"go.sum":           "",
		"design/design.go": "package design\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(workspace, filepath.FromSlash(name)), []byte(content), 0o600))
	}
	resetTestGit(t, workspace, "add", "--", "go.mod", "go.sum", "design/design.go")
	resetTestGit(t, workspace, "commit", "--quiet", "-m", "Add the design")

	// The check's own compiler stops at once. A started check still proves
	// that Highbay accepted the draft.
	tools := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tools, "go"), []byte("#!/bin/sh\nexit 1\n"), 0o700))
	t.Setenv("PATH", tools+":/usr/bin:/bin")

	startDesignCheck := func(state *State) {
		_, dependencies := fixtureTeam(t.Context())
		server, err := NewServer(state, func() {}, dependencies)
		require.NoError(t, err)
		cp, err := newControlPlaneFixture(controlplane.Options{
			CardsDir: state.CardsDir(), WorkspaceDir: workspace,
			Team: &controlplane.TeamBinding{Owner: state.Record.Owner, Service: server},
		})
		require.NoError(t, err)
		_, refreshErr := cp.RefreshStory(controlplane.WithPrincipal(context.Background(), controlplane.Principal{
			ID: state.Record.Owner, CallerID: "guide", Kind: controlplane.CallerGuide,
		}))
		require.NoError(t, cp.Close())
		require.NoError(t, refreshErr)
	}
	state := initializedState(t, root, workspace)
	startDesignCheck(state)
	const edited = "package design\n\n// An edit nobody saved.\n"
	draft := filepath.Join(workspace, ".highbay-draft", "design", "design.go")
	require.NoError(t, os.WriteFile(draft, []byte(edited), 0o600))

	reset := func(want controlplane.DraftMove) error {
		plan, err := state.InspectReset(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want, plan.Scope.Draft)
		lock, err := state.Reopen(t.Context(), state.Record.ID)
		require.NoError(t, err)
		resetErr := state.Reset(t.Context(), lock, plan)
		require.NoError(t, lock.Close())
		require.NoError(t, plan.Close())
		return resetErr
	}
	// A folder at the name the saved state moves to stops the reset after it
	// moved the draft.
	obstacle := filepath.Join(root, retiredProjectPrefix+state.Record.ID)
	require.NoError(t, os.Mkdir(obstacle, 0o700))
	old := filepath.Join(workspace, ".highbay-draft-old")
	require.ErrorContains(t, reset(controlplane.DraftMove{From: ".highbay-draft", To: ".highbay-draft-old"}),
		"The Architect's draft is now in "+old+". Reset kept the saved project. To try the reset again, run highbay reset")
	assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
	require.NoError(t, os.Remove(obstacle))
	require.NoError(t, reset(controlplane.DraftMove{}))
	assert.NoDirExists(t, state.Dir)

	startDesignCheck(initializedState(t, root, workspace))
	kept, err := os.ReadFile(filepath.Join(old, "design", "design.go"))
	require.NoError(t, err)
	assert.Equal(t, edited, string(kept))
	fresh, err := os.ReadFile(draft)
	require.NoError(t, err)
	assert.Equal(t, "package design\n", string(fresh))
	assert.Empty(t, resetTestGit(t, workspace, "status", "--porcelain"), "Git ignores both drafts")
}
