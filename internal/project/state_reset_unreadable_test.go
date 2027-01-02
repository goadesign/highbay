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

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResetLetsAProjectWithAnUnreadableRequestCheckADesignAgain opens a
// project whose agreed request and its submitted text cannot be read while a
// Builder's working copy holds uncommitted work. The Architect's design check
// is refused until the person resets the project. The reset leaves the working
// copy alone, and the next check in the same folder starts from the project's
// own design.
func TestResetLetsAProjectWithAnUnreadableRequestCheckADesignAgain(t *testing.T) {
	root := physicalTempDir(t)
	require.NoError(t, os.Chmod(root, 0o700))
	workspace := resetTestRepository(t, filepath.Join(physicalTempDir(t), "workspace"))

	// The check's own compiler stops at once. A settled check still proves that
	// Highbay accepted the draft and started on it.
	tools := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tools, "go"), []byte("#!/bin/sh\nexit 1\n"), 0o700))
	t.Setenv("PATH", tools+":/usr/bin:/bin")

	state := initializedState(t, root, workspace)
	guide := controlplane.WithPrincipal(context.Background(), controlplane.Principal{
		ID: state.Record.Owner, CallerID: "guide", Kind: controlplane.CallerGuide,
	})
	user := controlplane.WithPrincipal(context.Background(), controlplane.Principal{
		ID: state.Record.Owner, CallerID: "user", Kind: controlplane.CallerUser,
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

	// Agree a request. The folder has no Go module yet, so its proposal needs
	// no design check.
	const words = "Refunds up to $50 are instant."
	brief, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: words}))
	require.NoError(t, err)
	proposed, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID,
		Analysis: &genhighbay.CP1Analysis{
			Summary: words, Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
				ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{},
		},
	}))
	require.NoError(t, err)
	_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: brief.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)

	// Add the design, check it once and give the request's build a working copy
	// with uncommitted work.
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
	_, err = cp.RefreshStory(guide)
	require.NoError(t, err, "the project's first design check starts")
	role := testwriter.BuilderSlotRole(0)
	branch := testwriter.SliceBranch(1, "orders")
	workingCopy, err := testwriter.MakeCopy(t.Context(), workspace, role, branch, resetTestGit(t, workspace, "rev-parse", "HEAD"))
	require.NoError(t, err)
	uncommitted := filepath.Join(workingCopy.Dir(), "refund.go")
	require.NoError(t, os.WriteFile(uncommitted, []byte("package orders\n"), 0o600))

	// Damage the request and the text submitted for it.
	name := sha256.Sum256([]byte(brief.ChangeID))
	saved := hex.EncodeToString(name[:])
	require.NoError(t, os.WriteFile(filepath.Join(state.CardsDir(), saved+".json"), []byte(`{}`), 0o600))
	require.NoError(t, os.WriteFile(
		filepath.Join(state.CardsDir(), "briefs", saved, "brief.json"), []byte(`{`), 0o600))
	_, err = cp.RefreshStory(guide)
	require.ErrorContains(t, err, "Highbay can't read a saved request, so it can't work on this design.")
	require.ErrorContains(t, err, "run highbay reset in the project folder")
	require.NoError(t, cp.Close())

	plan, err := state.InspectReset(t.Context())
	require.NoError(t, err)
	lock, err := state.Reopen(t.Context(), state.Record.ID)
	require.NoError(t, err)
	require.NoError(t, state.Reset(t.Context(), lock, plan))
	require.NoError(t, lock.Close())
	require.NoError(t, plan.Close())
	assert.FileExists(t, uncommitted, "the reset leaves the build's working copy alone")
	assert.Equal(t, branch, resetTestGit(t, workingCopy.Dir(), "symbolic-ref", "--short", "HEAD"))

	fresh := initializedState(t, root, workspace)
	cp = open(fresh)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	_, err = cp.RefreshStory(guide)
	require.NoError(t, err, "a design check starts again after the reset")
}
