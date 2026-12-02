// This file follows real test-writer reports from the served page through the
// production checker and the tests branch, without running scenarios.
package controlplane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pageReportDesign keeps one ordinary scenario alongside the finished
// Story Flow that the test writer's generated suite must also exercise.
const pageReportDesign = `package design

import (
	. "goa.design/goa-ai/eval/dsl"
	. "goa.design/goa/v3/dsl"
)

var _ = Suite("studiobuild_acceptance", func() {
	Description("Acceptance suite.")
	Timeout("30s")
	Scenario("prices_tea", func() { Description("Tea costs 350 cents.") })
})
`

// pageReportAcceptance supplies one existing hook and pins the runtime used by
// the generated command. The finished Story hook is deliberately absent.
const pageReportAcceptance = `package acceptance

import (
	"context"

	_ "github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

type Hooks struct{}

func New(_ any) *Hooks { return &Hooks{} }

func (h *Hooks) PricesTea(context.Context) (eval.Result, error) { return eval.Result{}, nil }
`

// pageReportPingHook fixes the missing method from the compiler finding.
const pageReportPingHook = `
func (h *Hooks) PingFlow(context.Context) (eval.Result, error) { return eval.Result{}, nil }
`

// pageReportDraftFlow has a trigger but no outcome, so it needs no test hook.
const pageReportDraftFlow = `	Flow("draft-refund", "Draft a refund", func() {
		Trigger("request_refund", "caller", "Caller requests a refund", func() {
			InArea("area_shop")
			Calls("shop", "ping")
		})
	})
`

// pageReportNativeStageScript bounds only the three real native stages. It
// observes page responses without issuing requests; one read-only owner query
// on failure separates check failures from a page that did not show the owner.
const pageReportNativeStageScript = `
async function nativeStage(name, report, expected, work, shown) {
  const started = Date.now();
  const limit = 5 * 60 * 1000;
  let timer, ended, passed = false, stopped = false;
  try {
    await Promise.race([
      (async () => {
        await work();
        while (!stopped) {
          const observed = answers(buildPath).at(-1)?.build;
          if (observed?.state === "started" && observed.test_writer.report === report) {
            const state = observed.test_writer.tests.state;
            if (["needs_changes", "accepted", "could_not_run"].includes(state) && state !== expected) {
              throw new Error("unexpected terminal verdict " + state + " for " + name);
            }
          }
          if (shown()) return;
          await sleep(100);
        }
      })(),
      new Promise((_, reject) => {
        timer = setTimeout(() => {
          stopped = true;
          reject(new Error("native stage " + name + " reached its " + limit + "ms hang bound"));
        }, limit);
      }),
    ]);
    ended = Date.now();
    passed = true;
  } catch (error) {
    ended = Date.now();
    stopped = true;
    console.error("NATIVE_STAGE_FAILURE " + name + ": " + error.message);
    let owner;
    try {
      const response = await fetch(origin + buildPath, {
        headers: { Authorization: "Bearer " + input.builder },
        signal: AbortSignal.timeout(5000),
      });
      owner = { status: response.status, body: await response.json() };
    } catch (diagnosticError) {
      owner = { error: String(diagnosticError) };
    }
    const bounded = (value) => JSON.stringify(value ?? null).slice(0, 8000);
    const latest = (path) => {
      const response = page.sent("GET", path).findLast((r) => r.status !== undefined);
      return response ? { status: response.status, answer: response.answer } : null;
    };
    console.error("NATIVE_STAGE_DIAGNOSTICS " + JSON.stringify({
      owner: bounded(owner), observed_build: bounded(latest(buildPath)),
      findings: bounded(latest(findingsPath)), rendered_findings: page.text(".studio-tester-findings").slice(0, 4000),
    }));
    const tests = owner.body?.build?.test_writer;
    if (tests?.tests.state === "could_not_run") {
      throw new Error("product defect: the check could_not_run; " + error.message);
    }
    if (tests?.report === report && tests.tests.state === expected && !shown()) {
      throw new Error("product defect: owner reached " + expected + " but the page did not show it; " + error.message);
    }
    throw error;
  } finally {
    stopped = true;
    clearTimeout(timer);
    console.log("NATIVE_STAGE " + JSON.stringify({
      stage: name, duration_ms: ended - started, limit_ms: limit, result: passed ? "passed" : "failed",
    }));
  }
}
`

