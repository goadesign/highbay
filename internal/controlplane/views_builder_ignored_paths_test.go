// This file follows the ignored-path review through the served Build workspace.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// ignoredPathsPageFixture serves saved mixed findings and a separate live
// names list. It leaves ordinary file reads on the shared page fixture.
type ignoredPathsPageFixture struct {
	*buildOperationsPageFixture
	live        []string
	listingBusy bool
}

// TestViewsPageShowsIgnoredPathsWithoutOpeningFiles proves that a mixed review
// keeps ordinary links, makes every ignored collision locatable and keeps
// the same recheck control while its ordinary blocker clears.
func TestViewsPageShowsIgnoredPathsWithoutOpeningFiles(t *testing.T) {
	t.Parallel()
	base, review := newWorkingCopyPageFixture(t)
	paths := make([]string, 17)
	for i := range paths {
		paths[i] = fmt.Sprintf("eval/gen/shipments/assets/input-%02d", i)
	}
	review.IgnoredPathCount = new(len(paths))
	fixture := &ignoredPathsPageFixture{buildOperationsPageFixture: base, live: paths[1:], listingBusy: true}
	ps := startPageServer(t, fixture)
	ps.act("updated-bundle", func() {
		ps.mu.Lock()
		ps.browserBuild = strings.Repeat("f", 64)
		ps.mu.Unlock()
	})
	runPageScript(t, ps, map[string]any{
		"target": base.progress.Target.ID, "review": review.ID, "paths": paths,
	}, `
let page = await openPage(origin, { link: input.link, search: "?view=build" });
const selector = '[data-copy-review="' + input.review + '"]';
const namesRoute = "/build/target/" + input.target + "/working-copy-reviews/" + input.review + "/ignored-paths";
const checkRoute = "/build/target/" + input.target + "/working-copy-reviews/" + input.review + "/check";
const fileRoute = "/build/target/" + input.target + "/services/shipments/working-copy/files";
const heading = () => page.$(selector + " [data-copy-review-heading]");
const named = label => page.$$(selector + " button").find(item => item.textContent.trim() === label);

await until(() => heading()?.textContent === "Uncommitted and ignored files block the branch switch",
  "the mixed review lost one of its remedies");
await control(origin, "act", { key: "updated-bundle" });
page.setHidden(false);
await until(() => page.$("#highbay-update-reload"), "the old tab did not prompt the owner to reload");
const oldPage = page;
page = await openPage(origin, { storage: oldPage.win.localStorage, search: "?view=build" });
oldPage.close();
await until(() => heading()?.textContent === "Uncommitted and ignored files block the branch switch" &&
  !page.$("#highbay-update-reload"), "reopening with the current page lost the saved mixed review");

page.$("#highbay-needs-you-toggle").click();
await until(() => page.text("#highbay-needs-you-tray").includes("2 uncommitted files, 17 ignored files"),
  "Needs you lost the separate counts");
page.$$("#highbay-needs-you-tray a").find(item => item.textContent.includes("working copy")).click();
await until(() => page.$(":focus") === heading(), "Needs you did not focus the saved review");

const ignoredList = selector + ' [aria-label="Ignored paths"]';
expect(!page.$(ignoredList) && !page.text(selector).includes(input.paths[0]) &&
  named("Copy folder") !== undefined, "the saved review exposed an ignored file label");
expect(page.sent("GET", namesRoute).length === 0 && page.sent("GET", fileRoute).length === 0,
  "opening the review read a live listing");
named("Show current ignored paths").click();
const retry = await until(() => named("Reopen current paths"), "the busy listing had no retry action");
retry.focus();
retry.click();
await until(() => page.sent("GET", namesRoute).length === 2 && !retry.getAttribute("aria-disabled"),
  "reopening the busy list did not finish");
expect(page.$(":focus") === retry, "reopening the busy list lost focus");
const check = named("Check again");
check.click();
await until(() => page.text(ignoredList).includes(input.paths[16]),
  "an unchanged saved review did not refresh its open live ignored-path list");
expect(named("Check again") === check, "refreshing the live paths replaced Check again");
expect(!page.text(ignoredList).includes(input.paths[0]) && page.text(selector).includes("17 ignored files from the last check."),
  "the live list changed the saved observation or mislabeled an old path");
expect(!page.$(ignoredList + " button") && page.sent("GET", fileRoute).length === 0 &&
  page.sent("POST", checkRoute).length === 1, "reading ignored names used the changed-files route or rechecked the review");

const ordinary = page.$(selector + ' button[aria-label="Open rate.txt"]');
expect(ordinary !== undefined, "the mixed review lost its ordinary file link");
ordinary.click();
await until(() => page.text(".build-copy-file-detail h3") === "rate.txt", "ordinary link did not open the exact file");
page.$('.dp-head button[aria-label="Close Shipments Builder’s files"]').click();
await until(() => !page.$(".dp") && page.$(":focus") === ordinary, "closing the ordinary file lost focus");

check.click();
await until(() => heading()?.textContent === "Ignored files block the branch switch", "the review did not keep the ignored blocker");
expect(page.$(selector + " [data-copy-review-check]") === check &&
  !page.text(selector).includes("Commit or stash") && named("Hide current ignored paths") !== undefined,
  "the recheck replaced the control, closed the disclosure, or offered the wrong remedy");
check.click();
await until(() => !page.$(selector), "the review stayed after both blockers cleared");
page.close();
`)
}

