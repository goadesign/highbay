package testwriter

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

// leftoverStage is the name of a staging folder a publication that died left
// in a test module.
const leftoverStage = ".highbay-gen-earlier"

// TestPublishClearsWhatAnInterruptedPublishLeft publishes into a module that
// holds an entry with a staging folder's name. A staging folder left by a
// publication that died is removed and the publication succeeds. A regular
// file with that name is the author's: it stays as it is and fails nothing.
func TestPublishClearsWhatAnInterruptedPublishLeft(t *testing.T) {
	cases := []struct {
		name string
		// before lays out the module's files before publishing.
		before map[string]string
		// emptyFolders are created empty beside them.
		emptyFolders []string
		// want is every file of the module afterwards.
		want map[string]string
	}{
		{
			name: "a staging folder left before the exchange",
			before: map[string]string{
				"gen/evals/suite.go": "old\n", leftoverStage + "/gen/evals/suite.go": "half written\n",
			},
			want: map[string]string{"gen/evals/suite.go": "new\n"},
		},
		{
			name:         "a staging folder left before its gen was created, and no gen yet",
			emptyFolders: []string{leftoverStage},
			want:         map[string]string{"gen/evals/suite.go": "new\n"},
		},
		{
			name:   "a regular file with a staging folder's name",
			before: map[string]string{"gen/evals/suite.go": "old\n", leftoverStage: "the author's\n"},
			want:   map[string]string{"gen/evals/suite.go": "new\n", leftoverStage: "the author's\n"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.before)
			for _, folder := range tc.emptyFolders {
				require.NoError(t, os.Mkdir(filepath.Join(dir, folder), 0o750))
			}
			root, err := os.OpenRoot(dir)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, root.Close()) })

			require.NoError(t, publish(t.Context(), root, map[string][]byte{"gen/evals/suite.go": []byte("new\n")}, genpublish.Publish))
			got := projectFiles(t, dir)
			require.Contains(t, got, genpublish.OutputsPath)
			delete(got, genpublish.OutputsPath)
			assert.Equal(t, tc.want, got)
			if _, ok := tc.want[leftoverStage]; !ok {
				assert.NoDirExists(t, filepath.Join(dir, leftoverStage))
			}
		})
	}
}

// TestPublishRecordsWarningsWithoutFailing keeps the author's unrelated
// staging-name folder and records its warning after publishing gen.
func TestPublishRecordsWarningsWithoutFailing(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"gen/evals/suite.go": "old\n", "AGENTS_QUICKSTART.md/keep.txt": "a folder\n",
		leftoverStage + "/notes.txt": "the author's\n",
	})
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })

	ctx, span := provider.Tracer("test").Start(t.Context(), "publish")
	err = publish(ctx, root, map[string][]byte{
		"gen/evals/suite.go": []byte("new\n"),
	}, genpublish.Publish)
	span.End()
	require.NoError(t, err)
	got := projectFiles(t, dir)
	require.Contains(t, got, genpublish.OutputsPath)
	delete(got, genpublish.OutputsPath)
	assert.Equal(t, map[string]string{
		"gen/evals/suite.go": "new\n", "AGENTS_QUICKSTART.md/keep.txt": "a folder\n",
		leftoverStage + "/notes.txt": "the author's\n",
	}, got)
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	require.Len(t, spans[0].Events, 1)
	assert.Equal(t, "the generated folder was written with warnings", spans[0].Events[0].Name)
	require.Len(t, spans[0].Events[0].Attributes, 1)
	warnings := spans[0].Events[0].Attributes[0].Value.AsStringSlice()
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], leftoverStage)
}

