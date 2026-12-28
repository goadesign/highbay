// This file tests how Discover shows a running baseline check beside the
// page's contact with Highbay, through the real check helper and the page's
// own requests.
package controlplane

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageShowsContactWithARunningCheck runs a baseline whose Go tests
// are a shell script: it reports one passing package, waits until the test
// writes to a first pipe, reports a second, waits on a second pipe, then
// reports a failure. The page shows the first count, the last finished
// package, a live activity track, what the tests are for, and what stopping
// holds without a wall-clock contact timestamp, and the activity announcement
// gives the same count and last finished package. When a wait is held past ten
// seconds it says no update arrived, keeping the count, the paused track, the
// last finished package and Stop. The held wait's late answer restores contact.
// A failed wait shows Reconnecting with the count and last finished package as
// last heard, the paused track, and Stop disabled without what stopping holds,
// while the tests report the second package. The retry shows that count and
// second package. A wait that answers while the page reconnects after a failed
// read is not contact: Reconnecting stays until a read succeeds. A reload shows
// the count and second package again. The server's answer that the checkout
// changed gives contact a new ten-second deadline while the read it starts is
// held, and the count stays until that read arrives. The later checkout names
// the earlier check and keeps its late-update message. Returning to the checked
// commit restores live contact, and the failed verdict replaces the notice.
// The harness runs the page's timers on demand.
func TestViewsPageShowsContactWithARunningCheck(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":  "module example.com/orders\n\ngo 1.27\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	branch := adoptionTestGit(t, repo, "branch", "--show-current")
	dir := t.TempDir()
	pipes := map[string]string{"first": filepath.Join(dir, "first"), "second": filepath.Join(dir, "second")}
	for _, pipe := range pipes {
		require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'" }
	goCommand := filepath.Join(dir, "go")
	script := fmt.Sprintf(`#!/bin/sh
[ "$1" = test ] || exit 0
echo '{"Action":"start","Package":"example.com/orders"}'
echo '{"Action":"pass","Package":"example.com/orders"}'
read line < %s
echo '{"Action":"start","Package":"example.com/orders/lookup"}'
echo '{"Action":"pass","Package":"example.com/orders/lookup"}'
read line < %s
echo '{"Action":"output","Package":"example.com/orders/report","Test":"TestReport","Output":"report failed\\n"}'
echo '{"Action":"fail","Package":"example.com/orders/report","Test":"TestReport"}'
echo '{"Action":"fail","Package":"example.com/orders/report"}'
exit 1
`, quote(pipes["first"]), quote(pipes["second"]))
	require.NoError(t, os.WriteFile(goCommand, []byte(script), 0o700))
	cp := pageControlPlane(t, Options{
		WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCheckHelper(t, goCommand), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}},
	})
	owner := WithPrincipal(t.Context(), Principal{ID: pageOwner, Kind: CallerUser})
	accepted, err := cp.RunBaselineCheck(owner, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("check out a later commit", func() {
		adoptionTestGit(t, repo, "switch", "-c", "later")
		adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance the checkout")
	})
	ps.act("return to the checked commit", func() {
		adoptionTestGit(t, repo, "switch", branch)
	})
	for name, pipe := range pipes {
		// Opening the pipe for writing waits for the script's read, which
		// follows the package it reported last.
		ps.act("release "+name, func() {
			writer, err := os.OpenFile(pipe, os.O_WRONLY, 0)
			if err == nil {
				_, err = writer.WriteString("go on\n")
				err = errors.Join(err, writer.Close())
			}
			if err != nil {
				t.Errorf("release the %s pipe: %v", name, err)
			}
		})
	}
	runPageScript(t, ps, map[string]any{"opID": accepted.OpID, "commit": commit}, `
const wait = "GET /change-updates";
const shown = (page) => {
  const section = page.$(".adoption-baseline");
  const stop = Array.from(section?.querySelectorAll(".adoption-actions button") ?? [])
    .find((button) => button.textContent.trim() === "Stop tests");
  // described is what each element Stop names for its description says,
  // hidden or not, as a screen reader reads it on Stop.
  const described = (stop?.getAttribute("aria-describedby") ?? "").split(" ").filter(Boolean)
    .map((id) => page.doc.getElementById(id)?.textContent.trim() ?? "missing " + id);
  const track = section?.querySelector(".running-check-track");
  const lastFinished = section?.querySelector(".running-check-last");
  return {
    head: section?.querySelector(".adoption-baseline-head")?.textContent.trim() ?? "",
    copy: Array.from(section?.querySelectorAll(".adoption-baseline-copy:not([hidden])") ?? [])
      .map((item) => item.textContent.trim()),
    track: track === null || track === undefined ? "absent" : track.dataset.state ?? "",
    lastFinished: lastFinished?.textContent.trim() ?? "",
    lastStale: lastFinished?.hasAttribute("data-stale") ?? false,
    stop: stop === undefined ? "absent" : stop.disabled ? "disabled" : "enabled",
    described,
  };
};
const showing = async (page, label, predicate) => {
  try {
    return await until(() => { const view = shown(page); return predicate(view) ? view : undefined; }, label);
  } catch (err) {
    throw new Error(err.message + ": " + JSON.stringify(shown(page)));
  }
};
const purpose = "These tests show which failures were already present before your change.";
const holds = "Stopping the tests puts drafting on hold for all requests saved on this commit until you restart them.";
const staleWait = "Waiting for current results.";
const one = "1 package checked.";
const two = "2 packages checked.";
const firstPkg = "Last finished: example.com/orders Passed";
const firstPkgHeard = "Last finished when last heard: example.com/orders Passed";
const secondPkg = "Last finished: example.com/orders/lookup Passed";
const page = await openPage(origin, { link: input.link });
const stale = page.holdTimeout(10000);
// Wait for observations, then check static copy separately so a wording
// mismatch reports the expected and actual text instead of timing out.
const expectCopy = (view, expected, state) =>
  expect(JSON.stringify(view.copy) === JSON.stringify(expected),
    state + " check copy differed: expected " + JSON.stringify(expected) + ", got " + JSON.stringify(view.copy));

// Quiet: the first package's count, last finished package, and live track without wall-clock contact text.
let view = await showing(page, "the running check did not show its first package", (view) =>
  view.head.includes("Running") && view.track === "live" && view.lastFinished === firstPkg && !view.lastStale &&
  view.copy[0] === one && view.stop === "enabled");
expectCopy(view, [one, purpose, holds], "Running");
expect(!view.copy.some((line) => line.includes("Highbay last answered")),
  "live check rendered wall-clock contact line: " + JSON.stringify(view.copy));
expect(JSON.stringify(view.described) === JSON.stringify([one, holds]),
  "Stop was not described by its count and what stopping holds: " + JSON.stringify(view.described));
expect(page.doc.body.textContent.includes("Checking baseline tests · " + one + " Last finished: example.com/orders (Passed)."),
  "the activity announcement did not show the card's count and last finished package");

// Stale: no answer for ten seconds pauses the track and keeps the last-known package and Stop.
await control(origin, "hold", { key: wait });
await control(origin, "wait-held", { key: wait });
await stale();
view = await showing(page, "a held wait did not read as no recent update", (view) =>
  view.head.includes("No recent update") && view.track === "paused" && view.lastFinished === firstPkg && view.lastStale &&
  view.stop === "enabled");
expectCopy(view, [one + " " + staleWait, purpose, holds], "Stale");

// Delayed reply: the held wait's late, unchanged answer is contact again.
await control(origin, "release", { key: wait });
await showing(page, "the late answer did not restore contact", (view) =>
  view.head.includes("Running") && view.track === "live" && view.lastFinished === firstPkg && !view.lastStale &&
  view.copy[0] === one);

// Disconnected: a failed wait pauses the track, marks the last-known package as last heard, and disables Stop.
const retry = page.holdTimeout(4000);
await control(origin, "reply", {
  key: wait, status: 500,
  body: { name: "fault", id: "x", message: "Disconnected.", temporary: false, timeout: false, fault: true },
});
view = await showing(page, "a failed wait did not show Reconnecting", (view) =>
  view.head.includes("Reconnecting") && view.track === "paused" && view.lastFinished === firstPkgHeard && view.lastStale &&
  view.stop === "disabled");
expectCopy(view, ["1 package checked when last heard. Stop is available after reconnecting.", purpose], "Reconnecting");
expect(JSON.stringify(view.described) === JSON.stringify([view.copy[0], holds]),
  "the disabled Stop lost part of its description: " + JSON.stringify(view.described));
await control(origin, "act", { key: "release first" });
expect(shown(page).lastFinished === firstPkgHeard, "the last finished package changed while reconnecting");

// Reconnected: the retry shows the count and package reported meanwhile.
await retry();
view = await showing(page, "the reconnected page did not show the second package", (view) =>
  view.head.includes("Running") && view.track === "live" && view.lastFinished === secondPkg && !view.lastStale &&
  view.copy[0] === two && view.stop === "enabled");
expectCopy(view, [two, purpose, holds], "Reconnected");

// Late answer: a wait the server answered before a failed read reached the
// page is not contact while it reconnects. Stop is refused, the read after
// it fails, and the held wait's unchanged answer then arrives.
await control(origin, "answer-later", { key: wait });
await control(origin, "wait-held", { key: wait });
await control(origin, "reply", {
  key: "POST /workspace/adoption/checks/" + input.opID + "/stop", status: 409,
  body: { name: "conflict", id: "x", message: "Refused for the test.", temporary: false, timeout: false, fault: false },
});
await control(origin, "reply", {
  key: "GET /workspace/overview", status: 500,
  body: { name: "fault", id: "x", message: "Disconnected.", temporary: false, timeout: false, fault: true },
});
Array.from(page.$$(".adoption-baseline .adoption-actions button")).find((button) => button.textContent.trim() === "Stop tests").click();
view = await showing(page, "the failed read after Stop did not show Reconnecting", (view) =>
  view.head.includes("Reconnecting") && view.track === "paused" &&
  view.copy[0] === "2 packages checked when last heard. Stop is available after reconnecting." &&
  view.stop === "disabled");
await control(origin, "hold", { key: "GET /workspace/overview" });
await control(origin, "release", { key: wait });
await control(origin, "wait-held", { key: "GET /workspace/overview" });
expect(JSON.stringify(shown(page)) === JSON.stringify(view), "the late wait counted as contact while reconnecting: " +
  JSON.stringify(shown(page)) + " after " + JSON.stringify(view));
await control(origin, "release", { key: "GET /workspace/overview" });
await showing(page, "the read after the late wait did not restore contact", (view) =>
  view.head.includes("Running") && view.track === "live" && view.lastFinished === secondPkg && view.copy[0] === two);

// Reload: a new page shows the same count and last finished package with its own contact.
const reloaded = await openPage(origin, { storage: page.win.localStorage });
page.close();
await showing(reloaded, "the reloaded page lost the count", (view) =>
  view.head.includes("Running") && view.track === "live" && view.lastFinished === secondPkg && view.copy[0] === two);

// Changed answer, slow read: the answer that the checkout changed gives the
// contact a new deadline while the read it starts is held, and the page
// keeps the count it shows until that read arrives.
await control(origin, "hold", { key: wait });
await control(origin, "wait-held", { key: wait });
const lateAfterChange = reloaded.holdTimeout(10000);
await control(origin, "hold", { key: "GET /workspace/overview" });
await control(origin, "act", { key: "check out a later commit" });
await control(origin, "release", { key: wait });
await control(origin, "wait-held", { key: "GET /workspace/overview" });
await showing(reloaded, "the changed answer replaced the count before its read", (view) =>
  view.head.includes("Running") && view.copy[0] === two);
await lateAfterChange();
await showing(reloaded, "a read held ten seconds after the changed answer did not read as late", (view) =>
  view.head.includes("No recent update") && view.track === "paused" && view.copy[0] === two + " " + staleWait);
const staleAfterReload = reloaded.holdTimeout(10000);
await control(origin, "release", { key: "GET /workspace/overview" });

// Moving to another commit keeps the earlier check's count and identifies
// the commit holding up the new one even after the server's answer is late.
const earlierCommit = input.commit.slice(0, 7);
const showsEarlier = (view) => view.head.includes("Waiting") &&
  view.copy[0]?.includes("at commit " + earlierCommit) && view.copy[1]?.includes(two);
await showing(reloaded, "the later checkout did not show the earlier check", showsEarlier);
await control(origin, "hold", { key: wait });
await control(origin, "wait-held", { key: wait });
await staleAfterReload();
await showing(reloaded, "the earlier check lost its late-update message", (view) =>
  showsEarlier(view) && view.copy[1].includes(staleWait));
await control(origin, "act", { key: "return to the checked commit" });
await control(origin, "release", { key: wait });
await showing(reloaded, "returning to the checked commit did not restore live contact", (view) =>
  view.head.includes("Running") && view.track === "live" && view.copy[0] === two);

// Failed result: the saved verdict replaces the running notice and keeps
// keyboard focus on the card heading when Stop tests held focus.
const stopBeforeFail = Array.from(reloaded.$$(".adoption-baseline .adoption-actions button"))
  .find((button) => button.textContent.trim() === "Stop tests");
expect(stopBeforeFail !== undefined && !stopBeforeFail.disabled, "Stop tests was not enabled before completion");
stopBeforeFail.focus();
await control(origin, "act", { key: "release second" });
view = await showing(reloaded, "the failed verdict did not replace the running notice", (view) =>
  view.head.includes("Tests failed") && view.track === "absent" && view.lastFinished === "" && view.stop === "absent");
expect(!view.copy.some((line) => line.includes("Highbay last answered")), "the result kept the contact line");
await until(() => reloaded.doc.activeElement === reloaded.$(".adoption-card h2"),
  "focus did not recover to the Baseline tests heading when Stop tests left the page");
reloaded.close();
`)
}

