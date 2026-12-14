// This file tests how a Builder's assignment read reports interrupted Git replay.
package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestBuilderAssignmentReportsInterruptedReplay keeps the assignment and its
// commits in place until a person can resolve the Git interruption. It uses
// real Git for the first resumed read and for verifying the rebased checkout.
func TestBuilderAssignmentReportsInterruptedReplay(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { assert.NoError(t, tracer.Shutdown(context.Background())) })
	repo, project, cp := reviewProject(t, Options{TracerProvider: tracer})
	card := buildableChange(t, cp, "first-read")
	saved := saveStudioWorkerBuildFixture(t, cp, card)
	copyDir := filepath.Join(project, testwriter.BuilderSlotRole(0).Folder)
	sliceBranch := testwriter.SliceBranch(saved.Number, "shop")
	const authored = "services/shop/replay.go"
	const authoredText = "package shop\n\nconst replay = true\n"
	writeWorkspaceFiles(t, copyDir, map[string]string{authored: authoredText})
	productionBuildGit(t, copyDir, "add", "--", authored)
	productionBuildGit(t, copyDir, "commit", "-m", "Keep the Builder's work")
	originalTip := productionBuildGit(t, copyDir, "rev-parse", "HEAD")
	const baseFile = "new-base.txt"
	const inventory = "gen/highbay_imports.json"
	writeWorkspaceFiles(t, project, map[string]string{
		baseFile: "new base\n",
		inventory: `{"shop":{"service_package":"gen/shop","composition":"highbay","implementation_dir":"services/shop",
			"command_dir":"services/shop/cmd/shop","generated":[],"clients":[]}}`,
	})
	productionBuildGit(t, repo, "add", "--", baseFile, inventory)
	productionBuildGit(t, repo, "commit", "-m", "Advance the shared base")
	newBase := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "branch", testwriter.BaseBranch(saved.Number, 1), newBase)
	saved.BaseGeneration = 1
	saved.BaseCommits[1] = newBase
	saved.Slices[0].PendingBaseGen = new(1)
	require.NoError(t, cp.cards.saveOpenBuild(saved))

	// Interrupt only merge-tree, before Git has written any object that
	// another read could reuse. Every other Git command still runs normally.
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	marker := filepath.Join(bin, "merge-started")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
for arg do
    if [ "$arg" = merge-tree ]; then
        case "$HIGHBAY_BUILDER_REPLAY_FAULT" in
            killed) kill -KILL "$$" ;;
            deadline) : > "$HIGHBAY_BUILDER_REPLAY_MARKER"; exec sleep 30 ;;
        esac
    fi
done
exec "$HIGHBAY_BUILDER_REAL_GIT" "$@"
`), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HIGHBAY_BUILDER_REAL_GIT", realGit)
	t.Setenv("HIGHBAY_BUILDER_REPLAY_MARKER", marker)
	t.Setenv("HIGHBAY_BUILDER_REPLAY_FAULT", "killed")
	server := roleServer(t, cp)
	const next = " Call get_builder_assignment once more. If Git still cannot prepare your copy, use ask_person so the person can check Git and system load on the Highbay machine. Read your assignment after they reply."
	const stopped = "Git stopped while Highbay prepared your working folder." + next

	status, body := httpCall(t, server.URL, "builder", http.MethodGet, "/assignments/builder", "")
	assert.Equal(t, http.StatusConflict, status)
	var refusal struct{ Name, Message string }
	require.NoError(t, json.Unmarshal([]byte(body), &refusal))
	assert.Equal(t, "working_copy_busy", refusal.Name)
	assert.Equal(t, stopped, refusal.Message)
	failure, result := mcpToolCall(t, server.URL, "builder", "get_builder_assignment", "{}")
	assert.Equal(t, stopped, failure, "an unchanged blocker still gives the person the next action")
	assert.Empty(t, result)

	t.Setenv("HIGHBAY_BUILDER_REPLAY_FAULT", "deadline")
	ctx, cancel := context.WithTimeout(asCaller("alice@example.com", CallerBuilder), 2*time.Second)
	defer cancel()
	_, err = cp.GetBuilderAssignment(ctx)
	require.FileExists(t, marker, "Git must reach the replay before the deadline")
	assertRefused(t, err, "working_copy_busy")
	assert.EqualError(t, err, "Highbay ran out of time preparing your working folder."+next)

	cancelMarker := filepath.Join(bin, "merge-to-cancel")
	t.Setenv("HIGHBAY_BUILDER_REPLAY_MARKER", cancelMarker)
	caller, stop := context.WithCancel(asCaller("alice@example.com", CallerBuilder))
	defer stop()
	canceled := make(chan error, 1)
	go func() {
		_, err := cp.GetBuilderAssignment(caller)
		canceled <- err
	}()
	require.Eventually(t, func() bool {
		_, err := os.Stat(cancelMarker)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "Git must reach the replay before cancellation")
	stop()
	select {
	case err := <-canceled:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("canceling the caller did not stop Git")
	}

	var faults []string
	for _, span := range spans.Ended() {
		if span.Name() != "highbay.controlplane.get_builder_assignment" {
			continue
		}
		assert.Equal(t, codes.Error, span.Status().Code)
		for _, event := range span.Events() {
			for _, attr := range event.Attributes {
				if attr.Key == "exception.message" {
					faults = append(faults, attr.Value.AsString())
				}
			}
		}
	}
	require.Len(t, faults, 4)
	assert.Contains(t, faults[0], "signal: killed")
	assert.Contains(t, faults[2], context.DeadlineExceeded.Error())
	assert.Contains(t, faults[3], context.Canceled.Error())

	pending, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	assert.False(t, pending.Slices[0].Read)
	assert.Equal(t, 0, pending.Slices[0].BaseGeneration)
	assert.Equal(t, new(1), pending.Slices[0].PendingBaseGen)
	assert.Equal(t, originalTip, productionBuildGit(t, copyDir, "rev-parse", "HEAD"))
	assert.Empty(t, productionBuildGit(t, copyDir, "status", "--porcelain"))
	assert.NoFileExists(t, filepath.Join(copyDir, baseFile))

	// Once the interruption is resolved, a new read returns the same
	// assignment with the Builder's commit applied over the current base.
	t.Setenv("HIGHBAY_BUILDER_REPLAY_FAULT", "")
	failure, result = mcpToolCall(t, server.URL, "builder", "get_builder_assignment", "{}")
	require.Empty(t, failure)
	assert.Equal(t, `"assigned"`, jsonAt(t, result, "work", "state"))
	assert.Equal(t, `"first-read"`, jsonAt(t, result, "work", "assignment", "change_id"))
	folder, err := json.Marshal(copyDir)
	require.NoError(t, err)
	assert.JSONEq(t, string(folder), jsonAt(t, result, "work", "assignment", "working_folder"))
	recovered, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, saved.AttemptID, recovered.AttemptID)
	assert.True(t, recovered.Slices[0].Read)
	assert.Equal(t, 1, recovered.Slices[0].BaseGeneration)
	assert.Nil(t, recovered.Slices[0].PendingBaseGen)
	assert.Equal(t, sliceBranch, productionBuildGit(t, copyDir, "branch", "--show-current"))
	assert.Equal(t, newBase, productionBuildGit(t, copyDir, "rev-parse", "HEAD^"))
	contents, err := os.ReadFile(filepath.Join(copyDir, authored))
	require.NoError(t, err)
	assert.Equal(t, authoredText, string(contents))
	assert.FileExists(t, filepath.Join(copyDir, baseFile))
}
