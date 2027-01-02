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
// keeps ordinary links and live ignored names available through a pause,
// and keeps the same recheck control while its ordinary blocker clears.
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
	ps.act("served-bundle", func() {
		ps.mu.Lock()
		ps.browserBuild = ""
		ps.mu.Unlock()
	})
	ps.act("toggle-copy-review-pause", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		progress := *fixture.progress
		progress.Paused = !progress.Paused
		if progress.Paused {
			progress.RunningAttachedWorkers = []*genhighbay.BuildWorker{progress.WorkerBlockers[0].Worker}
		} else {
			progress.RunningAttachedWorkers = []*genhighbay.BuildWorker{}
		}
		fixture.progress = &progress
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
const showLatest = async () => {
  await control(origin, "reply", {key: "GET /change-updates", status: 200, body: {version: "copy-review-changed"}});
  page.setHidden(false);
};
const togglePause = async () => {
  page.setHidden(true);
  await control(origin, "act", {key: "toggle-copy-review-pause"});
  await showLatest();
};

await until(() => heading()?.textContent === "Uncommitted and ignored files block the branch switch",
  "the mixed review lost one of its remedies");
await control(origin, "act", { key: "updated-bundle" });
page.setHidden(false);
await until(() => page.$("#highbay-update-reload"), "the old tab did not prompt the owner to reload");
const oldPage = page;
await control(origin, "act", {key: "served-bundle"});
page = await openPage(origin, { storage: oldPage.win.localStorage, search: "?view=build" });
oldPage.close();
await until(() => heading()?.textContent === "Uncommitted and ignored files block the branch switch" &&
  !page.$("#highbay-update-reload"), "reopening with the current page lost the saved mixed review");

page.$("#highbay-team-toggle[data-has-requests]").click();
await until(() => page.text("#highbay-workspace-team-panel").includes("2 uncommitted files, 17 ignored files"),
  "Needs you lost the separate counts");
const savedReview = await until(() => page.$$("#highbay-workspace-team-panel li").find((row) =>
  row.textContent.includes("working copy") && row.textContent.includes("2 uncommitted files, 17 ignored files"))?.querySelector("a"),
  "Team did not link from the saved counts to the review");
savedReview.click();
await until(() => page.$(":focus") === heading(), "Team did not focus the saved review");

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
expect(page.$(":focus")?.textContent ===
  "16 ignored files now block the branch switch. Check again to update the saved review.",
  "the refreshed list did not keep the reader on its current count");
expect(!page.$(ignoredList + " button") && page.sent("GET", fileRoute).length === 0 &&
  page.sent("POST", checkRoute).length === 1, "reading ignored names used the changed-files route or rechecked the review");

const ordinary = page.$(selector + ' button[aria-label="Open rate.txt"]');
expect(ordinary !== undefined, "the mixed review lost its ordinary file link");
expect(named("Message Builder") && named("Open terminal"), "the active review lost its Builder controls");

// Another view pauses the build while the owner is still reading this card.
check.focus();
await togglePause();
await until(() => check.getAttribute("aria-disabled") === "true" && page.text(selector).includes("Resume the build before checking again."),
  "the paused review did not explain why it cannot check again");
expect(page.$(":focus") === check && named("Hide current ignored paths") &&
  page.text(ignoredList).includes(input.paths[16]), "pausing replaced the focused check or closed the ignored paths");
expect(!named("Message Builder") && named("Open terminal"), "pausing lost the attached terminal or offered Builder messaging");
check.click();
expect(page.sent("POST", checkRoute).length === 1, "the paused check sent an operation");
named("Hide current ignored paths").click();
const namesReads = page.sent("GET", namesRoute).length;
const showNames = await until(() => named("Show current ignored paths"), "the ignored-path disclosure did not close");
showNames.click();
await until(() => page.sent("GET", namesRoute).length > namesReads && page.text(ignoredList).includes(input.paths[16]),
  "the paused review could not reopen the live ignored paths");
ordinary.focus();
ordinary.click();
await until(() => page.text(".dp pre code") === "7\n", "the paused review could not read the current ordinary file");
page.$(".dp-close").click();
await until(() => page.$(":focus") === ordinary, "closing the file lost the paused review's focus");

const reopened = await openPage(origin, {storage: page.win.localStorage, search: "?view=build"});
await until(() => reopened.$("#highbay-team-toggle[data-has-requests]"), "reopening the paused build lost Needs you");
reopened.$("#highbay-team-toggle[data-has-requests]").click();
const rows = await until(() => {
  const items = reopened.$$("#highbay-workspace-team-panel li").filter(item => item.textContent.includes("working copy"));
  return items.length > 0 ? items : undefined;
}, "Team lost the saved copy when the paused build reopened");
expect(rows.length === 1 && rows[0].textContent.includes("2 uncommitted files, 17 ignored files"),
  "the paused review was duplicated or lost its saved counts");
rows[0].querySelector("a").click();
await until(() => reopened.$(":focus") && reopened.$(":focus") === reopened.$(selector + " [data-copy-review-heading]"),
  "the paused Team entry did not focus its review");
reopened.close();

check.focus();
await togglePause();
await until(() => !check.hasAttribute("aria-disabled"), "resuming did not enable the same check");
expect(page.$(":focus") === check && named("Hide current ignored paths"), "resuming lost the check or the open disclosure");

named("Message Builder").focus();
await togglePause();
await until(() => !named("Message Builder") && page.$(":focus") === heading(), "a removed Builder action lost focus");
await togglePause();
await until(() => !check.hasAttribute("aria-disabled"), "the second resume did not reopen the check");

check.click();
await until(() => heading()?.textContent === "Ignored files block the branch switch", "the review did not keep the ignored blocker");
expect(page.$(selector + " [data-copy-review-check]") === check &&
  !page.text(selector).includes("Commit or stash") && named("Hide current ignored paths") !== undefined,
  "the recheck replaced the control, closed the disclosure, or offered the wrong remedy");
named("Hide current ignored paths").focus();
page.setHidden(true);
const other = await openPage(origin, {storage: page.win.localStorage, search: "?view=build"});
const otherCheck = await until(() => {
  const button = other.$(selector + " [data-copy-review-check]");
  return button && !button.hasAttribute("aria-disabled") && !button.disabled && button;
}, "the second tab did not reopen the resumed review");
otherCheck.click();
await until(() => other.sent("POST", checkRoute).length === 1 && !other.$(selector),
  "checking from the second tab did not clear the review");
other.close();
await showLatest();
await until(() => !page.$(selector), "the review stayed after both blockers cleared");
await until(() => page.$(":focus") === page.$("#build-stage-detail h2"), "clearing the review lost the reader's place in Build");
page.close();
`)
}

// GetWorkspace gives the review a Builder whose attached terminal stays open
// after the build stops assigning work.
func (fixture *ignoredPathsPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.buildOperationsPageFixture.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	workspace.Team.Roles = []*genhighbay.TeamRoleState{{
		Role: "builder", Handle: "shipment-builder", ServiceKey: new("shipments"),
		Assignment: "nothing_owed", Availability: "connected", State: "waiting", Attention: "none", HasTerminal: true,
		ManagedTerminalIDs: []string{},
		AgentState:         genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "waiting"}),
		LaunchAction:       genhighbay.NewAgentLaunchActionBlocked(&genhighbay.AgentLaunchBlocked{Reason: "attached_session"}),
	}}
	return workspace, nil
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