// pageRealReportScript drives the served UI and agent HTTP entry points. Each
// verdict arrives through the page's existing version wait, without reloads.
const pageRealReportScript = `
const page = await openPage(origin, { link: input.link });
const buildPath = "/changes/" + input.change + "/build";
const findingsPath = buildPath + "/findings";
const writerPath = "/assignments/test-writer/" + input.change;
function answers(path) {
  return page.sent("GET", path).filter((r) => r.status === 200 && r.answer).map((r) => JSON.parse(r.answer));
}
function shownBuild(state, report) {
  return answers(buildPath).findLast((r) => r.build.state === "started" && r.build.test_writer.tests.state === state && r.build.test_writer.report === report)?.build;
}
async function agent(method, path, body, token) {
  const out = await api(origin, method, path, body, token);
  expect(out.status === 200, method + " " + path + " refused: " + JSON.stringify(out));
  return out.body;
}
async function version(stage) { await control(origin, "act", { key: "version-" + stage }); }
async function report(number) {
  await control(origin, "act", { key: "hold-check" });
  const out = await agent("POST", writerPath + "/finished", { request_revision: input.revision, coverage_statements: [] }, input.testWriter);
  expect(out.progress.tests.state === "reported" && out.progress.report === number, "the real report did not return reported: " + JSON.stringify(out));
  await until(() => shownBuild("reported", number), "the page did not follow report " + number);
  await version("reported-" + number);
  await control(origin, "act", { key: "release-check" });
}
` + pageReportNativeStageScript + `
await until(() => shows(page, input.change), "the confirmed Story did not open");
await until(() => page.$(".studio-build-now") && !page.$(".studio-build-now").disabled, "the agreed change offered no enabled Build now control");
checkControl(page, page.$(".studio-build-now"), "Build now control");
await nativeStage("build", 0, "assigned", async () => page.$(".studio-build-now").click(),
  () => page.sent("POST", buildPath).some((r) => r.status === 200) && shownBuild("assigned", 0));
const started = shownBuild("assigned", 0);
expect(started.required_test_count === 1 && started.request_revision === input.revision && started.in_force, "Build did not use exactly the complete Story flow: " + JSON.stringify(started));
expect(!started.builder.read && !started.test_writer.read, "new assignments were already read");
await until(
  () => page.text(".studio-build-banner").includes("The Tester is writing the tests"),
  "the page did not show the build under way with the Tester writing the tests"
);
expect(page.sent("POST", buildPath).length === 1, "the user click did not send exactly one Build");
await version("assigned");

const writerList = await agent("GET", "/assignments/test-writer", undefined, input.testWriter);
const builderList = await agent("GET", "/assignments/builder", undefined, input.builder);
expect(!writerList.assignments[0].progress.read && !builderList.assignments[0].read, "listing assignments marked them read");
const writer = await agent("GET", writerPath, undefined, input.testWriter);
const builder = await agent("GET", "/assignments/builder/" + input.change, undefined, input.builder);
expect(writer.progress.read && builder.read, "full assignment reads did not mark work read");
expect(writer.required_tests.length === 1 && writer.required_tests[0].hook === "PingFlow", "the draft flow changed the required tests: " + JSON.stringify(writer.required_tests));
expect(writer.stories.length === 1 && writer.stories[0].flows.length === 2 && writer.working_folder.length > 0, "the full assignment lacks its saved Story or working folder");
await version("read-1");

await nativeStage("report-1", 1, "needs_changes", () => report(1),
  () => shownBuild("needs_changes", 1) && page.$(".studio-tester-findings"));
const rejected = shownBuild("needs_changes", 1);
expect(rejected.test_writer.tests.finding_count === 1 && !rejected.test_writer.read, "the compilation verdict lacks its count or unread work");
await until(() => answers(findingsPath).some((f) => f.report === 1), "the page did not read the user's finding text");
const findings = answers(findingsPath).findLast((f) => f.report === 1);
expect(findings.change_id === input.change && findings.request_revision === input.revision && findings.started_at === started.started_at && findings.report === 1 && findings.checked_at === rejected.test_writer.tests.checked_at, "finding text was not correlated to all five build/verdict values: " + JSON.stringify(findings));
expect(findings.findings.length === 1 && findings.findings[0].includes("PingFlow") && findings.findings[0].includes("does not compile"), "the finding did not come from the missing-hook compilation: " + JSON.stringify(findings));
await until(() => page.text(".studio-tester-findings").includes("PingFlow"), "the user's page showed only a finding count");
await version("needs_changes");

await control(origin, "act", { key: "repair-hook" });
await version("read-2");
await nativeStage("report-2", 2, "accepted", () => report(2),
  () => shownBuild("accepted", 2) && page.text(".studio-build-banner").includes("The Tester's tests are accepted"));
const accepted = shownBuild("accepted", 2);
expect(/^[a-f0-9]{40,64}$/.test(accepted.test_writer.tests.commit) && !accepted.builder.read && !accepted.test_writer.read, "acceptance did not record a commit and new unread assignments: " + JSON.stringify(accepted));
await until(() => page.text(".studio-tester-not-judged p") === accepted.test_writer.tests.not_judged, "the page overstated what acceptance proves");
expect(accepted.test_writer.tests.not_judged.includes("did not judge what they assert"), "the server's acceptance did not say what it did not judge");
expect(!page.$(".studio-tester-findings"), "the superseded finding stayed beside acceptance");
await version("accepted");
const acceptedWriter = await agent("GET", writerPath, undefined, input.testWriter);
const acceptedBuilder = await agent("GET", "/assignments/builder/" + input.change, undefined, input.builder);
expect(acceptedWriter.progress.read && acceptedWriter.findings.length === 0 && acceptedBuilder.read && acceptedBuilder.written_tests.commit === accepted.test_writer.tests.commit, "full assignment reads did not consume the accepted generation");
page.close();
`