// TestViewsPageShowsDependencyCheckContact follows how a saved request and
// a migration show the same dependency check. Both report late or failed
// contact beside the check. On the saved request's page, a read whose own
// request is held keeps Reconnecting even after the workspace answered, and
// a tab shown again reads the page before it waits: the workspace's answer
// gives contact a new deadline, and only the finished read ends a late
// contact. A reopened page whose server no longer follows the operation
// offers no Stop and shows the check started earlier.
func TestViewsPageShowsDependencyCheckContact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		strategy genhighbay.RepositoryStrategy
	}{
		{name: "saved request", strategy: "adopt_with_request"},
		{name: "migration", strategy: "migrate_first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSavedDependencyCheck(t, func() *exec.Cmd {
				t.Error("the check started a second helper while the first held its folder")
				return exec.Command("false")
			})
			fd := holdOperationFolder(t, s.dir)
			t.Cleanup(func() { require.NoError(t, unix.Close(fd)) })
			s.restart(t)
			// A quiet wait would otherwise delay the disconnect queued by the page test.
			s.cp.changesWait = 400 * time.Millisecond
			require.Equal(t, s.pending.OpID, s.slot())
			brief, err := s.cp.StartRepositoryBrief(s.user, &genhighbay.StartRepositoryBriefPayload{
				Progress:      "start",
				SubmissionKey: "270aa14a-9cb2-47ed-9f70-e0e5e9cf5456",
				Commit:        s.target.Commit, Strategy: &tc.strategy, Brief: "Add an order lookup.",
				Attachments: []*genhighbay.TeamMessageAttachment{},
			})
			require.NoError(t, err)
			require.NotNil(t, brief.Delivery)
			require.EqualValues(t, "queued", brief.Delivery.State)

			// The existing helper owns the folder throughout. Install the
			// observation the page reads when this server can follow it.
			s.cp.mu.Lock()
			s.cp.stopActiveCheck = func(error) {}
			s.cp.beginRunningCheck(s.pending.OpID, checkStepDependencies)
			s.cp.mu.Unlock()
			ps := startPageServer(t, s.cp)
			ps.act("new server lost the observation", func() {
				s.cp.mu.Lock()
				defer s.cp.mu.Unlock()
				s.cp.stopActiveCheck = nil
				s.cp.runningCheck.Store(nil)
			})
			runPageScript(t, ps, map[string]any{
				"change": brief.ChangeID, "migration": tc.strategy == "migrate_first",
			}, `
const route = input.migration ? "" : "?change=" + input.change;
const brief = "GET /changes/briefs/" + input.change;
const selector = input.migration ? ".repair-card" : 'section[aria-label="Repository readiness"]';
const wait = "GET /change-updates";
const shown = (page, label) => until(() => {
  const card = page.$(selector);
  const badge = card?.querySelector("header .ui-badge");
  return badge?.textContent.trim() === label ? { card, badge } : undefined;
}, "the check card did not show " + label);
const stop = (card) => Array.from(card.querySelectorAll("button")).find((button) =>
  button.textContent.trim() === "Stop dependency check");

const page = await openPage(origin, { link: input.link, search: route });
const stale = page.holdTimeout(10000);
let view = await shown(page, "Checking design dependencies");
expect(view.badge.dataset.variant === "accent" && stop(view.card)?.disabled === false,
  "the observed check did not show a live badge and Stop");
if (input.migration) {
  expect(!page.text('section[aria-label="Repository readiness"] header').includes("Checking design dependencies"),
    "Discover repeated the migration card's check badge");
}
await control(origin, "hold", { key: wait });
await control(origin, "wait-held", { key: wait });
await stale();
view = await shown(page, "No recent update");
expect(view.badge.dataset.variant === "outline" && stop(view.card)?.disabled === false &&
  view.card.textContent.includes("Waiting for current results."),
  "late contact should keep Stop and explain the last observation");
await control(origin, "release", { key: wait });
await shown(page, "Checking design dependencies");

const retry = page.holdTimeout(4000);
await control(origin, "reply", {
  key: wait, status: 500,
  body: { name: "fault", id: "x", message: "Disconnected.", temporary: false, timeout: false, fault: true },
});
view = await shown(page, "Reconnecting");
expect(view.badge.dataset.variant === "warning" && stop(view.card)?.disabled === true &&
  view.card.textContent.includes("Stop is available after reconnecting."),
  "a failed answer should disable Stop and show Reconnecting");
// The workspace's answer alone does not end reconnecting while the saved
// request's own read is held.
if (!input.migration) await control(origin, "hold", { key: brief });
await retry();
if (!input.migration) {
  await control(origin, "wait-held", { key: brief });
  await shown(page, "Reconnecting");
  await control(origin, "release", { key: brief });
}
await shown(page, "Checking design dependencies");

// Shown again, the tab reads the page before it waits. The workspace's
// answer gives the contact a new deadline while the saved request's own
// read is held, and only that read ends the late contact.
if (!input.migration) {
  page.setHidden(true);
  await control(origin, "hold", { key: wait });
  await control(origin, "hold", { key: brief });
  const lateAfterReturn = page.holdTimeout(10000);
  page.setHidden(false);
  await control(origin, "wait-held", { key: brief });
  await shown(page, "Checking design dependencies");
  await lateAfterReturn();
  await shown(page, "No recent update");
  await control(origin, "release", { key: brief });
  await shown(page, "Checking design dependencies");
  await control(origin, "release", { key: wait });
}

const storage = page.win.localStorage;
page.close();
await control(origin, "act", { key: "new server lost the observation" });
const reopened = await openPage(origin, { storage, search: route });
view = await shown(reopened, "Started earlier");
expect(view.badge.dataset.variant === "outline" && stop(view.card) === undefined &&
  view.card.textContent.includes("Highbay can’t track or stop this check"),
  "a reopened check without observations should have a neutral badge and no Stop");
reopened.close();
`)
		})
	}
}
