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
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// TestViewsPageShowsWorkingCopyFilesInARealBrowser inspects a current file
// and goes back to its row on a phone and to the review on desktop. A later
// target of the same build then keeps the owner's keyboard place, including
// when the owner adds a change from Build and when that change is set aside.
// A new numbered build closes the files and gives focus to its heading.
// A recheck that still has a blocker keeps focus and the next Tab destination.
func TestViewsPageShowsWorkingCopyFilesInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	fixture, review := newWorkingCopyPageFixture(t)
	review.Folder = ".highbay-build/" + strings.Repeat("local-shipment-work-", 6) + "copy"
	longBranchPrefix := "working/" + strings.Repeat("shipments-", 6)
	checkoutBranch := longBranchPrefix + "reviewed/part/rate"
	review.Checkout = genhighbay.NewWorkingCopyCheckoutOnBranch(&genhighbay.WorkingCopyBranch{Name: checkoutBranch})
	review.ExpectedBranch = longBranchPrefix + "assigned/part/rate"
	checkedCommit := strings.Repeat("e", 40)
	// A second agreed change the owner adds from Build later in the journey,
	// and a third dependent change used to test setting aside the middle request
	// of an A/B/C build while keyboard focus has moved on to C.
	const additionTitle = "Hold refunds for returns"
	const dependentTitle = "Notify buyers of held refunds"
	guide, user := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	proposed := mustPropose(t, fixture.ControlPlane, guide, "returns", additionTitle, refundAnalysis(additionTitle))
	addition, err := fixture.ControlPlane.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposed.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	depProposed := mustPropose(t, fixture.ControlPlane, guide, "refund-notices", dependentTitle, refundAnalysis(dependentTitle))
	dependent, err := fixture.ControlPlane.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: depProposed.ChangeID, RequestRevision: depProposed.RequestRevision,
		Answers: map[string]string{}, Examples: depProposed.Examples,
	})
	require.NoError(t, err)
	afterSetAside := genhighbay.BuildTargetID(strings.Repeat("a", 32))
	journey := &workingCopyBuildJourney{
		startedAt:     time.Unix(1, 0).UTC().Format(time.RFC3339),
		afterSetAside: afterSetAside,
	}
	ps := startPageServer(t, checkedWorkingCopyPageFixture{fixture, checkedCommit, journey})
	recheck := fmt.Sprintf("POST /build/target/%s/working-copy-reviews/%s/check", fixture.progress.Target.ID, review.ID)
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
	ps.act("next-target", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		journey.nextTarget(fixture, fixture.progress.Target.Agreements)
	})
	// offer-addition makes the second change ready, so Build offers Add to
	// this build now; AddToBuild then makes it the build's design source.
	// Offering it again after it was set aside resumes it.
	ps.act("offer-addition", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		journey.addition = &genhighbay.BuildAgreement{ChangeID: addition.ChangeID, RequestRevision: addition.RequestRevision}
		journey.setAside = slices.DeleteFunc(journey.setAside, func(item *genhighbay.BuildAgreement) bool {
			return item.ChangeID == addition.ChangeID && item.RequestRevision == addition.RequestRevision
		})
		if !slices.ContainsFunc(fixture.summaries,
			func(summary *genhighbay.AgreedChangeSummary) bool { return summary.ChangeID == addition.ChangeID }) {
			fixture.summaries = append(fixture.summaries, &genhighbay.AgreedChangeSummary{
				ChangeID: addition.ChangeID, RequestRevision: addition.RequestRevision, Summary: additionTitle,
			})
		}
	})
	// include-dependent-pair puts [base, addition, dependent] into the active
	// target so setting aside addition drops dependent into Waiting requests as
	// an order blocker, matching build_target_set_aside.go and build_agreements.go.
	ps.act("include-dependent-pair", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		addRef := &genhighbay.BuildAgreement{ChangeID: addition.ChangeID, RequestRevision: addition.RequestRevision}
		depRef := &genhighbay.BuildAgreement{ChangeID: dependent.ChangeID, RequestRevision: dependent.RequestRevision}
		journey.addition = nil
		journey.dependent = depRef
		journey.dependentPreparing = false
		journey.setAside = slices.DeleteFunc(journey.setAside, func(item *genhighbay.BuildAgreement) bool {
			return (item.ChangeID == addRef.ChangeID && item.RequestRevision == addRef.RequestRevision) ||
				(item.ChangeID == depRef.ChangeID && item.RequestRevision == depRef.RequestRevision)
		})
		for _, entry := range []struct {
			ref   *genhighbay.BuildAgreement
			title string
		}{
			{ref: addRef, title: additionTitle},
			{ref: depRef, title: dependentTitle},
		} {
			if !slices.ContainsFunc(fixture.summaries,
				func(summary *genhighbay.AgreedChangeSummary) bool { return summary.ChangeID == entry.ref.ChangeID }) {
				fixture.summaries = append(fixture.summaries, &genhighbay.AgreedChangeSummary{
					ChangeID: entry.ref.ChangeID, RequestRevision: entry.ref.RequestRevision, Summary: entry.title,
				})
			}
		}
		base := fixture.progress.Target.Agreements[0]
		journey.nextTarget(fixture, []*genhighbay.BuildAgreement{base, addRef, depRef})
	})
	// new-build replaces the open build with a new numbered build: its start
	// time and target change, and the new build starts active.
	ps.act("new-build", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		journey.startedAt = time.Unix(2, 0).UTC().Format(time.RFC3339)
		journey.nextTarget(fixture, fixture.progress.Target.Agreements)
		fixture.progress.Paused = false
	})
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"change": fixture.merged.Agreements[0].ChangeID, "checked_copy_commit": checkedCommit,
		"checkout_folder": review.Folder, "checkout_branch": checkoutBranch, "build_branch": review.ExpectedBranch,
		"working_copy_review": true, "capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
		"working_copy_recheck": recheck,
		"working_copy_pause":   fmt.Sprintf("POST /build/target/%s/pause", afterSetAside),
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
	commit  string
	journey *workingCopyBuildJourney
}

