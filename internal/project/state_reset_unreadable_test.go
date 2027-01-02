// This file checks the way out of a saved request this version cannot read:
// resetting the project, then checking a design again in the same folder.
package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResetLetsAProjectWithAnUnreadableRequestCheckADesignAgain opens a
// project whose saved request cannot be read. The Architect's design check is
// refused until the person resets the project. The next check in the same
// folder then starts from the project's own design.
func TestResetLetsAProjectWithAnUnreadableRequestCheckADesignAgain(t *testing.T) {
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

	// The check's own compiler stops at once. A settled check still proves that
	// Highbay accepted the draft and started on it.
	tools := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tools, "go"), []byte("#!/bin/sh\nexit 1\n"), 0o700))
	t.Setenv("PATH", tools+":/usr/bin:/bin")

	state := initializedState(t, root, workspace)
	guide := controlplane.WithPrincipal(context.Background(), controlplane.Principal{
		ID: state.Record.Owner, CallerID: "guide", Kind: controlplane.CallerGuide,
	})
	open := func(opened *State) *controlplane.ControlPlane {
		_, dependencies := fixtureTeam(t.Context())
		server, err := NewServer(opened, func() {}, dependencies)
		require.NoError(t, err)
		cp, err := newControlPlaneFixture(controlplane.Options{
			CardsDir: opened.CardsDir(), WorkspaceDir: workspace,
			Team: &controlplane.TeamBinding{Owner: opened.Record.Owner, Service: server},
		})
		require.NoError(t, err)
		return cp
	}
	cp := open(state)
	_, err := cp.RefreshStory(guide)
	require.NoError(t, err, "the project's first design check starts")

	name := sha256.Sum256([]byte("refunds"))
	require.NoError(t, os.WriteFile(
		filepath.Join(state.CardsDir(), hex.EncodeToString(name[:])+".json"), []byte(`{}`), 0o600))
	_, err = cp.RefreshStory(guide)
	require.ErrorContains(t, err, "could not read every saved design")
	require.NoError(t, cp.Close())

	plan, err := state.InspectReset(t.Context())
	require.NoError(t, err)
	lock, err := state.Reopen(t.Context(), state.Record.ID)
	require.NoError(t, err)
	require.NoError(t, state.Reset(t.Context(), lock, plan))
	require.NoError(t, lock.Close())
	require.NoError(t, plan.Close())

	fresh := initializedState(t, root, workspace)
	cp = open(fresh)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	_, err = cp.RefreshStory(guide)
	require.NoError(t, err, "a design check starts again after the reset")
}
