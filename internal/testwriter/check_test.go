package testwriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

// fixtureSuite locates the fixture's suite module and the program the
// generator writes in it.
var fixtureSuite = Suite{Module: "eval", Command: "./gen/cmd/shop-evals"}

// refundStories has two finished flows and one draft.
var refundStories = []designeval.StorySummary{{
	Name: "Refunds",
	Flows: []designeval.StoryFlow{
		{Key: "refund-over-limit", Title: "A refund above the limit waits for a manager.", Complete: true},
		{Key: "store-credit-within-limit", Title: "A small refund becomes store credit.", Complete: true},
		{Key: "disputed-chargeback", Title: "A customer opens a chargeback.", Complete: false},
	},
}}

// fixture holds the generated and tidied project files; tests clone the files.
var fixture struct {
	mu sync.Mutex
	// files is the project's tree keyed by slash path, nil until built.
	files map[string]string
}

// fixtureDesign is the fixture's evaluation design: one service and one
// suite with one scenario written by hand. It imports Goa-AI's DSL, as the
// starter's does, so a step can tag a scenario.
const fixtureDesign = `package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa-ai/eval/dsl"
	. "goa.design/goa/v3/dsl"
)

// tag is Goa-AI's Tags, which a scenario may use.
var tag = Tags

var _ = Service("orders", func() {
	Method("get_order", func() {
		Payload(String)
		Result(String)
		HTTP(func() { GET("/orders/{id}") })
	})
})

var _ = Suite("shop_acceptance", func() {
	Description("Acceptance suite.")
	Timeout("30s")
	Scenario("prices_tea", func() {
		Description("Tea costs 350 cents.")
	})
})
`

// TestPrepareWritesOneRequiredMethodPerFinishedFlow prepares a working copy
// from a Story with two finished flows and a draft: the copy's generated
// suite requires one hook method per finished flow, the result names them by
// the generator's rule, and the project folder is byte-identical.
func TestPrepareWritesOneRequiredMethodPerFinishedFlow(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	repo, markers := newProject(t, fixtureProject(t))
	before := projectFiles(t, repo)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, TestsRole.Branch(1), "HEAD")
	require.NoError(t, err)

	required, err := testChecker.Prepare(t.Context(), wc, fixtureSuite, TestsRole.Branch(1), "HEAD", refundStories)
	require.NoError(t, err)
	assert.Equal(t, []designeval.StoryScenario{
		{Story: "Refunds", Key: "refund-over-limit", Scenario: "refund_over_limit", Hook: "RefundOverLimit"},
		{Story: "Refunds", Key: "store-credit-within-limit", Scenario: "store_credit_within_limit", Hook: "StoreCreditWithinLimit"},
	}, required)
	suiteGo, err := os.ReadFile(filepath.Join(wc.Project(), "eval", generatedSuite))
	require.NoError(t, err)
	assert.Contains(t, string(suiteGo), "RefundOverLimit(context.Context) (eval.Result, error)")
	assert.Contains(t, string(suiteGo), "StoreCreditWithinLimit(context.Context) (eval.Result, error)")
	assert.NotContains(t, string(suiteGo), "DisputedChargeback", "a draft flow requires nothing")
	assert.Equal(t, before, projectFiles(t, repo), "the project folder is not touched")
	assert.Empty(t, runGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
	assert.Empty(t, ranHooks(t, markers))
}

// TestPrepareGivesTheAuthorItsGenerationFailure breaks the copy's design, as
// its author could: Prepare returns an *AuthorError whose finding quotes the
// compiler, with no absolute path, and writes neither the Story table nor the
// generated folder, so the copy holds only the author's change.
func TestPrepareGivesTheAuthorItsGenerationFailure(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	repo, _ := newProject(t, fixtureProject(t))
	wc, err := MakeCopy(t.Context(), repo, TestsRole, TestsRole.Branch(1), "HEAD")
	require.NoError(t, err)
	design := filepath.Join(wc.Project(), "eval", "design", "design.go")
	raw, err := os.ReadFile(design)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(design, append(raw, "\nvar _ = undefinedInTheDesign\n"...), 0o600))

	_, err = testChecker.Prepare(t.Context(), wc, fixtureSuite, TestsRole.Branch(1), "HEAD", refundStories)
	var author *AuthorError
	require.ErrorAs(t, err, &author)
	assert.Equal(t, FindingGeneration, author.Finding.Kind)
	assert.Contains(t, author.Finding.Message, "undefinedInTheDesign")
	assert.NotContains(t, author.Finding.Message, wc.Dir())
	assert.NoFileExists(t, filepath.Join(wc.Project(), "eval", filepath.FromSlash(designeval.StoryTestsPath)))
	assert.Equal(t, "M eval/design/design.go", runGit(t, wc.Dir(), "status", "--porcelain", "--untracked-files=all"))
}