// TestALeftoverStagingFolderFailsNeitherPrepareNorCheck leaves a staging
// folder in the copy's test module, as a server that died while writing the
// required tests does. Prepare removes it and succeeds. Left there again, as
// by a death during a report's preparation, it does not stop Check, which
// accepts the complete copy, and the tree it accepts does not hold it.
func TestALeftoverStagingFolderFailsNeitherPrepareNorCheck(t *testing.T) {
	skipInShortMode(t)
	repo, _ := newProject(t, fixtureProject(t))
	base := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	module := filepath.Join(wc.Project(), "eval")
	stage := map[string]string{leftoverStage + "/gen/evals/shop_acceptance/suite.go": "package half\n"}
	const labels = "gen/orders/assets/labels"
	claimProjectFile := func() {
		t.Helper()
		root, err := os.OpenRoot(module)
		require.NoError(t, err)
		_, err = genpublish.Publish(t.Context(), root, map[string][]byte{labels: []byte("project data")})
		require.NoError(t, root.Close())
		require.NoError(t, err)
	}
	claimProjectFile()
	writeFiles(t, module, stage)

	_, err = testChecker.Prepare(t.Context(), wc, fixtureSuite, branch, base, refundStories)
	require.NoError(t, err, "a staging folder left by an interrupted publication does not fail the preparation")
	assert.NoDirExists(t, filepath.Join(module, leftoverStage), "the preparation removed it")
	require.FileExists(t, filepath.Join(module, labels), "the Build did not generate this file")
	suiteGo, err := os.ReadFile(filepath.Join(module, generatedSuite))
	require.NoError(t, err)
	assert.Contains(t, string(suiteGo), "RefundOverLimit(context.Context) (eval.Result, error)")

	claimProjectFile()
	writeFiles(t, module, stage)
	writeFiles(t, module, map[string]string{
		"acceptance/acceptance.go": fixtureAcceptance(quietInit, "RefundOverLimit", "StoreCreditWithinLimit"),
	})
	c := *testChecker
	c.build = func(_ context.Context, spec candidate.BuildSpec, _ func(*exec.Cmd) error) error {
		return os.WriteFile(spec.Out, []byte("stand-in program"), 0o700)
	}
	c.list = func(context.Context, candidate.Artifact, candidate.Spec, int, func(*exec.Cmd) error) ([]byte, error) {
		d := suite.Declaration{ID: "shop_acceptance", Environment: "scripted-model"}
		for _, id := range []string{"prices_tea", "refund_over_limit", "store_credit_within_limit"} {
			d.Scenarios = append(d.Scenarios, suite.DeclaredScenario{ID: id, Tags: []string{}})
		}
		return json.Marshal(d)
	}
	v, err := c.Check(t.Context(), wc, fixtureSuite, branch, base, refundStories)
	require.NoError(t, err, "a staging folder in the copy does not stop the check")
	require.True(t, v.Accepted(), "%+v", v.Findings)
	assert.Equal(t, "project data", runGit(t, repo, "show", v.tree+":eval/"+labels))
	assert.NotContains(t, runGit(t, repo, "ls-tree", "-r", "--name-only", v.tree), leftoverStage,
		"the accepted tree holds the generated folder, not the staging folder")
}

// TestALinkWithAStagingFoldersNameIsTheAuthorsFinding plants a symbolic link
// with a staging folder's name in the copy's test module, pointing at a
// folder outside the copy that holds a gen. Prepare never follows it: the
// folder is byte-identical afterwards, and the link is reported as any other
// link in the module is, as the author's finding naming it.
func TestALinkWithAStagingFoldersNameIsTheAuthorsFinding(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"go.mod":                "module example.com/shop\n\ngo 1.24\n",
		"eval/go.mod":           "module example.com/shop/eval\n\ngo 1.24\n",
		"eval/design/design.go": "package design\n",
	}
	repo, _ := newProject(t, files)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, TestsRole.Branch(1), "HEAD")
	require.NoError(t, err)
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"gen/theirs.go": "theirs\n", "keep.txt": "keep\n"})
	link := filepath.Join(wc.Project(), "eval", leftoverStage)
	require.NoError(t, os.Symlink(outside, link))

	_, err = testChecker.Prepare(t.Context(), wc, Suite{Module: "eval", Command: "./cmd/shop-evals"}, TestsRole.Branch(1), "HEAD", nil)
	var author *AuthorError
	require.ErrorAs(t, err, &author, "a link the author placed is the author's to fix")
	assert.Equal(t, FindingGeneration, author.Finding.Kind)
	assert.Contains(t, author.Finding.Message, "eval/"+leftoverStage+" is a symbolic link")
	assert.Equal(t, map[string]string{"gen/theirs.go": "theirs\n", "keep.txt": "keep\n"}, projectFiles(t, outside))
	target, err := os.Readlink(link)
	require.NoError(t, err, "the link stays")
	assert.Equal(t, outside, target)

	t.Run("a stopped snapshot read cannot blame the author", func(t *testing.T) {
		readCtx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := testChecker.generate(
			readCtx, wc, "HEAD", wc.Project(), ".", "eval", Suite{Module: "eval", Command: "./cmd/shop-evals"},
			designeval.ContractFilesClosure{}, nil,
		)
		assert.ErrorIs(t, err, ErrGeneration)
		assert.ErrorIs(t, err, context.Canceled)
		assert.NotErrorAs(t, err, new(*AuthorError))
	})
}
