//go:build browser && (darwin || linux)

// This test renders the Build file review and its return states in Chromium.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// TestViewsPageShowsWorkingCopyFilesInARealBrowser inspects a current file
// and goes back to its row on a phone and to the review on desktop. A later
// target of the same build then keeps the owner's keyboard place.
func TestViewsPageShowsWorkingCopyFilesInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	fixture, review := newWorkingCopyPageFixture(t)
	review.Folder = ".highbay-build/" + strings.Repeat("local-shipment-work-", 6) + "copy"
	checkedCommit := strings.Repeat("e", 40)
	ps := startPageServer(t, checkedWorkingCopyPageFixture{fixture, checkedCommit})
	ps.act("finish-copy-check", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		slice := *fixture.slice
		slice.State, slice.SliceCommit = "checked", &checkedCommit
		fixture.slice = &slice
		progress := *fixture.progress
		progress.WorkerBlockers = []*genhighbay.BuildWorkerBlocker{}
		fixture.progress = &progress
	})
	// next-target gives the same build its next target, as a dependency
	// update does: the workspace keeps the build's start time.
	targets := 0
	ps.act("next-target", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		targets++
		progress := *fixture.progress
		target := *progress.Target
		target.ID = genhighbay.BuildTargetID(fmt.Sprintf("%032x", targets))
		progress.Target = &target
		fixture.progress = &progress
	})
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"checked_copy_commit": checkedCommit,
		"working_copy_review": true, "capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	input := filepath.Join(t.TempDir(), "working-copy.json")
	require.NoError(t, os.WriteFile(input, raw, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", input).CombinedOutput()
	require.NoError(t, err, "%s", output)
}

// checkedWorkingCopyPageFixture serves the immutable checked file only after
// the Build fixture replaces its live slice with the saved checked result.
type checkedWorkingCopyPageFixture struct {
	*buildOperationsPageFixture
	commit string
}

func (fixture checkedWorkingCopyPageFixture) ListServiceCommitFiles(
	_ context.Context, p *genhighbay.ListServiceCommitFilesPayload,
) (*genhighbay.ServiceCommitFiles, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.slice.State != "checked" || p.TargetID != fixture.progress.Target.ID ||
		p.ServiceKey != fixture.slice.ServiceKey {
		return nil, genhighbay.MakeNotFound(errors.New("the fixture has no checked service"))
	}
	return &genhighbay.ServiceCommitFiles{
		Base:   genhighbay.RepositoryCommit(strings.Repeat("b", 40)),
		Commit: genhighbay.RepositoryCommit(fixture.commit), Total: 1,
		Files: []*genhighbay.ServiceCommitFile{{Key: gitPathKey("rate.txt"), Name: "rate.txt", Status: "M"}},
	}, nil
}

func (fixture checkedWorkingCopyPageFixture) GetServiceCommitFile(
	ctx context.Context, p *genhighbay.GetServiceCommitFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	list, err := fixture.ListServiceCommitFiles(ctx, &genhighbay.ListServiceCommitFilesPayload{
		TargetID: p.TargetID, ServiceKey: p.ServiceKey,
	})
	if err != nil {
		return nil, err
	}
	if p.Commit != list.Commit || p.File != list.Files[0].Key {
		return nil, genhighbay.MakeConflict(errors.New("the browser did not select the checked file from the listing"))
	}
	detail := &genhighbay.FileChangeDetail{
		Before: &genhighbay.FileText{}, After: &genhighbay.FileText{}, Patch: &genhighbay.FilePatch{},
	}
	detail.Before.Content.SetText("7\n")
	detail.After.Content.SetText("8\n")
	detail.Patch.Content.SetPatch("@@ -1 +1 @@\n-7\n+8\n")
	return detail, nil
}
