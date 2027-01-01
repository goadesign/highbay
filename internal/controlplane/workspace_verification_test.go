// This file checks which tests verification runs and live copies use in a
// project without stored verification settings: a run uses the tests Highbay
// accepted for the change's build, at their commit, and a live copy uses the
// same accepted tests against its candidate commit. Layout tests separately
// exercise repository states the numbered build cannot assemble.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/mod/modfile"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// layoutRepo is a git repository holding the shop project in
	// services/shop, with commits in the states the tests below need.
	layoutRepo struct {
		// workspace is the project folder the control plane is bound to.
		workspace string
		// designDeps are the agreed archive digests for the Story source.
		designDeps map[string]string
		// tests is a commit with the whole layout, whose tests are accepted.
		tests string
		// candidate is a later builder commit with the whole layout.
		candidate string
		// goWork is a candidate commit with the whole layout that also
		// commits a Go workspace file in services/shop.
		goWork string
		// modifiedTestFile is a candidate commit that modified a hand-written
		// file in services/shop/eval.
		modifiedTestFile string
		// addedTestFile is a candidate commit that added a hand-written file
		// in services/shop/eval.
		addedTestFile string
		// orphanCandidate is a candidate commit with the whole layout on an
		// unrelated history sharing no common ancestor with tests.
		orphanCandidate string
		// noEntry lacks the tests' generated entry point.
		noEntry string
		// noProgram lacks the service's command package.
		noProgram string
	}

	// cachedLayoutRepo memoizes an immutable layoutRepo tree across tests.
	cachedLayoutRepo struct {
		once    sync.Once
		repo    layoutRepo
		entries []cachedFixtureTreeEntry
		err     error
	}
)

var (
	// layoutStoryRepoTrees caches authored layout repositories by Story source.
	layoutStoryRepoTrees sync.Map
)

// shopLayout holds the source and manifests of the example.com/shop fixture.
// The fixture publishes its generated evaluator program separately.
var shopLayout = map[string]string{
	"services/shop/cmd/shop/main.go": "package main\n\nfunc main() {}\n",
	importguard.InventoryPath:        `{"shop":{"service_package":"gen/shop","composition":"highbay","implementation_dir":"services/shop","command_dir":"services/shop/cmd/shop","generated":[],"clients":[]}}`,
	"eval/go.mod":                    "module example.com/shop/eval\n\ngo 1.26\n",
	"eval/acceptance/hooks.go":       "package acceptance\n",
}

// TestVerificationAndLiveTargetsUseTheAcceptedTests verifies both consumers of
// the committed layout use the accepted test writer's commit, including after
// reopening the card store. Live starts share verification's refusals when
// an open build or accepted tests are missing. A test binary acts as the
// live target, and the run supervisor records inputs without compiling the
// service or the suite.
func TestVerificationAndLiveTargetsUseTheAcceptedTests(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	root := realTempDir(t)
	repo := newLayoutRepo(t, filepath.Join(root, "repo"))
	repoRoot := filepath.Dir(filepath.Dir(repo.workspace))
	gitForLayoutTest(t, repo.workspace, "checkout", "-q", "--detach", repo.tests)
	runsDir := filepath.Join(root, "ops", "runs")
	options := func() Options {
		return Options{BuildCacheDir: testmodule.CompilerCache(t),
			Team:           &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}},
			CardsDir:       filepath.Join(root, "ops", "cards"),
			WorkspaceDir:   repo.workspace,
			RunsDir:        runsDir,
			HighbayVersion: testHighbayVersion,
			WrittenTestRuns: &WrittenTestRuns{
				ReportDir: filepath.Join(root, "ops", "reports"),
				// The supervisor records its cache argument and exits; this
				// fixture checks admission/handoff, not compilation.
				Command: []string{"/bin/sh", "-c", "printf '%s' \"$4\" > \"$3/received-build-cache\"", "sh"},
				Timeout: time.Hour,
			},
			Live: &LiveConfig{
				Command:      []string{self},
				Env:          append(os.Environ(), liveTargetModeEnv+"=serve"),
				StartTimeout: time.Minute,
			},
		}
	}
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)

	// Its Close at the test's end is idempotent, so the explicit Close below
	// can reopen the card store.
	first := newBuildControlPlane(t, options())

	card := buildableChange(t, first, "chg")
	verifyPayload := &genhighbay.VerifyChangePayload{ChangeID: "chg", RequestRevision: card.RequestRevision, CandidateCommit: repo.candidate}
	livePayload := &genhighbay.StartLiveTargetPayload{ChangeID: "chg", CandidateCommit: repo.candidate}
	_, err = first.VerifyChange(builder, verifyPayload)
	assertRefusalSays(t, err, "no_build", "change \"chg\" has no build with a test writer")
	_, err = first.StartLiveTarget(builder, livePayload)
	assertRefusalSays(t, err, "no_build", "change \"chg\" has no build with a test writer")
	build := saveAssignedBuildFixture(t, first, card)
	readBuilderCandidateFixture(t, first, card, repo.candidate)
	_, err = first.VerifyChange(builder, verifyPayload)
	assertRefusalSays(t, err, "tests_not_accepted", "The tests of this build are not accepted (assigned).")
	_, err = first.StartLiveTarget(builder, livePayload)
	assertRefusalSays(t, err, "tests_not_accepted", "The tests of this build are not accepted (assigned).")
	// The Tester's entry point differs from the untouched copy in the
	// assembled candidate. Both execution paths must pin the accepted tip.
	acceptedTests := commitStudioMutation(t, repoRoot, build.testsBaseCommit(),
		testwriter.TestsRole.Branch(build.Number), map[string]string{
			"services/shop/eval/gen/cmd/shop-evals/main.go": "package main\n\n// Accepted by the Tester.\nfunc main() {}\n",
		})
	acceptTests(t, first, "chg", acceptedTests)
	writtenTests := genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{
		Commit: acceptedTests, Notice: writtenTestsNotice,
	})
	gateway := "127.0.0.1:9090"
	_, err = first.ConfigureModel(user, &genhighbay.ConfigureModelPayload{GatewayAddr: &gateway})
	require.NoError(t, err)

	for _, server := range []struct {
		name string
		open func(t *testing.T) *ControlPlane
	}{
		{name: "server that accepted the tests", open: func(*testing.T) *ControlPlane { return first }},
		{name: "server reopened from the same card store", open: func(t *testing.T) *ControlPlane {
			require.NoError(t, first.Close())
			reopened, err := newControlPlaneFixture(options())
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
			return reopened
		}},
	} {
		t.Run(server.name, func(t *testing.T) {
			cp := server.open(t)
			_, err := cp.ConfigureModel(user, &genhighbay.ConfigureModelPayload{GatewayAddr: &gateway})
			require.NoError(t, err)
			started, err := cp.StartLiveTarget(builder, livePayload)
			require.NoError(t, err)
			assert.Equal(t, repo.candidate, started.CandidateCommit)
			liveDirs, err := verifyrun.LeftoverLiveDirs(LiveRoot(filepath.Join(root, "ops", "cards")))
			require.NoError(t, err)
			require.Len(t, liveDirs, 1)
			var live verifyrun.LiveRequest
			readJSONFile(t, filepath.Join(liveDirs[0], "live.json"), &live)
			liveCache, err := os.ReadFile(filepath.Join(liveDirs[0], "received-build-cache"))
			require.NoError(t, err)
			assert.Equal(t, cp.buildCacheDir, string(liveCache), "the control plane passes its own cache to the live child")
			wantLive := layoutPlan(repo, repo.candidate, acceptedTests)
			wantLive.BaseCommit = repo.tests
			assert.Empty(t, live.Plan.RequestRevision, "live requests do not persist a verification revision")
			wantLive.WorkDir = filepath.Join(liveDirs[0], "work")
			assert.Equal(t, wantLive, withoutReport(live.Plan), "the live copy runs accepted tests, not candidate-owned eval code")
			_, err = cp.StopLiveTarget(builder, &genhighbay.StopLiveTargetPayload{CandidateCommit: livePayload.CandidateCommit})
			require.NoError(t, err)
			run, err := cp.VerifyChange(builder, verifyPayload)
			require.NoError(t, err)
			assert.Equal(t, repo.candidate, run.CandidateCommit)
			assert.Equal(t, acceptedTests, run.SuiteCommit)
			assert.Equal(t, writtenTests, run.TestSource)
			var req verifyrun.Request
			readJSONFile(t, filepath.Join(runsDir, run.RunID, "request.json"), &req)
			require.NoError(t, verifyrun.Wait(runsDir, run.RunID))
			runCache, err := os.ReadFile(filepath.Join(runsDir, run.RunID, "received-build-cache"))
			require.NoError(t, err)
			assert.Equal(t, cp.buildCacheDir, string(runCache), "the control plane passes its own cache to the supervisor")
			want := layoutPlan(repo, repo.candidate, acceptedTests)
			want.BaseCommit = repo.tests
			want.RequestRevision = card.RequestRevision
			want.WorkDir = filepath.Join(runsDir, run.RunID, "work")
			assert.Equal(t, want, withoutReport(req.Plan), "the run builds the candidate and runs the accepted tests")

			read, err := cp.GetVerification(builder, &genhighbay.GetVerificationPayload{RunID: run.RunID})
			require.NoError(t, err)
			assert.Equal(t, writtenTests, read.TestSource, "get_verification")
			listed, err := cp.ListVerifications(builder, &genhighbay.ListVerificationsPayload{ChangeID: "chg"})
			require.NoError(t, err)
			require.NotEmpty(t, listed.Runs)
			assert.Equal(t, writtenTests, listed.Runs[0].TestSource, "list_verifications")
			if server.name == "server reopened from the same card store" {
				build, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
				require.NoError(t, err)
				open, ok := build.Build.AsStarted()
				require.True(t, ok)
				_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: card.ChangeID, StartedAt: open.StartedAt})
				require.NoError(t, err)
				_, err = cp.StartLiveTarget(builder, livePayload)
				assertRefusalSays(t, err, "no_build", "change \"chg\" has no build with a test writer")
			}
		})
	}
}