// TestCheckJudgesTheWorkingCopy plays the test writer through a prepared copy:
// each step changes the copy's files and checks it, and Check builds only the
// program it generates. Each of these returns one finding naming what is
// wrong:
//   - a missing hook method;
//   - an edit of the generated folder that drops a requirement;
//   - a hand-written program that only prints the required names;
//   - a scenario tagged holdout.
//
// A complete copy whose package prints noise, including a JSON object, on
// standard error and starts a child process while starting is accepted, and
// no child a listing started still runs afterwards: each listing's process
// group was stopped. Recording makes one unsigned commit holding the files
// as checked, with the generated folder written from the Story, even when
// the repository asks for signed commits. Each check writes the generated
// folder into the copy again, so the copy holds what was recorded.
func TestCheckJudgesTheWorkingCopy(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	project := fixtureProject(t)
	repo, markers := newProject(t, project)
	start := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	_, err = testChecker.Prepare(t.Context(), wc, fixtureSuite, branch, start, refundStories)
	require.NoError(t, err)
	prepared, err := os.ReadFile(filepath.Join(wc.Project(), "eval", generatedSuite))
	require.NoError(t, err)
	pidFile := filepath.Join(t.TempDir(), "children")
	quiet := childInit(pidFile, false)
	design := project["eval/design/design.go"]

	steps := []struct {
		name string
		// files are written into the copy's suite module before the check.
		files map[string]string
		// wantKind is the one expected finding's kind; empty means accepted.
		wantKind FindingKind
		// wantMessage lists fragments of that finding's message.
		wantMessage []string
	}{
		{
			name:        "an unwritten hook method",
			files:       map[string]string{"acceptance/acceptance.go": fixtureAcceptance(quiet, "StoreCreditWithinLimit")},
			wantKind:    FindingBuild,
			wantMessage: []string{"does not compile", "RefundOverLimit"},
		},
		{
			name:        "the generated folder edited to drop the requirement",
			files:       map[string]string{generatedSuite: project["eval/"+generatedSuite]},
			wantKind:    FindingBuild,
			wantMessage: []string{"RefundOverLimit"},
		},
		{
			name:        "a hand-written program that only prints the required names",
			files:       map[string]string{"cmd/shop-evals/main.go": hollowMain},
			wantKind:    FindingBuild,
			wantMessage: []string{"RefundOverLimit"},
		},
		{
			name: "a scenario tagged holdout",
			files: map[string]string{
				"acceptance/acceptance.go": fixtureAcceptance(quiet, "RefundOverLimit", "StoreCreditWithinLimit"),
				"design/design.go": strings.Replace(design,
					`Description("Tea costs 350 cents.")`, `Description("Tea costs 350 cents.")`+"\n\t\tTags(\"holdout\")", 1),
			},
			wantKind:    FindingHiddenTag,
			wantMessage: []string{`Scenario "prices_tea" is tagged holdout`},
		},
		{
			name:  "a complete copy that prints noise on standard error",
			files: map[string]string{"design/design.go": design},
		},
	}
	var accepted Verdict
	for _, step := range steps {
		writeFiles(t, filepath.Join(wc.Project(), "eval"), step.files)
		v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
		require.NoError(t, err, step.name)
		t.Logf("%s: %+v", step.name, v.Findings)
		assertNoAbsolutePath(t, v.Findings)
		if step.wantKind == "" {
			require.True(t, v.Accepted(), "%s: %+v", step.name, v.Findings)
			assert.Contains(t, v.DeclaredScenarios, "prices_tea", "extra authored scenarios remain visible to the report owner")
			assert.Contains(t, v.DeclaredScenarios, "refund_over_limit")
			assert.Contains(t, v.DeclaredScenarios, "store_credit_within_limit")
			accepted = v
			continue
		}
		require.Len(t, v.Findings, 1, "%s: %+v", step.name, v.Findings)
		assert.Equal(t, step.wantKind, v.Findings[0].Kind, step.name)
		for _, w := range step.wantMessage {
			assert.Contains(t, v.Findings[0].Message, w, step.name)
		}
		assert.LessOrEqual(t, len(v.Findings[0].Message), maxFindingBytes, step.name)
	}
	pids := readPIDs(t, pidFile)
	require.Len(t, pids, 2, "both successfully built listings started a child")
	for _, pid := range pids {
		assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "the listing's child %d was stopped with its group", pid)
	}

	// The repository asks for signed commits with a signing program that
	// leaves a marker and fails: a recorded commit is never signed.
	signer, signed := filepath.Join(t.TempDir(), "signer"), filepath.Join(t.TempDir(), "signed")
	require.NoError(t, os.WriteFile(signer, []byte("#!/bin/sh\n: > "+shquote.Quote(signed)+"\nexit 1\n"), 0o700))
	runGit(t, repo, "config", "commit.gpgsign", "true")
	runGit(t, repo, "config", "gpg.program", signer)
	commit, err := Record(t.Context(), accepted, branch, runGit(t, repo, "rev-parse", branch), "Add the accepted tests")
	require.NoError(t, err)
	assert.NoFileExists(t, signed, "the signing program never ran")
	assert.NotContains(t, runGit(t, repo, "cat-file", "commit", commit), "gpgsig")
	assert.Equal(t, start, runGit(t, repo, "rev-parse", commit+"^"), "one commit on top of the branch")
	assert.Equal(t, strings.TrimSpace(string(prepared)), runGit(t, repo, "show", commit+":eval/"+generatedSuite),
		"the commit holds the generated suite written from the Story, not the author's edit")
	assert.Empty(t, runGit(t, wc.Dir(), "status", "--porcelain", "--untracked-files=all"),
		"the copy holds what was recorded, the generated folder the check wrote included")
	changed := runGit(t, repo, "diff", "--name-only", start, commit)
	for _, p := range strings.Split(changed, "\n") {
		assert.True(t, strings.HasPrefix(p, "eval/"), "the commit changes only the test module, not %s", p)
	}
	assert.Empty(t, runGit(t, repo, "status", "--porcelain", "--untracked-files=all"))

	assert.Empty(t, ranHooks(t, markers))
}