// workingCopyBuildJourney holds what the journey's later steps change in the
// open build, under the fixture's lock.
type workingCopyBuildJourney struct {
	// addition is the agreed change Build offers to add, until it is added.
	addition *genhighbay.BuildAgreement
	// dependent is the third agreed change included after addition for the
	// A/B/C removed-dependent-row check.
	dependent *genhighbay.BuildAgreement
	// dependentPreparing reports that setting aside addition moved dependent
	// out of the build into PreparingAgreements as the order blocker.
	dependentPreparing bool
	// startedAt is the open build's start time; only a new numbered build
	// changes it.
	startedAt string
	// targets numbers the successor targets the journey accepted.
	targets int
	// afterSetAside is the explicit target ID assigned by SetAsideChange so the
	// follow-up Pause gate binds to that target regardless of earlier steps.
	afterSetAside genhighbay.BuildTargetID
	// setAside lists the agreements SetAsideChange set aside, which every
	// later workspace read lists under Set aside.
	setAside []*genhighbay.BuildAgreement
}

// CheckBuildWorkingCopy returns the current observation when the files still
// block the switch. It accepts only the review the existing window can show.
func (fixture checkedWorkingCopyPageFixture) CheckBuildWorkingCopy(
	_ context.Context, p *genhighbay.CheckBuildWorkingCopyPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.progress.Target.ID != p.TargetID || len(fixture.progress.WorkerBlockers) == 0 {
		return nil, genhighbay.MakeConflict(errors.New("the fixture review changed"))
	}
	review, ok := fixture.progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	if !ok || review.ID != p.ReviewID {
		return nil, genhighbay.MakeConflict(errors.New("the fixture review changed"))
	}
	return fixture.progress, nil
}

// GetWorkspace reports the journey's ready change, waiting outside the build
// and eligible to add, and the build's start time.
func (fixture checkedWorkingCopyPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.buildOperationsPageFixture.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.journey.addition != nil {
		workspace.WaitingAgreements = []*genhighbay.BuildAgreement{fixture.journey.addition}
		workspace.ReadyAgreements = []*genhighbay.BuildAgreement{fixture.journey.addition}
	}
	if fixture.journey.dependent != nil && fixture.journey.dependentPreparing {
		workspace.PreparingAgreements = []*genhighbay.BuildAgreement{fixture.journey.dependent}
		workspace.WaitingAgreementDetails.OrderBlocker = fixture.journey.dependent
	}
	if workspace.OpenBuild != nil {
		workspace.OpenBuild.StartedAt = fixture.journey.startedAt
	}
	workspace.SetAsideAgreements = append(workspace.SetAsideAgreements, fixture.journey.setAside...)
	return workspace, nil
}