// TestViewsPageFollowsRealTestReports builds a confirmed Story from the
// Studio's Build now, observes the compiler finding for its missing hook in
// the build banner, repairs that hook in the assigned working folder, and
// observes the real worker recording the second report, which the banner
// says was accepted without overstating what acceptance proves. Whether
// the workers read their assignments is the assignment reads' to check
// here; the Studio shows each worker's own state in its Team rail.
// Only the external team/window owner is a fixture; generation, checking and
// recording use the production owners unchanged.
func TestViewsPageFollowsRealTestReports(t *testing.T) {
	if testing.Short() {
		t.Skip("runs real test generation, compilation and repair; covered by the full suite")
	}
	requirePageTools(t)
	initStudioBuildSeed(t)
	authored := buildMinimalStudioDesign([]string{"shop"})
	const storyFile = "design/stories/flows.go"
	authored[storyFile] = strings.TrimSuffix(authored[storyFile], "})\n") + pageReportDraftFlow + "})\n"
	repo, project := productionBuildProject(t, ".", pageReportModule(t, authored))
	writeWorkspaceFiles(t, project, map[string]string{
		"go.mod": studioBuildSeed.goMod, "go.sum": studioBuildSeed.goSum,
	})
	productionBuildGit(t, repo, "add", "--", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Pin the Studio design compiler inputs")
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		Team: "shop",
		Roles: []*genhighbay.TeamRoleState{
			{Role: "builder", Handle: "builder-page-test", State: "waiting", Attention: "none", Assignment: "no_work"},
			{Role: "test_writer", Handle: "test-writer-page-test", State: "waiting", Attention: "none", Assignment: "no_work"},
		},
	}}
	// Written-test runs make the project verify with the tests a build
	// accepts, so the build uses a test writer; without them the page harness
	// stores verification settings and the build would use none.
	cp := pageControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir: project, Team: &TeamBinding{Owner: pageOwner, Service: team},
		RunsDir:         t.TempDir(),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
	})
	user := asCaller(pageOwner, CallerUser)
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	readDraftForTest(t, cp)
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), authored)
	proposed := mustProposeFromRefresh(t, cp, asCaller(pageOwner, CallerGuide),
		"chg-real-report", "Record responses to shop pings.", &genhighbay.CP1Analysis{
			Summary:     "Record responses to shop pings.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{}, Examples: []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		})
	card, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposed.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	// Build now is offered for an agreed change held outside the queue.
	_, err = cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{}})
	require.NoError(t, err)
	before, err := cp.ListChanges(user)
	require.NoError(t, err)
	ps := startPageServer(t, cp)

	// The existing copy turn holds each real check until the script has seen
	// reported. Cleanup releases only a turn this test itself acquired.
	var gateMu sync.Mutex
	held := false
	release := func() {
		gateMu.Lock()
		defer gateMu.Unlock()
		if held {
			<-cp.workingCopyTurn
			held = false
		}
	}
	t.Cleanup(release)
	ps.act("hold-check", func() {
		gateMu.Lock()
		defer gateMu.Unlock()
		if held {
			t.Error("the test already holds the copy turn")
			return
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		select {
		case cp.workingCopyTurn <- struct{}{}:
			held = true
		case <-ctx.Done():
			t.Error("the production checker did not release the copy turn")
		}
	})
	ps.act("release-check", release)
	ps.act("repair-hook", func() {
		assignment, err := cp.GetTestWriterAssignment(asCaller(pageOwner, CallerTestWriter),
			&genhighbay.GetTestWriterAssignmentPayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		require.Equal(t, filepath.Join(project, testwriter.Folder), assignment.WorkingFolder)
		hook := filepath.Join(assignment.WorkingFolder, "eval", "acceptance", "acceptance.go")
		require.NoError(t, os.WriteFile(hook, []byte(pageReportAcceptance+pageReportPingHook), 0o600))
	})

	// Read the owner's real versions at stable journey points. Reported is
	// held by the copy turn, while verdicts are reached by the page's one wait
	// loop. No card metadata changes during any of these transitions.
	previous := before.Version
	for _, stage := range []string{
		"assigned", "read-1", "reported-1", "needs_changes", "read-2", "reported-2", "accepted",
	} {
		ps.act("version-"+stage, func() {
			list, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, before.Changes, list.Changes, "report progress must not rewrite the change")
			assert.NotEqual(t, previous, list.Version, "the %s transition must wake the page", stage)
			waited, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: previous})
			require.NoError(t, err)
			assert.Equal(t, list.Version, waited.Version)
			again, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, list.Version, again.Version, "unchanged reads have a stable version")
			previous = list.Version
		})
	}

	runPageScriptWithTimeout(t, ps, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision,
	}, viewsPageScriptHelpers+pageRealReportScript, 16*time.Minute)
	build := mustStartedBuild(t, cp, user, card.ChangeID)
	accepted, ok := build.TestWriter.Tests.AsAccepted()
	require.True(t, ok, "the production worker accepted the repaired hook")
	assert.Equal(t, 2, build.TestWriter.Report)
	assert.Equal(t, accepted.Commit, productionBuildGit(t, repo, "rev-parse", testwriter.TestsRole.Branch(1)))
	assert.NotEqual(t, productionBuildGit(t, repo, "rev-parse", "HEAD"), accepted.Commit)
	assert.Equal(t, "Add the tests Highbay accepted for change "+card.ChangeID+", report 2",
		productionBuildGit(t, repo, "show", "-s", "--format=%s", accepted.Commit))
	assert.Contains(t, productionBuildGit(t, repo, "show", accepted.Commit+":eval/acceptance/acceptance.go"),
		"func (h *Hooks) PingFlow")
	assert.Empty(t, productionBuildGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
}