// TestCheckIgnoresTheCopysOwnRepository rewrites the complete copy's .git in
// the two ways its author could, to a repository whose configuration defines
// the filter the copy's attributes name. Check still accepts the copy, the
// filter never runs, and Record commits the generated suite written from the
// Story. Checking again after the author edits that suite writes the suite
// into the copy again and returns the same commit.
func TestCheckIgnoresTheCopysOwnRepository(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	project := fixtureProject(t)
	repo, markers := newProject(t, project)
	start := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	_, err = testChecker.Prepare(t.Context(), wc, fixtureSuite, branch, start, refundStories)
	require.NoError(t, err)
	prepared, err := os.ReadFile(filepath.Join(wc.Project(), "eval", generatedSuite))
	require.NoError(t, err)
	writeFiles(t, wc.Dir(), map[string]string{
		"eval/.gitattributes":           authorsAttributes,
		"eval/acceptance/acceptance.go": fixtureAcceptance(quietInit, "RefundOverLimit", "StoreCreditWithinLimit"),
	})
	marker := filepath.Join(t.TempDir(), "filter-ran")
	record := func() string {
		t.Helper()
		v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
		require.NoError(t, err)
		require.True(t, v.Accepted(), "%+v", v.Findings)
		assert.NoFileExists(t, marker, "no program named inside the copy runs")
		commit, err := Record(t.Context(), v, branch, runGit(t, repo, "rev-parse", branch), "Add the accepted tests")
		require.NoError(t, err)
		assert.Equal(t, strings.TrimSpace(string(prepared)), runGit(t, repo, "show", commit+":eval/"+generatedSuite))
		return commit
	}
	// Put the author's nested repository in the snapshot before the first
	// Check so the second Check sees no new files when .git changes.
	pointCopysGitInside(t, wc.Dir(), marker)
	first := record()
	require.NotEqual(t, start, first)

	stale := project["eval/"+generatedSuite]
	require.NotEqual(t, string(prepared), stale)
	writeFiles(t, wc.Project(), map[string]string{"eval/" + generatedSuite: stale})
	replaceCopysGit(t, wc.Dir(), marker)
	assert.Equal(t, first, record(), "recording the regenerated tree reuses the previous commit")
	assert.Equal(t, first, runGit(t, repo, "rev-parse", branch))
	live, err := os.ReadFile(filepath.Join(wc.Project(), "eval", generatedSuite))
	require.NoError(t, err)
	assert.Equal(t, string(prepared), string(live), "the check writes the generated suite into the copy again")
	assert.Empty(t, ranHooks(t, markers))
}