// ListBuildIgnoredCollisionPaths returns only the live fixture names. It
// intentionally differs from the saved count sent in the workspace.
func (fixture *ignoredPathsPageFixture) ListBuildIgnoredCollisionPaths(
	_ context.Context, p *genhighbay.ListBuildIgnoredCollisionPathsPayload,
) (*genhighbay.IgnoredCollisionPage, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.progress.Target.ID != p.TargetID || len(fixture.progress.WorkerBlockers) == 0 {
		return nil, genhighbay.MakeNotFound(errors.New("the fixture review changed"))
	}
	review, ok := fixture.progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	if !ok || review.ID != p.ReviewID {
		return nil, genhighbay.MakeNotFound(errors.New("the fixture review changed"))
	}
	if fixture.listingBusy {
		return nil, genhighbay.MakeConflict(errors.New("The Builder's copy is in use."))
	}
	return &genhighbay.IgnoredCollisionPage{Paths: fixture.live, Total: len(fixture.live)}, nil
}

// CheckBuildWorkingCopy clears ordinary work before the ignored files, so
// the page must retain the review identity and update its remedy in place.
func (fixture *ignoredPathsPageFixture) CheckBuildWorkingCopy(
	ctx context.Context, p *genhighbay.CheckBuildWorkingCopyPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	if fixture.progress.Target.ID != p.TargetID || len(fixture.progress.WorkerBlockers) == 0 {
		fixture.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("the fixture review changed"))
	}
	block := fixture.progress.WorkerBlockers[0]
	review, ok := block.Blocker.AsWorkingCopyReview()
	if !ok || review.ID != p.ReviewID {
		fixture.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("the fixture review changed"))
	}
	if fixture.listingBusy {
		fixture.listingBusy = false
		progress := fixture.progress
		fixture.mu.Unlock()
		return progress, nil
	}
	if review.PathCount == 0 {
		fixture.mu.Unlock()
		return fixture.buildOperationsPageFixture.CheckBuildWorkingCopy(ctx, p)
	}
	updated := *review
	updated.Paths, updated.PathCount = []string{}, 0
	updated.IgnoredPathCount = new(len(fixture.live))
	updated.ObservedAt = time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
	progress := *fixture.progress
	progress.WorkerBlockers = []*genhighbay.BuildWorkerBlocker{{
		Worker: block.Worker, Blocker: genhighbay.NewBuildWorkerBlockWorkingCopyReview(&updated),
	}}
	fixture.progress = &progress
	fixture.mu.Unlock()
	return &progress, nil
}