// pageReportModule pins the tester's compiler inputs against the sibling
// system the build will provide. The assignment read generates the command.
func pageReportModule(t *testing.T, authored map[string]string) map[string]string {
	t.Helper()
	const parent = "example.com/studiobuild"
	stage := t.TempDir()
	writeWorkspaceFiles(t, stage, authored)
	writeWorkspaceFiles(t, stage, map[string]string{
		"go.mod": studioBuildSeed.goMod, "go.sum": studioBuildSeed.goSum,
	})
	mod := strings.Replace(studioBuildSeed.goMod, "module "+parent+"\n", "module "+parent+"/eval\n", 1)
	mod += "\nrequire " + parent + " v0.0.0\nreplace " + parent + " => ..\n"
	mod += "\nrequire goa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n"
	mod += "\nrequire github.com/goadesign/highbay " + testmodule.StudioHighbayVersion + "\n"
	files := map[string]string{
		"go.mod":                   mod,
		"design/design.go":         strings.Replace(pageReportDesign, "import (", "import (\n\t_ \""+parent+"/design\"", 1),
		"acceptance/acceptance.go": pageReportAcceptance,
	}
	evalDir := filepath.Join(stage, "eval")
	writeWorkspaceFiles(t, evalDir, files)
	tidy := exec.CommandContext(t.Context(), "go", "mod", "tidy")
	tidy.Dir = evalDir
	tidy.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
	output, err := tidy.CombinedOutput()
	require.NoError(t, err, "%s", output)
	for _, name := range []string{"go.mod", "go.sum"} {
		body, err := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, err)
		files[name] = string(body)
	}
	return files
}