// TestCheckWantsExactlyOneEvaluationSuite gives the copy's design two
// suites, then none, each with a Story that requires tests and with one that
// requires none: the Story table Check writes says the module must declare
// exactly one evaluation suite and how many it declares, never a build error
// about a missing package. Check reports a deleted acceptance package at build
// time and rejects a module path outside the system's evaluator layout.
func TestCheckWantsExactlyOneEvaluationSuite(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	repo, _ := newProject(t, fixtureProject(t))
	start := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	module := filepath.Join(wc.Project(), "eval")
	design := fixtureProject(t)["eval/design/design.go"]
	cases := []struct {
		name, design, count string
	}{
		{name: "two suites", design: design + `
var _ = Suite("second", func() {
	Description("A second suite.")
	Timeout("30s")
	Scenario("other", func() { Description("Other.") })
})
`, count: "declares 2"},
		{name: "no suite", design: design[:strings.Index(design, "var _ = Suite(")] + "\n// The evaluation DSL stays imported.\nvar _ = Suite\n",
			count: "declares 0"},
	}
	for _, tc := range cases {
		for storyName, stories := range map[string][]designeval.StorySummary{
			"a Story that requires tests": refundStories,
			"a Story that requires none":  nil,
		} {
			t.Run(tc.name+", "+storyName, func(t *testing.T) {
				writeFiles(t, module, map[string]string{"design/design.go": tc.design})
				v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, start, stories)
				require.NoError(t, err)
				require.Len(t, v.Findings, 1, "%+v", v.Findings)
				assert.Equal(t, FindingGeneration, v.Findings[0].Kind)
				assert.Contains(t, v.Findings[0].Message, "the test module must declare exactly one evaluation suite")
				assert.Contains(t, v.Findings[0].Message, tc.count)
				assert.Contains(t, v.Findings[0].Message, "keep exactly one Suite(...) in design/")
				assertNoAbsolutePath(t, v.Findings)
			})
		}
	}
	t.Run("a module without its acceptance package", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(filepath.Join(module, "acceptance")))
		writeFiles(t, module, map[string]string{"design/design.go": design})
		v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
		require.NoError(t, err)
		require.Len(t, v.Findings, 1, "%+v", v.Findings)
		assert.Equal(t, FindingBuild, v.Findings[0].Kind)
		assert.Contains(t, v.Findings[0].Message, "The suite command does not compile")
		assert.Contains(t, v.Findings[0].Message, "example.com/shop/eval/acceptance")
		assertNoAbsolutePath(t, v.Findings)
	})
	t.Run("a module outside the test layout", func(t *testing.T) {
		goMod := fixtureProject(t)["eval/go.mod"]
		writeFiles(t, module, map[string]string{
			"design/design.go":         design,
			"acceptance/acceptance.go": fixtureProject(t)["eval/acceptance/acceptance.go"],
			"go.mod":                   strings.Replace(goMod, "module example.com/shop/eval\n", "module example.com/shop/evaluation\n", 1),
		})
		v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
		require.NoError(t, err)
		require.Len(t, v.Findings, 1, "%+v", v.Findings)
		assert.Equal(t, FindingGeneration, v.Findings[0].Kind)
		assert.Contains(t, v.Findings[0].Message, "suite go.mod must declare module example.com/shop/eval")
		assertNoAbsolutePath(t, v.Findings)
	})
}