// AddToBuild accepts exactly the offered change on the target the page showed.
func (fixture checkedWorkingCopyPageFixture) AddToBuild(
	_ context.Context, p *genhighbay.AddToBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	base, current := p.Base.AsCurrentTarget()
	addition := fixture.journey.addition
	if !current || base.TargetID != fixture.progress.Target.ID || addition == nil || len(p.Agreements) != 1 ||
		*p.Agreements[0] != *addition {
		return nil, genhighbay.MakeConflict(errors.New("the page did not add the offered change to the shown target"))
	}
	fixture.journey.addition = nil
	fixture.journey.nextTarget(fixture.buildOperationsPageFixture,
		append(slices.Clone(fixture.progress.Target.Agreements), addition))
	return fixture.progress, nil
}

// SetAsideChange sets a waiting or preparing change aside, or accepts the
// build's next target with only agreements before the one set aside, matching
// setAsideAgreement's prefix retention.
func (fixture checkedWorkingCopyPageFixture) SetAsideChange(
	_ context.Context, p *genhighbay.SetAsideChangePayload,
) (*genhighbay.SetAsideChangeResult, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if _, waiting := p.From.AsWaiting(); waiting {
		if fixture.journey.dependent != nil && fixture.journey.dependentPreparing &&
			*p.Agreement == *fixture.journey.dependent {
			dep := fixture.journey.dependent
			fixture.journey.dependent = nil
			fixture.journey.dependentPreparing = false
			fixture.journey.setAside = append(fixture.journey.setAside, dep)
			return &genhighbay.SetAsideChangeResult{Build: "unchanged"}, nil
		}
		addition := fixture.journey.addition
		if addition == nil || *p.Agreement != *addition {
			return nil, genhighbay.MakeConflict(errors.New("the page did not set aside the waiting change"))
		}
		fixture.journey.addition = nil
		fixture.journey.setAside = append(fixture.journey.setAside, addition)
		return &genhighbay.SetAsideChangeResult{Build: "unchanged"}, nil
	}
	agreements := fixture.progress.Target.Agreements
	base, current := p.From.AsCurrentTarget()
	index := slices.IndexFunc(agreements, func(item *genhighbay.BuildAgreement) bool { return *item == *p.Agreement })
	if !current || base.TargetID != fixture.progress.Target.ID || index <= 0 {
		return nil, genhighbay.MakeConflict(errors.New("the page did not set aside a non-first change of the shown target"))
	}
	fixture.journey.setAside = append(fixture.journey.setAside, agreements[index])
	for _, dropped := range agreements[index+1:] {
		if fixture.journey.dependent != nil && *dropped == *fixture.journey.dependent {
			fixture.journey.dependentPreparing = true
		}
	}
	fixture.journey.nextTarget(fixture.buildOperationsPageFixture, slices.Clone(agreements[:index]))
	fixture.progress.Target.ID = fixture.journey.afterSetAside
	return &genhighbay.SetAsideChangeResult{Build: "stays_open"}, nil
}

// nextTarget accepts the build's next target with agreements. The caller
// holds the fixture's lock.
func (journey *workingCopyBuildJourney) nextTarget(
	fixture *buildOperationsPageFixture, agreements []*genhighbay.BuildAgreement,
) {
	journey.targets++
	progress := *fixture.progress
	target := *progress.Target
	target.ID = genhighbay.BuildTargetID(fmt.Sprintf("%032x", journey.targets))
	target.Agreements = agreements
	progress.Target = &target
	fixture.progress = &progress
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
	// The unchanged rows wrap when the checked file moves into a docked pane.
	rows := strings.Repeat("RATE-LINE  zone 7   cents 988   tracked shipment\n", 169)
	detail.Before.Content.SetText(genhighbay.FileTextContentBranchText("7\n" + rows))
	detail.After.Content.SetText(genhighbay.FileTextContentBranchText("8\n" + rows))
	detail.Patch.Content.SetPatch("@@ -1 +1 @@\n-7\n+8\n")
	return detail, nil
}