// TestVerifyChangeRefusesWhatItCannotRunWithItsStep verifies each refusal of
// verify_change in a project without stored verification settings, before
// any run starts: called directly, over HTTP (409, the refusal's name, a
// message that ends with its step) and through the MCP tool as the builder,
// whose result carries the same refusal. Live starts share the test and
// repository checks, but may inspect a commit before verification accepts
// it as the assembled candidate. A candidate that also fails a Studio
// contract check is refused for its tests while they cannot run, as live
// starts refuse it, and for the contract once they are accepted.
func TestVerifyChangeRefusesWhatItCannotRunWithItsStep(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	repo := newLayoutStoryRepo(t, filepath.Join(root, "repo"), refundStory("Refund over the limit waits"))
	unknown := strings.Repeat("e", 40)
	// assignedStep ends the refusal of a build whose tests are assigned.
	const assignedStep = "The Tester writes the required tests and reports them finished. The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready."
	const (
		// noBuild starts no build.
		noBuild = iota
		// withoutTestWriter starts a build while the project has stored
		// settings, which saves it without a test writer, and then serves
		// the project without them.
		withoutTestWriter
		// assigned starts a build whose tests are not reported yet.
		assigned
		// accepted starts a build and accepts its tests at the case's commit.
		accepted
	)
	cases := []struct {
		name      string
		loseGit   bool
		build     int
		tests     string
		otherRev  bool
		candidate string
		refusal   string
		reason    string
		step      string
	}{
		{
			name: "no build", build: noBuild, candidate: repo.candidate,
			refusal: "no_build", reason: `change "chg" has no build with a test writer, so no tests are accepted for revision`,
			step: "the user starts a build on the views page",
		},
		{
			name: "build started without a test writer", build: withoutTestWriter, candidate: repo.candidate,
			refusal: "no_build", reason: `change "chg" has no build with a test writer, so no tests are accepted for revision`,
			step: "the user starts a build on the views page",
		},
		{
			name: "build of another revision", build: accepted, tests: repo.tests, otherRev: true, candidate: repo.candidate,
			refusal: "no_build", reason: "This build is from an earlier version of this request, and a newer version has since been agreed.",
			step: "the user starts a build for it from Work.",
		},
		{
			name: "tests not accepted", build: assigned, candidate: repo.candidate,
			refusal: "tests_not_accepted", reason: "The tests of this build are not accepted (assigned).",
			step: assignedStep,
		},
		{
			name: "tests not accepted for a candidate with a Go workspace file", build: assigned, candidate: repo.goWork,
			refusal: "tests_not_accepted", reason: "The tests of this build are not accepted (assigned).",
			step: assignedStep,
		},
		{
			name: "accepted tests for a candidate with a Go workspace file", build: accepted, tests: repo.tests, candidate: repo.goWork,
			refusal: "conflict",
			reason:  "candidate commit " + repo.goWork + " contains Go workspace files ('go.work'); Studio builds forbid committed go.work/go.work.sum files",
			step:    "remove them, commit, and try again",
		},
		{
			name: "unknown candidate commit", build: accepted, tests: repo.tests, candidate: unknown,
			refusal: "conflict", reason: "the candidate commit " + unknown + " is not in the project's repository",
			step: "commit it and try again",
		},
		{
			name: "accepted tests without their entry point", build: accepted, tests: repo.noEntry, candidate: repo.candidate,
			refusal: "no_test_layout",
			reason:  "commit " + repo.noEntry + " does not have the test layout highbay init makes (it has no folder services/shop/eval/gen/cmd/shop-evals)",
			step:    "the test writer reports again, so Highbay checks and records its tests again",
		},
		{
			name: "accepted tests' commit no longer in the repository", build: accepted, tests: strings.Repeat("f", 40), candidate: repo.candidate,
			refusal: "no_test_layout", reason: "the accepted tests' commit " + strings.Repeat("f", 40) + " is not in the project's repository",
			step: "the test writer reports again, so Highbay records the tests anew, or the user builds again",
		},
		{
			name: "project folder lost its Git metadata", loseGit: true, build: accepted, tests: repo.tests, candidate: repo.candidate,
			refusal: "no_test_layout", reason: "is not inside a git repository, so it has no commits to verify",
			step: "make the project folder a git repository and commit it",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := cloneLayoutRepo(t, repo)
			gitForLayoutTest(t, repo.workspace, "checkout", "-q", "--detach", repo.tests)
			runsDir := filepath.Join(realTempDir(t), "runs")
			self, err := os.Executable()
			require.NoError(t, err)
			opts := Options{BuildCacheDir: testmodule.CompilerCache(t),
				WorkspaceDir:    repo.workspace,
				RunsDir:         runsDir,
				HighbayVersion:  testHighbayVersion,
				WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
				Live:            &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve"), StartTimeout: time.Minute},
			}
			var cp *ControlPlane
			var card *genhighbay.ChangeCard
			if tc.build == withoutTestWriter {
				cp, card = builtWithoutTestWriter(t, opts)
			} else {
				cp = newBuildControlPlane(t, opts)
				card = saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
			}
			builder := asCaller("alice@example.com", CallerBuilder)
			if tc.build == assigned || tc.build == accepted {
				saveLayoutBuildFixture(t, cp, card, repo)
			}
			if tc.build == accepted {
				acceptTests(t, cp, "chg", tc.tests)
			}
			if tc.build == assigned || tc.build == accepted {
				// The build is assembled at the case's candidate, so the refusal
				// comes from that commit; an unknown commit cannot be assembled
				// and is refused against the layout candidate.
				assembled := tc.candidate
				if assembled == unknown {
					assembled = repo.candidate
				}
				readBuilderCandidateFixture(t, cp, card, assembled)
				require.Equal(t, assembled, mustOpenBuildFile(t, cp).AssembledCommit, "the saved build's assembled commit")
			}
			if tc.otherRev {
				card = saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits for a manager"))
			}
			if tc.loseGit {
				repoRoot := filepath.Dir(filepath.Dir(repo.workspace))
				require.NoError(t, os.Rename(filepath.Join(repoRoot, ".git"), filepath.Join(t.TempDir(), "git-metadata")))
			}
			srv := roleServer(t, cp)
			candidate := tc.candidate
			body := `{"request_revision":"` + card.RequestRevision + `","candidate_commit":"` + candidate + `"}`
			refusal, reason, step := tc.refusal, tc.reason, tc.step
			if candidate == unknown {
				reason = "candidate_commit " + unknown + " does not match this Studio build's assembled candidate commit " + repo.candidate
				step = "see the assembled commit in the build view"
			}

			_, err = cp.VerifyChange(builder, &genhighbay.VerifyChangePayload{ChangeID: "chg", RequestRevision: card.RequestRevision, CandidateCommit: candidate})
			assertRefusalSays(t, err, refusal, reason)
			status, raw := httpCall(t, srv.URL, "builder", http.MethodPost, "/changes/chg/verifications", body)
			assert.Equal(t, http.StatusConflict, status, raw)
			var refused struct {
				Name    string `json:"name"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &refused), raw)
			assert.Equal(t, refusal, refused.Name, "over HTTP")
			assert.Contains(t, refused.Message, reason, "over HTTP")
			assert.True(t, strings.HasSuffix(refused.Message, step), "over HTTP the message ends with its step: %s", refused.Message)
			failure, _ := mcpToolCall(t, srv.URL, "builder", "verify_change",
				`{"change_id":"chg","request_revision":"`+card.RequestRevision+`","candidate_commit":"`+candidate+`"}`)
			assert.Contains(t, failure, reason, "through the MCP tool")
			assert.Contains(t, failure, step, "through the MCP tool")
			runs, _, err := verifyrun.List(runsDir, "alice@example.com", "chg")
			require.NoError(t, err)
			assert.Empty(t, runs, "no run is accepted")

			_, err = cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{ChangeID: "chg", CandidateCommit: candidate})
			assertRefusalSays(t, err, tc.refusal, tc.reason)
			assert.Nil(t, cp.owned, "no live copy is started")
		})
	}
}

// TestStarterPlanRejectsInvalidLayoutCandidates checks the layout reader at
// the point that can inspect commits which a numbered build cannot assemble.
func TestStarterPlanRejectsInvalidLayoutCandidates(t *testing.T) {
	t.Parallel()
	repo := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	cp := planServer(t, repo.workspace)
	for _, tc := range []struct {
		name      string
		candidate string
		reason    refusalReason
		want      string
	}{
		{"missing command package", repo.noProgram, refusedNoLayout, "it has no folder services/shop/services/shop/cmd/shop"},
		{"changed acceptance file", repo.modifiedTestFile, refusedTestModuleChanged, "(services/shop/eval/acceptance/hooks.go)"},
		{"added acceptance file", repo.addedTestFile, refusedTestModuleChanged, "(services/shop/eval/acceptance/helper.go)"},
		{"unrelated history", repo.orphanCandidate, refusedNoCommonBase, "shares no history with the accepted tests' commit " + repo.tests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.writtenTestPlanAt(t.Context(), tc.candidate, repo.tests, repo.tests, testWriterActs)
			var refusal *layoutRefusal
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, tc.reason, refusal.reason)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// TestANewAcceptanceChangesOnlyTheTestsCommit verifies that verifying the
// same candidate after Highbay accepted the tests again, at another commit,
// saves a plan equal to the one before except for the tests' commit (and the
// run's own work folder).
func TestANewAcceptanceChangesOnlyTheTestsCommit(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	repo := newLayoutStoryRepo(t, filepath.Join(root, "repo"), refundStory("Refund over the limit waits"))
	gitForLayoutTest(t, repo.workspace, "checkout", "-q", "--detach", repo.tests)
	runsDir := filepath.Join(root, "runs")
	cp := newBuildControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir:    repo.workspace,
		RunsDir:         runsDir,
		HighbayVersion:  testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
	})
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
	build := saveLayoutBuildFixture(t, cp, card, repo)
	readBuilderCandidateFixture(t, cp, card, repo.candidate)
	// verifyAfterAccepting accepts the tests at commit, verifies the
	// candidate and returns the saved plan.
	verifyAfterAccepting := func(commit string) verify.Plan {
		acceptTests(t, cp, "chg", commit)
		run, err := cp.VerifyChange(asCaller("alice@example.com", CallerBuilder), &genhighbay.VerifyChangePayload{
			ChangeID: "chg", RequestRevision: card.RequestRevision, CandidateCommit: repo.candidate,
		})
		require.NoError(t, err)
		var req verifyrun.Request
		readJSONFile(t, filepath.Join(runsDir, run.RunID, "request.json"), &req)
		return req.Plan
	}

	first := verifyAfterAccepting(repo.tests)
	revisedTests := commitStudioMutation(t, filepath.Dir(filepath.Dir(repo.workspace)), repo.tests,
		testwriter.TestsRole.Branch(build.Number), map[string]string{
			"services/shop/eval/acceptance/hooks.go": "package acceptance\n\n// Revised acceptance tests.\n",
		})
	second := verifyAfterAccepting(revisedTests)
	assert.Equal(t, repo.tests, first.SuiteCommit)
	assert.Equal(t, revisedTests, second.SuiteCommit)
	assert.NotEqual(t, first.WorkDir, second.WorkDir, "each run has its own work folder")
	second.SuiteCommit, second.WorkDir = first.SuiteCommit, first.WorkDir
	assert.Equal(t, first, second, "nothing else changes")
}

// TestVerifyChangeSaysWhoActsUntilTheTestsAreAccepted verifies that
// verify_change refuses a build whose tests are not accepted, in each state
// the test writer's assignment can be in, naming the state and who acts next,
// and starts no run.
func TestVerifyChangeSaysWhoActsUntilTheTestsAreAccepted(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	repo := newLayoutStoryRepo(t, filepath.Join(root, "repo"), refundStory("Refund over the limit waits"))
	cases := []struct {
		name string
		tw   testWriterAssignment
		want string
	}{
		{
			name: "reported", tw: testWriterAssignment{State: testsReported, Findings: []string{}},
			want: "(reported). Highbay is checking the Tester's report. The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready.",
		},
		{
			name: "needs changes", tw: testWriterAssignment{State: testsNeedChanges, Findings: []string{"refund_over_limit is missing"}, CheckedAt: time.Now()},
			want: "(needs changes). The Tester fixes Highbay's findings and reports again. The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready.",
		},
		{
			name: "could not run", tw: testWriterAssignment{
				State: testsCouldNotRun, Findings: []string{}, Reason: "git could not write the tests branch",
				Step: "Free disk space, then report again.", CheckedAt: time.Now(),
			},
			want: "(could not run). Highbay's check could not run (git could not write the tests branch). Build shows who acts next. The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := cloneLayoutRepo(t, repo)
			gitForLayoutTest(t, repo.workspace, "checkout", "-q", "--detach", repo.tests)
			runsDir := filepath.Join(realTempDir(t), "runs")
			cp := newBuildControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
				WorkspaceDir:    repo.workspace,
				RunsDir:         runsDir,
				HighbayVersion:  testHighbayVersion,
				WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
			})
			card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
			saveLayoutBuildFixture(t, cp, card, repo)
			saveTestWriter(t, cp, "chg", tc.tw)
			readBuilderCandidateFixture(t, cp, card, repo.candidate)

			_, err := cp.VerifyChange(asCaller("alice@example.com", CallerBuilder), &genhighbay.VerifyChangePayload{
				ChangeID: "chg", RequestRevision: card.RequestRevision, CandidateCommit: repo.candidate,
			})
			assertRefusalSays(t, err, "tests_not_accepted", "The tests of this build are not accepted "+tc.want)
			_, err = os.Stat(runsDir)
			assert.ErrorIs(t, err, os.ErrNotExist, "no run is accepted")
		})
	}
}

// TestTestsNotAcceptedIsWordedForEachReader verifies that verify_change and
// approve_merge, refused for the same build in the same state, each give the
// text written for its reader: the builder's ends with the builder's own step,
// and the user's names Highbay's automatic verification (or where Build shows
// who acts next on a stopped check) and instructs no agent.
func TestTestsNotAcceptedIsWordedForEachReader(t *testing.T) {
	t.Parallel()
	repo := newLayoutStoryRepo(t, filepath.Join(realTempDir(t), "repo"), refundStory("Refund over the limit waits"))
	gitForLayoutTest(t, repo.workspace, "checkout", "-q", "--detach", repo.tests)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir:    repo.workspace,
		RunsDir:         filepath.Join(realTempDir(t), "runs"),
		HighbayVersion:  testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
	})
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
	saveLayoutBuildFixture(t, cp, card, repo)
	saveTestWriter(t, cp, "chg", testWriterAssignment{State: testsReported, Findings: []string{}})
	readBuilderCandidateFixture(t, cp, card, repo.candidate)

	_, verifyErr := cp.VerifyChange(asCaller("alice@example.com", CallerBuilder), &genhighbay.VerifyChangePayload{
		ChangeID: "chg", RequestRevision: card.RequestRevision, CandidateCommit: repo.candidate,
	})
	target := mustOpenBuildFile(t, cp).newestAcceptedTarget()
	_, approveErr := cp.ApproveMerge(asCaller("alice@example.com", CallerUser), &genhighbay.ApproveMergePayload{
		ChangeID: "chg", RequestRevision: card.RequestRevision, CandidateCommit: repo.candidate, ReportDigest: strings.Repeat("a", 64),
		TargetID: genhighbay.BuildTargetID(target.ID), RunID: verifyrun.NewRunID(),
	})
	for _, tc := range []struct {
		reader string
		err    error
		want   string
	}{
		{"builder", verifyErr, "The tests of this build are not accepted (reported). Highbay is checking the Tester's report. The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready."},
		{"user", approveErr, "the tests of this build are not accepted; their state is reported: Highbay is checking the test writer's report; Highbay starts verification automatically when the build is ready"},
	} {
		t.Run(tc.reader, func(t *testing.T) {
			var refusal *goa.ServiceError
			require.ErrorAs(t, tc.err, &refusal)
			assert.Equal(t, "tests_not_accepted", refusal.Name)
			assert.Equal(t, tc.want, refusal.Message)
		})
	}
}

// TestTestWriterReadsOnlyTheRunsOfAnAssignedChange verifies that the test
// writer reads and lists the runs of a change it has an assignment for, and
// is refused the runs of a change without a build, of a build started without
// a test writer, and every run of a project that verifies with the stored
// evaluator, which has no test writer.
func TestTestWriterReadsOnlyTheRunsOfAnAssignedChange(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	repo := newLayoutStoryRepo(t, filepath.Join(root, "repo"), refundStory("Refund over the limit waits"))
	cases := []struct {
		name    string
		stored  bool
		build   bool
		builder bool
		allowed bool
	}{
		{name: "assigned change", build: true, allowed: true},
		{name: "change without a build"},
		{name: "build started without a test writer", builder: true},
		{name: "stored evaluator", stored: true, build: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := cloneLayoutRepo(t, repo)
			gitForLayoutTest(t, repo.workspace, "checkout", "-q", "--detach", repo.tests)
			runsDir := filepath.Join(realTempDir(t), "runs")
			opts := Options{WorkspaceDir: repo.workspace, RunsDir: runsDir, HighbayVersion: testHighbayVersion}
			exit := []string{"/bin/sh", "-c", "exit 0", "sh"}
			if tc.stored {
				plan := layoutPlan(repo, "", repo.tests)
				plan.ReportDir = realTempDir(t)
				opts.BuildCacheDir = testmodule.CompilerCache(t)
				opts.Verification = &VerificationConfig{RunsDir: runsDir, Plan: plan, Command: exit, Timeout: time.Hour}
			} else {
				opts.BuildCacheDir = testmodule.CompilerCache(t)
				opts.WrittenTestRuns = &WrittenTestRuns{ReportDir: realTempDir(t), Command: exit, Timeout: time.Hour}
			}
			var cp *ControlPlane
			var card *genhighbay.ChangeCard
			if tc.builder {
				cp, card = builtWithoutTestWriter(t, opts)
			} else {
				cp = newBuildControlPlane(t, opts)
				card = saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
			}
			testWriter := asCaller("alice@example.com", CallerTestWriter)
			if tc.build {
				saveLayoutBuildFixture(t, cp, card, repo)
			}
			if !tc.stored && tc.build {
				acceptTests(t, cp, "chg", repo.tests)
			}
			if tc.build {
				readBuilderCandidateFixture(t, cp, card, repo.candidate)
			}
			runID := startRunFor(t, cp, tc.stored || tc.build, card, repo, runsDir)

			read, getErr := cp.GetVerification(testWriter, &genhighbay.GetVerificationPayload{RunID: runID})
			listed, listErr := cp.ListVerifications(testWriter, &genhighbay.ListVerificationsPayload{ChangeID: "chg"})
			if !tc.allowed {
				assertRefusalSays(t, getErr, "forbidden", "the test writer reads only the runs of a change it has an assignment for")
				assertRefusalSays(t, listErr, "forbidden", "the test writer reads only the runs of a change it has an assignment for")
				return
			}
			require.NoError(t, getErr)
			require.NoError(t, listErr)
			assert.Equal(t, runID, read.RunID)
			require.Len(t, listed.Runs, 1)
			assert.Equal(t, runID, listed.Runs[0].RunID)
		})
	}
}

// TestWrittenTestLayoutAcrossRegenerationMergeAndNextBuild exercises the
// layout's acceptance-file baseline through regeneration, a person's merge
// of accepted tests, and a subsequent numbered build. The plan checks raw
// commits before repair, and verification starts only from the repaired,
// assembled candidate.
func TestWrittenTestLayoutAcrossRegenerationMergeAndNextBuild(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	repoDir := filepath.Join(root, "repo")
	repo := newLayoutStoryRepo(t, repoDir, refundStory("Refund over the limit waits"))
	cp := newBuildControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
		CardsDir:        filepath.Join(root, "cards"),
		WorkspaceDir:    repo.workspace,
		RunsDir:         filepath.Join(root, "runs"),
		HighbayVersion:  testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
	})
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)

	// The Tester reads the numbered assignment and writes tests in its copy.
	writeAcceptedTests := func(card *genhighbay.ChangeCard, source string) string {
		t.Helper()
		build := mustOpenBuildFile(t, cp)
		base := build.testsBaseCommit()
		copy, err := testwriter.MakeCopy(t.Context(), repo.workspace, testwriter.TestsRole,
			testwriter.TestsRole.Branch(build.Number), base)
		require.NoError(t, err)
		assignment := testWriterMaterial(t, cp, asCaller("alice@example.com", CallerTestWriter))
		require.Equal(t, copy.Project(), assignment.WorkingFolder)
		assert.Equal(t, base, strings.TrimSpace(gitForLayoutTest(t, copy.Project(), "rev-parse", "HEAD")))
		writeTree(t, copy.Project(), map[string]string{"eval/acceptance/story_test.go": source})
		commit := commitAllForLayoutTest(t, copy.Project())
		acceptTests(t, cp, card.ChangeID, commit)
		return commit
	}

	card1 := saveBuildStoryCard(t, cp, "chg-1", StatusConfirmed, refundStory("Refund over the limit waits"))
	build1 := saveLayoutBuildFixture(t, cp, card1, repo)
	tests1 := writeAcceptedTests(card1, "package acceptance\n\n// Story 1 tests.\n")

	// Regeneration may update generated files. Files in a sibling folder
	// whose name also starts with gen remain the Tester's work.
	assignment, _ := readBuilderFixture(t, cp, card1)
	working := assignment.WorkingFolder
	commitLayout := func(files map[string]string) string {
		t.Helper()
		writeTree(t, working, files)
		return commitAllForLayoutTest(t, working)
	}
	regenerated := commitLayout(map[string]string{
		"services/shop/cmd/shop/refund.go":       "package main\n\n// Refund v1.\n",
		"eval/AGENTS_QUICKSTART.md":              "# Quickstart\n",
		"eval/" + genpublish.PendingManifestPath: "[\"AGENTS_QUICKSTART.md\"]\n",
		"eval/gen/cmd/shop-evals/main.go":        "package main\n\n// Regenerated.\nfunc main() {}\n",
	})
	plan, err := cp.writtenTestPlanAt(t.Context(), regenerated, tests1, build1.testsBaseCommit(), testWriterActs)
	require.NoError(t, err)
	assert.Equal(t, regenerated, plan.CandidateCommit)
	assert.Equal(t, tests1, plan.SuiteCommit)

	genx := commitLayout(map[string]string{
		"eval/genx/notgen.go":     "package genx\n",
		"eval/gen/tools/go.mod":   "module example.com/tools\n",
		"eval/gen/tools/gen/data": "generated by another tool\n",
	})
	_, err = cp.writtenTestPlanAt(t.Context(), genx, tests1, build1.testsBaseCommit(), testWriterActs)
	assert.ErrorContains(t, err, "since base commit "+build1.testsBaseCommit()+" (services/shop/eval/gen/tools/gen/data, services/shop/eval/gen/tools/go.mod, services/shop/eval/genx/notgen.go)")
	gitForLayoutTest(t, working, "reset", "-q", "--hard", regenerated)

	// A merge containing the accepted tests may match their files exactly.
	// Editing those files during the merge changes what the layout will run.
	gitForLayoutTest(t, working, "merge", "-q", "--no-ff", "--no-commit", tests1)
	tampered := commitLayout(map[string]string{"eval/acceptance/hooks.go": "package acceptance\n\n// Tampered during merge.\n"})
	_, err = cp.writtenTestPlanAt(t.Context(), tampered, tests1, build1.testsBaseCommit(), testWriterActs)
	assert.ErrorContains(t, err, "since base commit "+tests1+" (services/shop/eval/acceptance/hooks.go)")
	gitForLayoutTest(t, working, "reset", "-q", "--hard", regenerated)
	gitForLayoutTest(t, working, "merge", "-q", "--no-ff", "-m", "merge accepted tests", tests1)
	merged := strings.TrimSpace(gitForLayoutTest(t, working, "rev-parse", "HEAD"))
	_, err = cp.writtenTestPlanAt(t.Context(), merged, tests1, build1.testsBaseCommit(), testWriterActs)
	require.NoError(t, err)

	// The person takes the merge into the project. The next Build starts
	// from that commit, with its new agreed design on the generated base.
	gitForLayoutTest(t, repo.workspace, "merge", "-q", "--ff-only", merged)
	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: card1.ChangeID, StartedAt: build1.StartedAt.Format(time.RFC3339Nano)})
	require.NoError(t, err)
	card2 := saveBuildStoryCard(t, cp, "chg-2", StatusConfirmed, refundStory("Refund over the limit waits for a director"))
	build2 := saveLayoutBuildFixture(t, cp, card2, repo)
	require.Equal(t, merged, build2.Base)
	files := map[string]string{}
	for file, content := range authoredDesignFixture(t, cp, build2.DesignCommit) {
		files["services/shop/"+file] = content
	}
	base2 := commitStudioMutation(t, repoDir, merged, testwriter.BaseBranch(build2.Number, 0), files)
	build2.BaseCommits[0], build2.Targets[0].BaseCommit = base2, base2
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(build2)
	cp.mu.Unlock()
	require.NoError(t, err)
	tests2 := writeAcceptedTests(card2, "package acceptance\n\n// Story 2 tests.\n")

	// Refusals name the base versions and paths the Builder must restore.
	assignment, _ = readBuilderFixture(t, cp, card2)
	working = assignment.WorkingFolder
	hooks := filepath.Join(working, "eval", "acceptance", "hooks.go")
	require.NoError(t, os.Remove(hooks))
	require.NoError(t, os.Symlink("../../go.mod", hooks))
	modified := commitLayout(map[string]string{
		"services/shop/cmd/shop/refund.go": "package main\n\n// Director approval.\n",
		"eval/acceptance/story_test.go":    "package acceptance\n\n// Builder tampered with story_test.go.\n",
		"eval/acceptance/helper.go":        "package acceptance\n\n// Builder added helper.go.\n",
	})
	_, err = cp.writtenTestPlanAt(t.Context(), modified, tests2, base2, testWriterActs)
	require.ErrorContains(t, err, "since base commit "+base2+
		" (services/shop/eval/acceptance/helper.go, services/shop/eval/acceptance/hooks.go, services/shop/eval/acceptance/story_test.go);"+
		" tests in services/shop/eval belong to the test writer, not the builder:"+
		" restore these files to their versions or absence in commit "+base2+", commit, and call verify_change or start_live_target again")
	assert.NotContains(t, err.Error(), "git restore")
	assert.NotContains(t, err.Error(), "git rm")
	gitForLayoutTest(t, working, "restore", "--source="+base2, "--staged", "--worktree", "--",
		":(top,literal)services/shop/eval/acceptance/helper.go",
		":(top,literal)services/shop/eval/acceptance/hooks.go",
		":(top,literal)services/shop/eval/acceptance/story_test.go")
	fixed := commitAllForLayoutTest(t, working)

	require.NoError(t, os.Remove(hooks))
	deleted := commitAllForLayoutTest(t, working)
	_, err = cp.writtenTestPlanAt(t.Context(), deleted, tests2, base2, testWriterActs)
	assert.ErrorContains(t, err, "since base commit "+base2+" (services/shop/eval/acceptance/hooks.go)")
	gitForLayoutTest(t, working, "restore", "--source="+base2, "--staged", "--worktree", "--",
		":(top,literal)services/shop/eval/acceptance/hooks.go")
	restored := commitAllForLayoutTest(t, working)
	assert.Equal(t, strings.TrimSpace(gitForLayoutTest(t, working, "rev-parse", fixed+"^{tree}")),
		strings.TrimSpace(gitForLayoutTest(t, working, "rev-parse", restored+"^{tree}")))

	saveAssembledCandidateFixture(t, cp, restored)
	run, err := cp.VerifyChange(builder, &genhighbay.VerifyChangePayload{
		ChangeID: card2.ChangeID, RequestRevision: card2.RequestRevision, CandidateCommit: restored,
	})
	require.NoError(t, err)
	assert.Equal(t, restored, run.CandidateCommit)
	assert.Equal(t, tests2, run.SuiteCommit)
	serviceWork, err := os.ReadFile(filepath.Join(working, "services", "shop", "cmd", "shop", "refund.go"))
	require.NoError(t, err)
	assert.Contains(t, string(serviceWork), "Director approval.", "recovery preserves the builder's own service work")
}

// TestWrittenTestLayoutReportsChangedFilesBelowAtAndAboveLimit verifies
// maxChangedTestFiles (20) below (19), at (20), and above (21),
// including two-round recovery when 21 hand-written files are changed in the
// test module.
func TestWrittenTestLayoutReportsChangedFilesBelowAtAndAboveLimit(t *testing.T) {
	t.Parallel()
	for _, count := range []int{19, 20, 21} {
		t.Run(fmt.Sprintf("files_%d", count), func(t *testing.T) {
			t.Parallel()
			repo := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
			cp := planServer(t, repo.workspace)
			working := repo.workspace

			files := map[string]string{
				"eval/acceptance/hooks.go": "package acceptance\n\n// Modified existing file (sorts after added_XX.go).\n",
			}
			for i := 1; i < count; i++ {
				name := filepath.Join("eval", "acceptance", fmt.Sprintf("added_%02d.go", i))
				files[filepath.ToSlash(name)] = "package acceptance\n"
			}
			writeTree(t, working, files)
			gitForLayoutTest(t, working, "add", "-A")
			gitForLayoutTest(t, working, "commit", "-q", "-m", "touch test files")
			badCommit := strings.TrimSpace(gitForLayoutTest(t, working, "rev-parse", "HEAD"))

			_, err := cp.writtenTestPlanAt(t.Context(), badCommit, repo.tests, repo.tests, testWriterActs)
			var refusal *layoutRefusal
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, refusedTestModuleChanged, refusal.reason)
			assert.Equal(t, 20, maxChangedTestFiles)
			if count <= 20 {
				assert.NotContains(t, refusal.Error(), " more)")
			} else {
				assert.Contains(t, refusal.Error(), " (and 1 more));")
			}

			assert.Contains(t, refusal.Error(), "restore these files to their versions or absence in commit "+repo.tests)
			assert.NotContains(t, refusal.Error(), "git restore")
			assert.NotContains(t, refusal.Error(), "git rm")
			// Recover only the named first twenty files. For 21, hooks.go
			// sorts last and remains for the next refusal and recovery round.
			var shown []string
			for i := 1; i < count; i++ {
				shown = append(shown, fmt.Sprintf("services/shop/eval/acceptance/added_%02d.go", i))
			}
			if count <= maxChangedTestFiles {
				shown = append(shown, "services/shop/eval/acceptance/hooks.go")
			}
			wantNames := strings.Join(shown, ", ")
			if count > maxChangedTestFiles {
				wantNames += " (and 1 more)"
			}
			assert.Contains(t, refusal.Error(), "("+wantNames+");")
			args := []string{"restore", "--source=" + repo.tests, "--staged", "--worktree", "--"}
			for _, file := range shown {
				args = append(args, ":(top,literal)"+file)
			}
			gitForLayoutTest(t, working, args...)
			gitForLayoutTest(t, working, "commit", "-q", "-m", "round 1 restore")
			afterRound1 := strings.TrimSpace(gitForLayoutTest(t, working, "rev-parse", "HEAD"))

			if count <= 20 {
				plan, err := cp.writtenTestPlanAt(t.Context(), afterRound1, repo.tests, repo.tests, testWriterActs)
				require.NoError(t, err)
				assert.Equal(t, afterRound1, plan.CandidateCommit)
				return
			}

			// For 21 files, round 1 removed the first 20 (added_01..added_20)
			// and round 2 names the 21st (hooks.go).
			_, err = cp.writtenTestPlanAt(t.Context(), afterRound1, repo.tests, repo.tests, testWriterActs)
			require.ErrorAs(t, err, &refusal)
			assert.Contains(t, refusal.Error(), "(services/shop/eval/acceptance/hooks.go);")
			assert.NotContains(t, refusal.Error(), " more)")

			assert.Contains(t, refusal.Error(), "restore these files to their versions or absence in commit "+repo.tests)
			gitForLayoutTest(t, working, "restore", "--source="+repo.tests, "--staged", "--worktree", "--",
				":(top,literal)services/shop/eval/acceptance/hooks.go")
			gitForLayoutTest(t, working, "commit", "-q", "-m", "round 2 restore")
			afterRound2 := strings.TrimSpace(gitForLayoutTest(t, working, "rev-parse", "HEAD"))

			plan, err := cp.writtenTestPlanAt(t.Context(), afterRound2, repo.tests, repo.tests, testWriterActs)
			require.NoError(t, err)
			assert.Equal(t, afterRound2, plan.CandidateCommit)
		})
	}
}

// saveLayoutBuildFixture records the agreed archives from the committed
// fixture profile before the candidate gate evaluates its dependencies.
func saveLayoutBuildFixture(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, repo layoutRepo) buildFile {
	t.Helper()
	build := saveAssignedBuildFixture(t, cp, card)
	build.DesignDeps = repo.designDeps
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(build)
	cp.mu.Unlock()
	require.NoError(t, err)
	return build
}

// cloneLayoutRepo isolates a scenario's numbered build refs while retaining
// its authored commits, so one table case never supplies another's foreign work.
func cloneLayoutRepo(t *testing.T, source layoutRepo) layoutRepo {
	t.Helper()
	root := realTempDir(t)
	entries, err := snapshotFixtureTree(filepath.Dir(filepath.Dir(source.workspace)))
	require.NoError(t, err)
	require.NoError(t, materializeFixtureTree(filepath.Join(root, "repo"), entries))
	source.workspace = filepath.Join(root, "repo", "services", "shop")
	return source
}

// newLayoutRepo authors the graph with the no-Story design used by
// buildableChange, including live-policy fixtures that never verify a candidate.
func newLayoutRepo(t *testing.T, dir string) layoutRepo {
	t.Helper()
	return newLayoutStoryRepo(t, dir, nil)
}

// newLayoutStoryRepo authors the matching saved design before any immutable
// graph IDs exist, then commits the test-module states layoutRepo names.
func newLayoutStoryRepo(
	t *testing.T, dir string, stories []designeval.StorySummary,
) layoutRepo {
	t.Helper()
	storySrc := buildStorySource(t, stories)
	raw, _ := layoutStoryRepoTrees.LoadOrStore(storySrc, &cachedLayoutRepo{})
	cached := raw.(*cachedLayoutRepo)
	cached.once.Do(func() {
		tmp := t.TempDir()
		profile := filepath.Join("..", "project", "testdata", "story-fixture")
		module, err := os.ReadFile(filepath.Join(profile, "go.mod"))
		if err != nil {
			cached.err = err
			return
		}
		sum, err := os.ReadFile(filepath.Join(profile, "go.sum"))
		if err != nil {
			cached.err = err
			return
		}
		authored := map[string]string{
			"design/build_fixture.go": storySrc,
			"go.mod":                  strings.Replace(string(module), "module example.com/story-design", "module example.com/shop", 1),
			"go.sum":                  string(sum),
		}
		cached.repo, cached.err = buildLayoutStoryRepoInDir(t.Context(), tmp, authored)
		if cached.err != nil {
			return
		}
		if len(stories) > 0 {
			cached.repo.designDeps, cached.err = layoutDesignDependencies(module, string(sum))
			if cached.err != nil {
				return
			}
		}
		cached.entries, cached.err = snapshotFixtureTree(tmp)
	})
	require.NoError(t, cached.err)
	require.NoError(t, materializeFixtureTree(dir, cached.entries))
	out := cached.repo
	out.workspace = filepath.Join(dir, "services", "shop")
	return out
}

// layoutDesignDependencies reads the versions and archive sums of the two
// requirements the Story fixture loads. Older version sums in the fixture
// lockfile don't bind the agreed source.
func layoutDesignDependencies(module []byte, sum string) (map[string]string, error) {
	profile, err := modfile.Parse("go.mod", module, nil)
	if err != nil {
		return nil, err
	}
	digests := make(map[string]string, len(profile.Require))
	for _, requirement := range profile.Require {
		name, version := requirement.Mod.Path, requirement.Mod.Version
		for line := range strings.Lines(sum) {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[0] == name && fields[1] == version {
				digests[name] = version + "#" + fields[2]
				break
			}
		}
		if digests[name] == "" {
			return nil, fmt.Errorf("layout fixture has no archive checksum for %s %s", name, version)
		}
	}
	return digests, nil
}

// buildLayoutStoryRepoInDir constructs the layout fixture repository once
// inside dir so tests can materialize isolated copies without spawning git.
func buildLayoutStoryRepoInDir(ctx context.Context, dir string, authored map[string]string) (layoutRepo, error) {
	workspace := filepath.Join(dir, "services", "shop")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return layoutRepo{}, err
	}
	runGit := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
		cmd.Dir = dir
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "GIT_") {
				env = append(env, kv)
			}
		}
		cmd.Env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %v: %w: %s", args, err, string(out))
		}
		return string(out), nil
	}
	writeMap := func(files map[string]string) error {
		for rel, content := range files {
			p := filepath.Join(workspace, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				return err
			}
		}
		return nil
	}
	commit := func(edit func() error) (string, error) {
		if err := edit(); err != nil {
			return "", err
		}
		if _, err := runGit("add", "-A"); err != nil {
			return "", err
		}
		if _, err := runGit("commit", "-q", "--allow-empty", "-m", "fixture"); err != nil {
			return "", err
		}
		sha, err := runGit("rev-parse", "HEAD")
		return strings.TrimSpace(sha), err
	}
	if _, err := runGit("init", "-q"); err != nil {
		return layoutRepo{}, err
	}
	for _, kv := range [][2]string{{"maintenance.auto", "false"}, {"gc.auto", "0"}} {
		if _, err := runGit("config", kv[0], kv[1]); err != nil {
			return layoutRepo{}, err
		}
	}
	var repo layoutRepo
	var err error
	repo.workspace = workspace
	writeStarter := func() error {
		if err := writeMap(shopLayout); err != nil {
			return err
		}
		if err := writeMap(authored); err != nil {
			return err
		}
		return publishLayoutEvalProgram(ctx, filepath.Join(workspace, "eval"), "shop",
			"// Code generated by highbay; DO NOT EDIT.\npackage main\n\nfunc main() {}\n")
	}
	if repo.tests, err = commit(writeStarter); err != nil {
		return layoutRepo{}, err
	}
	if repo.noEntry, err = commit(func() error {
		return os.RemoveAll(filepath.Join(workspace, "eval", "gen"))
	}); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("checkout", "-q", repo.tests); err != nil {
		return layoutRepo{}, err
	}
	if repo.candidate, err = commit(func() error {
		return writeMap(map[string]string{"services/shop/cmd/shop/refund.go": "package main\n"})
	}); err != nil {
		return layoutRepo{}, err
	}
	if repo.modifiedTestFile, err = commit(func() error {
		return writeMap(map[string]string{"eval/acceptance/hooks.go": "package acceptance\n\n// Builder edit.\n"})
	}); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("checkout", "-q", repo.candidate); err != nil {
		return layoutRepo{}, err
	}
	if repo.addedTestFile, err = commit(func() error {
		return writeMap(map[string]string{"eval/acceptance/helper.go": "package acceptance\n"})
	}); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("checkout", "-q", repo.candidate); err != nil {
		return layoutRepo{}, err
	}
	if repo.goWork, err = commit(func() error {
		return writeMap(map[string]string{"go.work": "go 1.24\n\nuse .\n"})
	}); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("checkout", "-q", repo.candidate); err != nil {
		return layoutRepo{}, err
	}
	if repo.noProgram, err = commit(func() error {
		return os.RemoveAll(filepath.Join(workspace, "services"))
	}); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("checkout", "-q", "--orphan", "orphan-candidate"); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("rm", "-rf", "-q", "."); err != nil {
		return layoutRepo{}, err
	}
	if repo.orphanCandidate, err = commit(func() error {
		if err := writeStarter(); err != nil {
			return err
		}
		return writeMap(map[string]string{"services/shop/cmd/shop/refund.go": "package main\n"})
	}); err != nil {
		return layoutRepo{}, err
	}
	if _, err := runGit("checkout", "-q", "-B", "main", repo.candidate); err != nil {
		return layoutRepo{}, err
	}
	return repo, nil
}

// gitForLayoutTest runs a trusted git command in dir for the layout fixture,
// with a fixed identity and no system or global configuration, and returns
// its output.
func gitForLayoutTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

// builtWithoutTestWriter starts alice's build of the confirmed change "chg"
// while the project has stored verification settings, which saves the build
// without a test writer, and then returns a control plane on the same card
// store with opts, which has none, together with the change.
func builtWithoutTestWriter(t *testing.T, opts Options) (*ControlPlane, *genhighbay.ChangeCard) {
	t.Helper()
	opts.CardsDir = filepath.Join(realTempDir(t), "cards")
	stored := opts
	stored.WrittenTestRuns, stored.Live = nil, nil
	stored.Verification = &VerificationConfig{
		RunsDir: opts.RunsDir, Plan: verify.Plan{ReportDir: realTempDir(t)},
		Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour,
	}
	first := newBuildControlPlane(t, stored)
	card := saveBuildStoryCard(t, first, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
	saveAssignedBuildFixture(t, first, card)
	assert.Equal(t, `"`+buildRolesBuilderOnly+`"`, jsonAt(t, readBuildFile(t, first, "chg"), "current", "roles"), "a stored evaluator's build has no test writer")
	require.NoError(t, first.Close())
	return newControlPlane(t, opts), card
}

// layoutPlan returns the plan that builds candidate's shop program and runs
// the generated entry point of the tests at tests, as writtenTestPlanAt makes it
// for repo, without the fields its callers add.
func layoutPlan(repo layoutRepo, candidate, tests string) verify.Plan {
	repoRoot := filepath.Dir(filepath.Dir(repo.workspace))
	return verify.Plan{
		CandidateRepo:   repoRoot,
		CandidateCommit: candidate,
		CandidateModule: "services/shop",
		Binaries:        map[string]string{"shop": "./services/shop/cmd/shop"},
		SuiteRepo:       repoRoot,
		SuiteCommit:     tests,
		SuiteModule:     "services/shop/eval",
		SuiteCommand:    "./gen/cmd/shop-evals",
		Tests:           verify.TestsWritten,
	}
}

// withoutReport returns plan without its report folder, which each server
// resolves from its own settings.
func withoutReport(plan verify.Plan) verify.Plan {
	plan.ReportDir = ""
	return plan
}

// acceptTests records, through the build store's save path, that Highbay
// accepted the test writer's tests of changeID's build at commit.
func acceptTests(t *testing.T, cp *ControlPlane, changeID, commit string) {
	t.Helper()
	saveTestWriter(t, cp, changeID, testWriterAssignment{State: testsAccepted, Read: true, Findings: []string{}, Commit: commit, CheckedAt: time.Now()})
}

// saveTestWriter saves tw as the test writer's assignment of changeID's
// build, through the build store's save path, keeping the working folder the
// build was started with, which no verdict changes.
func saveTestWriter(t *testing.T, cp *ControlPlane, changeID string, tw testWriterAssignment) {
	t.Helper()
	cp.mu.Lock()
	defer cp.mu.Unlock()
	build, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found, "change %q has a build", changeID)
	build.TestWriter = tw
	// A reported build has had at least one report; a verdict keeps its report's number.
	if tw.State != testsAssigned {
		build.ReportNumber = max(build.ReportNumber, 1)
	}
	require.NoError(t, cp.cards.saveOpenBuild(build))
}

// startRunFor starts a verification run of card for its owner and returns its
// run ID: through verify_change when verifiable, or, for a change without a
// build, by saving the run directly, since verify_change refuses it.
func startRunFor(t *testing.T, cp *ControlPlane, verifiable bool, card *genhighbay.ChangeCard, repo layoutRepo, runsDir string) string {
	t.Helper()
	if verifiable {
		run, err := cp.VerifyChange(asCaller("alice@example.com", CallerBuilder), &genhighbay.VerifyChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, CandidateCommit: repo.candidate,
		})
		require.NoError(t, err)
		return run.RunID
	}
	runID := verifyrun.NewRunID()
	plan := layoutPlan(repo, repo.candidate, repo.tests)
	plan.RequestRevision = card.RequestRevision
	plan.ReportDir = realTempDir(t)
	plan.WorkDir = filepath.Join(runsDir, runID, "work")
	_, err := verifyrun.Start(runsDir, verifyrun.Request{
		RunID: runID, Owner: "alice@example.com", ChangeID: card.ChangeID, AcceptedAt: time.Now().UTC(), Timeout: time.Hour, Plan: plan,
	}, []string{"/bin/sh", "-c", "exit 0", "sh"}, nil, t.TempDir())
	require.NoError(t, err)
	return runID
}

// assertRefusalSays checks that err is the design's refusal named name and
// that its message contains want.
func assertRefusalSays(t *testing.T, err error, name, want string) {
	t.Helper()
	var refusal *goa.ServiceError
	if assert.ErrorAs(t, err, &refusal) {
		assert.Equal(t, name, refusal.Name)
		assert.Contains(t, refusal.Message, want)
	}
}

// readJSONFile decodes the JSON file at p into v.
func readJSONFile(t *testing.T, p string, v any) {
	t.Helper()
	raw, err := os.ReadFile(p)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, v))
}