// TestCheckLimitsTheBuildAndTheListing verifies that a build or listing
// succeeding after its deadline still produces a finding. Check returns the
// listing deadline and missing-scenario findings, removes a timed-out
// attempt's files, and accepts a retry that reuses the completed compilation.
// TestWithinLimitIsInclusiveAtTheDeadline covers the exact clock boundary.
func TestCheckLimitsTheBuildAndTheListing(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	repo, _ := newProject(t, fixtureProject(t))
	start := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	writeFiles(t, filepath.Join(wc.Project(), "eval"), map[string]string{
		"acceptance/acceptance.go": fixtureAcceptance(quietInit, "RefundOverLimit", "StoreCreditWithinLimit"),
	})
	// expired is the limit of the step under test; the other step keeps the
	// Checker's own limit, so only the step under test can reach one.
	const expired = time.Millisecond
	declare := func(ids ...string) []byte {
		d := suite.Declaration{ID: "shop_acceptance", Environment: "scripted-model"}
		for _, id := range ids {
			d.Scenarios = append(d.Scenarios, suite.DeclaredScenario{ID: id, Tags: []string{}})
		}
		b, err := json.Marshal(d)
		require.NoError(t, err)
		return b
	}
	complete := declare("prices_tea", "refund_over_limit", "store_credit_within_limit")
	// waitForLimit returns once the step's limit ends its context. It fails
	// the test after ten seconds instead, so a step run without its deadline
	// cannot hold the package until its timeout.
	waitForLimit := func(t *testing.T, ctx context.Context) {
		t.Helper()
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Error("the step's limit did not end its context")
		}
	}
	buildStandIn := func(_ context.Context, spec candidate.BuildSpec, _ func(*exec.Cmd) error) error {
		return os.WriteFile(spec.Out, []byte("stand-in program"), 0o700)
	}
	listing := func(out []byte) func(context.Context, candidate.Artifact, candidate.Spec, int, func(*exec.Cmd) error) ([]byte, error) {
		return func(context.Context, candidate.Artifact, candidate.Spec, int, func(*exec.Cmd) error) ([]byte, error) {
			return out, nil
		}
	}
	t.Run("a build that succeeds after its limit", func(t *testing.T) {
		// The retry case below checks that Check returns this build finding.
		c := *testChecker
		c.workDir = t.TempDir()
		c.download = func(context.Context, string, string, func(*exec.Cmd) error) error { return nil }
		c.buildLimit = expired
		c.build = func(ctx context.Context, spec candidate.BuildSpec, run func(*exec.Cmd) error) error {
			waitForLimit(t, ctx)
			return buildStandIn(ctx, spec, run)
		}
		c.list = listing(complete)
		tmp := t.TempDir()
		t.Cleanup(func() { assert.NoError(t, candidate.RemoveStore(filepath.Join(tmp, "store"))) })
		var keep bool
		_, findings, err := c.listScenarios(
			t.Context(), WorkingCopy{}, "", tmp, filepath.Join(tmp, "src"), "eval", ".",
			designeval.ContractFilesClosure{}, &keep,
		)
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, FindingBuild, findings[0].Kind)
		assert.Contains(t, findings[0].Message, "did not finish building within 1ms")
	})
	cases := []struct {
		name      string
		setup     func(t *testing.T, c *Checker)
		wantKind  FindingKind
		wantWords string
	}{
		{
			name: "a listing that succeeds after its limit",
			setup: func(t *testing.T, c *Checker) {
				c.listLimit = expired
				c.list = func(
					ctx context.Context, _ candidate.Artifact, _ candidate.Spec, _ int, _ func(*exec.Cmd) error,
				) ([]byte, error) {
					waitForLimit(t, ctx)
					return complete, nil
				}
			},
			wantKind:  FindingListing,
			wantWords: "did not finish within 1ms",
		},
		{
			name: "a listing without a required scenario",
			setup: func(_ *testing.T, c *Checker) {
				c.list = listing(declare("prices_tea", "store_credit_within_limit"))
			},
			wantKind:  FindingMissingScenario,
			wantWords: `scenario "refund_over_limit"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := *testChecker
			c.build, c.list = buildStandIn, listing(complete)
			tc.setup(t, &c)
			v, err := c.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
			require.NoError(t, err)
			require.Len(t, v.Findings, 1, "%+v", v.Findings)
			assert.Equal(t, tc.wantKind, v.Findings[0].Kind)
			assert.Contains(t, v.Findings[0].Message, tc.wantWords)
		})
	}
	t.Run("completed build cache survives a timeout", func(t *testing.T) {
		c := *testChecker
		c.workDir = t.TempDir()
		c.buildCacheDir = t.TempDir()
		c.buildLimit = expired
		c.list = listing(complete)
		var home, attemptDir string
		c.build = func(ctx context.Context, spec candidate.BuildSpec, _ func(*exec.Cmd) error) error {
			home = spec.WorkDir
			attemptDir = filepath.Dir(spec.LogFile)
			require.Equal(t, c.buildCacheDir, spec.BuildCacheDir)
			cache := spec.BuildCacheDir
			if err := os.MkdirAll(cache, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(cache, "completed-entry"), []byte("completed"), 0o600); err != nil {
				return err
			}
			waitForLimit(t, ctx)
			return ctx.Err()
		}
		v, err := c.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
		require.NoError(t, err)
		require.Len(t, v.Findings, 1)
		assert.Equal(t, FindingBuild, v.Findings[0].Kind)
		assert.Equal(t, "The test program did not finish building within 1ms. "+
			"Report again: the retained build cache can reuse compilation that completed. "+
			"If it still does not finish, make the test module build faster, for example with fewer or smaller dependencies.",
			v.Findings[0].Message)
		assert.NoDirExists(t, attemptDir, "the timed-out attempt's private files are removed before the retry")
		// The next check runs under the Checker's own limits, reuses the
		// completed compilation, and is accepted through both steps.
		c.buildLimit = testChecker.buildLimit
		c.build = func(_ context.Context, spec candidate.BuildSpec, _ func(*exec.Cmd) error) error {
			assert.Equal(t, home, spec.WorkDir)
			content, err := os.ReadFile(filepath.Join(spec.BuildCacheDir, "completed-entry"))
			if err != nil {
				return err
			}
			assert.Equal(t, "completed", string(content))
			return os.WriteFile(spec.Out, []byte("stand-in program"), 0o700)
		}
		v, err = c.Check(t.Context(), wc, fixtureSuite, branch, start, refundStories)
		require.NoError(t, err)
		assert.True(t, v.Accepted(), "%+v", v.Findings)
	})
}

// TestListScenariosReportsFailedProcess runs a suite command that writes
// 64 MiB of standard error before exiting unsuccessfully. The finding gives
// its exit status and the end of the log while the runner and finding reader
// stay within the allocation budget.
func TestListScenariosReportsFailedProcess(t *testing.T) {
	const (
		chunkBytes  = 64 << 10
		stderrBytes = 64 << 20
		firstLine   = "no declaration today"
		lastLine    = "end of the error stream"
	)
	tmp := t.TempDir()
	c := *testChecker
	c.workDir = t.TempDir()
	c.download = func(context.Context, string, string, func(*exec.Cmd) error) error {
		return nil
	}
	c.build = func(_ context.Context, spec candidate.BuildSpec, _ func(*exec.Cmd) error) error {
		program := fmt.Sprintf(`#!/bin/sh
if [ "$#" -ne 1 ] || [ "$1" != "--describe" ]; then
    exit 4
fi
printf '%%s\n' '%s' >&2 || exit 4
chunk='%s'
i=0
while [ "$i" -lt %d ]; do
    printf '%%s' "$chunk" >&2 || exit 4
    i=$((i+1))
done
printf '\n%%s\n' '%s' >&2 || exit 4
exit 3
`, firstLine, strings.Repeat("x", chunkBytes), stderrBytes/chunkBytes, lastLine)
		return os.WriteFile(spec.Out, []byte(program), 0o700)
	}
	t.Cleanup(func() {
		require.NoError(t, candidate.RemoveStore(filepath.Join(tmp, "store")))
	})
	var keep bool
	// The allocation counters cover this process. Keep this test serial so
	// allocations from other checks cannot affect the reading.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	scenarios, findings, err := c.listScenarios(
		t.Context(), WorkingCopy{}, "", tmp, filepath.Join(tmp, "src"), "eval", ".",
		designeval.ContractFilesClosure{}, &keep,
	)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	assert.False(t, keep)
	assert.Empty(t, scenarios)
	require.Len(t, findings, 1)
	assert.Equal(t, FindingListing, findings[0].Kind)
	assert.Contains(t, findings[0].Message, "exited with status 3")
	assert.Contains(t, findings[0].Message, "earlier output left out")
	assert.Contains(t, findings[0].Message, lastLine)
	assert.NotContains(t, findings[0].Message, firstLine)
	assert.LessOrEqual(t, len(findings[0].Message), maxFindingBytes)
	assertNoAbsolutePath(t, findings)
	log, err := os.Stat(filepath.Join(tmp, "describe.log"))
	require.NoError(t, err)
	assert.Equal(t, int64(stderrBytes+len(firstLine)+len(lastLine)+3), log.Size())
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(32<<20),
		"bytes allocated to run the listing and read its log tail")
}

// generatedSuite is the fixture's generated suite file, relative to its
// module.
const generatedSuite = "gen/evals/shop_acceptance/suite.go"

// skipInShortMode skips a test that compiles and runs code in short mode.
func skipInShortMode(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
}

// fixtureProject prepares one Studio system and its adjacent evaluator. Tests
// get private copies of the resulting tree and share the base's design digests.
func fixtureProject(t *testing.T) map[string]string {
	t.Helper()
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.files == nil {
		const module = "example.com/shop"
		const api = `package design
import (
 _ "example.com/shop/diagram/model"
 . "goa.design/goa/v3/dsl"
)
var _ = API("shop", func() { Description("Shop fixture.") })
`
		const service = `package design
import . "goa.design/goa/v3/dsl"
var ServiceDef = Service("shop", func() {
 Description("Shop service.")
 Method("ping", func() {
  Result(String)
  HTTP(func() { GET("/ping"); Response(StatusOK) })
 })
})
`
		const diagram = `package model
import (
 shop "example.com/shop/services/shop/design"
 . "goa.design/model/dsl"
)
var _ = Design("Shop", "Shop fixture.", func() {
 SoftwareSystem("Shop", "System under test.", func() {
  Key("shop_system")
  Container(shop.ServiceDef, "Shop service.", func() { Key("shop") })
 })
})
`
		authored := map[string]string{
			"design/design.go": api, "services/shop/design/design.go": service, "diagram/model/model.go": diagram,
		}
		const fixturePath = "testdata/studio-writer"
		manifests := testmodule.FixtureManifests(t, fixturePath)
		parent := maps.Clone(authored)
		maps.Copy(parent, manifests)
		parent["docs/design/index.md"] = "# Shop\n"
		parent["docs/design/shop.md"] = "# Shop service\n\n@service:shop answers health checks.\n"
		for name, content := range parent {
			if strings.HasPrefix(name, "docs/design/") {
				authored[name] = content
			}
		}
		system, err := testEvaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: authored, Manifests: manifests})
		require.NoError(t, err)
		require.Empty(t, system.Diagnostics)
		fixtureSuite.DesignDeps = system.DesignDeps
		delete(authored, "docs/design/index.md")
		delete(authored, "docs/design/shop.md")
		closure := designeval.ContractFilesClosure{Files: authored, Manifests: manifests, DesignDeps: system.DesignDeps}

		snapshot := testmodule.FixtureManifests(t, filepath.Join(fixturePath, "eval"))
		snapshot["design/design.go"] = strings.Replace(fixtureDesign, "import (", "import (\n\t_ \""+module+"/design\"", 1)
		snapshot["acceptance/acceptance.go"] = fixtureAcceptance(quietInit)
		generated, err := testEvaluator.GenerateSuite(t.Context(), closure, snapshot)
		require.NoError(t, err)
		require.Contains(t, generated, "gen/cmd/shop-evals/main.go")
		for name, content := range generated {
			snapshot[name] = string(content)
		}
		files := maps.Clone(parent)
		files["README.md"] = "shop\n"
		for name, content := range snapshot {
			files["eval/"+name] = content
		}
		fixture.files = files
	}
	return maps.Clone(fixture.files)
}

// fixtureAcceptance gives the generated program its hooks. Its init function
// runs whenever the program starts, including when it lists the scenarios.
func fixtureAcceptance(initBody string, methods ...string) string {
	var b strings.Builder
	b.WriteString(`// Package acceptance holds the fixture's scenario hooks.
package acceptance

import (
	"context"
	"fmt"
	"os"

	gentopology "example.com/shop/eval/gen/topology"
	"goa.design/goa-ai/eval"
)

// Hooks implements the generated shop_acceptance hooks.
type Hooks struct{}

// New returns the fixture's evaluator hooks.
func New(*gentopology.Harness) *Hooks { return &Hooks{} }

// init runs whenever the program starts.
func init() {
`)
	b.WriteString(initBody)
	b.WriteString("}\n")
	for _, m := range append([]string{"PricesTea"}, methods...) {
		fmt.Fprintf(&b, "\n// %s passes.\nfunc (h *Hooks) %s(context.Context) (eval.Result, error) {\n\treturn eval.Result{}, nil\n}\n", m, m)
	}
	return b.String()
}

// quietInit is an init body that prints noise on standard error, including a
// declaration-shaped JSON object.
var quietInit = fmt.Sprintf("\tfmt.Fprintln(os.Stderr, %q)\n", `{"id":"noise","environment":"stderr","scenarios":[]}`)

// childInit is quietInit followed by a child process: the init starts
// /bin/sleep 300 and appends its process ID to pidFile. The child shares the
// program's standard output when shareStdout is set and has no output
// otherwise.
func childInit(pidFile string, shareStdout bool) string {
	files := "nil"
	if shareStdout {
		files = "[]*os.File{nil, os.Stdout}"
	}
	return quietInit + fmt.Sprintf(`	child, err := os.StartProcess("/bin/sleep", []string{"sleep", "300"}, &os.ProcAttr{Files: %s})
	if err != nil {
		panic(err)
	}
	pids, err := os.OpenFile(%q, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(pids, child.Pid)
	if err := pids.Close(); err != nil {
		panic(err)
	}
`, files, pidFile)
}

// readPIDs returns the process IDs childInit appended to pidFile, none when no
// listing ran it.
func readPIDs(t *testing.T, pidFile string) []int {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var pids []int
	for _, field := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(field)
		require.NoError(t, err)
		pids = append(pids, pid)
	}
	return pids
}

// hollowMain is a hand-written program that prints the required scenario
// names as a declaration without building the generated tests.
const hollowMain = `// Command shop-evals only prints the required names.
package main

import "fmt"

func main() {
	fmt.Println(` + "`" + `{"id":"shop_acceptance","environment":"scripted-model","scenarios":[{"id":"prices_tea","tags":[]},{"id":"refund_over_limit","tags":[]},{"id":"store_credit_within_limit","tags":[]}]}` + "`" + `)
}
`

// assertNoAbsolutePath fails the test when a finding quotes an absolute path.
func assertNoAbsolutePath(t *testing.T, findings []Finding) {
	t.Helper()
	for _, f := range findings {
		assert.NotRegexp(t, absolutePath, f.Message, "a finding quotes an absolute path")
	}
}

// projectFiles returns every file of the project folder except git's and the
// working copy's (whether a folder or a link in its place), with its content.
func projectFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" || d.Name() == Folder {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		files[rel] = string(b)
		return err
	}))
	return files
}

// TestRunInGroupStopsTheChildrenOfACommand runs a shell that starts a
// background sleep and exits through runInGroup: the sleep no longer exists
// afterwards, and the group is not reported stuck.
func TestRunInGroupStopsTheChildrenOfACommand(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	var stuck bool
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `/bin/sleep 300 & echo $! > "$1"`, "sh", pidFile)
	require.NoError(t, runInGroup(&stuck, syscall.SIGKILL)(cmd))
	assert.False(t, stuck)
	pids := readPIDs(t, pidFile)
	require.Len(t, pids, 1)
	assert.ErrorIs(t, syscall.Kill(pids[0], 0), syscall.ESRCH, "the command's child was stopped with its group")
}

// TestCheckFindsAListingThatLeavesAProcessHoldingItsOutput gives the copy an
// init that starts a child sharing the program's standard output: the listing
// exits, the child keeps the output open, and the verdict is the author's
// listing finding; the child no longer runs afterwards.
func TestCheckFindsAListingThatLeavesAProcessHoldingItsOutput(t *testing.T) {
	t.Parallel()
	skipInShortMode(t)
	repo, _ := newProject(t, fixtureProject(t))
	base := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, base)
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(wc.Project(), "eval", filepath.FromSlash(designeval.StoryTestsPath)))
	pidFile := filepath.Join(t.TempDir(), "children")
	writeFiles(t, filepath.Join(wc.Project(), "eval"), map[string]string{
		"acceptance/acceptance.go": fixtureAcceptance(childInit(pidFile, true), "RefundOverLimit", "StoreCreditWithinLimit"),
	})
	v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, base, refundStories)
	require.NoError(t, err)
	require.Len(t, v.Findings, 1, "%+v", v.Findings)
	assert.Equal(t, FindingListing, v.Findings[0].Kind)
	assert.Contains(t, v.Findings[0].Message, "left a process holding its standard output")
	pids := readPIDs(t, pidFile)
	require.NotEmpty(t, pids)
	for _, pid := range pids {
		assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "the listing's child %d was stopped with its group", pid)
	}
}
