// This file tests Studio suite preparation and checking in testwriter:
// GenerateSuite execution against the stripped base ContractFilesClosure,
// go.work refusal, and compile-time isolation preventing eval/acceptance from
// importing services/<svc> implementation packages.
package testwriter

import (
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestReadBaseContractClosureStreamsLargeModule verifies that suite preparation
// can find a contract after a large unrelated subtree and still omit files
// that precede their nested module's manifest in Git's order.
func TestReadBaseContractClosureStreamsLargeModule(t *testing.T) {
	t.Parallel()
	const prefix = "modules/suite-parent"
	const manifest = "module example.com/suite-parent\n"
	const contract = "package design\n"
	const entry = "package public\n\nimport . \"goa.design/goa/v3/dsl\"\n\nvar _ = API(\"orders\", func() {})\n"
	repo, _ := newProject(t, map[string]string{
		prefix + "/go.mod":                         manifest,
		prefix + "/services/last/design.go":        contract,
		prefix + "/services/last/design/design.go": contract,
		prefix + "/design/nested/first.go":         "package nested\n",
		prefix + "/design/nested/go.mod":           "module example.com/nested\n",
		prefix + "/api/public/contract.go":         entry,
		prefix + "/api/app/service.go":             "package app\n",
	})
	initial := runGit(t, repo, "rev-parse", "HEAD")
	oid := runGit(t, repo, "rev-parse", initial+":"+prefix+"/go.mod")
	var padding strings.Builder
	fileName := strings.Repeat("x", 180)
	for i := range 5000 {
		fmt.Fprintf(&padding, "100644 %s\t%s/a-padding/%04d-%s\n", oid, prefix, i, fileName)
	}
	require.Greater(t, padding.Len(), maxGitStdout)
	runGitStdin(t, repo, padding.String(), "update-index", "--index-info")
	tree := runGit(t, repo, "write-tree")
	base := runGit(t, repo, "commit-tree", "--no-gpg-sign", tree, "-p", initial, "-m", "Add unrelated committed paths")
	copyDir := filepath.Join(t.TempDir(), "tests")
	runGit(t, repo, "worktree", "add", "--detach", "--no-checkout", copyDir, base)
	gitDir := runGit(t, copyDir, "rev-parse", "--absolute-git-dir")

	closure, err := readBaseContractClosure(t.Context(), WorkingCopy{dir: copyDir, gitDir: gitDir},
		base, prefix, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"go.mod": manifest}, closure.Manifests)
	assert.Equal(t, "api/public", closure.EntryDir)
	assert.Equal(t, map[string]string{
		"api/public/contract.go": entry, "services/last/design/design.go": contract,
	}, closure.Files)
}

// TestReadBaseContractClosurePreservesGitDirectory keeps the Tester's base
// manifests and design files in the same module its working copy names.
func TestReadBaseContractClosurePreservesGitDirectory(t *testing.T) {
	t.Parallel()
	const selected = "svc\\v2"
	const design = "design/design.go"
	repo, _ := newProject(t, map[string]string{
		selected + "/go.mod":    "module example.com/selected\n",
		selected + "/" + design: "package selected\n",
		"svc/v2/go.mod":         "module example.com/sibling\n",
		"svc/v2/" + design:      "package sibling\n",
	})
	base := runGit(t, repo, "rev-parse", "HEAD")
	gitDir := runGit(t, repo, "rev-parse", "--absolute-git-dir")
	closure, err := readBaseContractClosure(t.Context(), WorkingCopy{dir: repo, gitDir: gitDir},
		base, selected, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"go.mod": "module example.com/selected\n"}, closure.Manifests)
	assert.Equal(t, map[string]string{design: "package selected\n"}, closure.Files)
}

// TestStudioSuitePrepareAndCheckEnforcesIsolation verifies that when
// The suite uses the agreed system base:
//   - Prepare generates eval/ via GenerateSuite against the base commit's
//     ContractFilesClosure;
//   - Check accepts a compliant acceptance package using generated contracts;
//   - Check rejects eval/acceptance importing a services/<svc> implementation
//     package via the stripped compile root; and
//   - Check refuses committed or untracked go.work files in the copy.
func TestStudioSuitePrepareAndCheckEnforcesIsolation(t *testing.T) {
	skipInShortMode(t)
	localHighbayVer, highbaySum := configureLocalHighbayProxy(t)
	// The Goa API lives outside design/, as highbay gen allows. Prepare must
	// select it from the pinned copy's commit, as the evaluation below does.
	const entryDir = "api/public"

	// The root module's manifests are the committed studio-build-design
	// fixture, renamed to example.com/studiotw below; the synthetic local
	// Highbay version is pinned only in the eval module so the suite cannot
	// advance its dependencies.
	rootFiles := map[string]string{
		entryDir + "/design.go": `package public

import (
	_ "example.com/studiotw/design/stories"
	_ "example.com/studiotw/diagram/model"
	_ "example.com/studiotw/services/alpha/design"
	. "goa.design/goa/v3/dsl"
)

var _ = API("studiotw", func() {})
`,
		"services/alpha/design/design.go": `package design

import . "goa.design/goa/v3/dsl"

var ServiceDef = Service("alpha", func() {
	Description("Alpha service.")
	Method("ping", func() {
		Payload(String)
		Result(String)
		HTTP(func() {
			POST("/alpha/ping")
			Response(StatusOK)
		})
	})
})
`,
		"diagram/model/model.go": `package model

import (
	alphadesign "example.com/studiotw/services/alpha/design"
	. "goa.design/model/dsl"
)

var _ = Design("StudioTW", "Studio testwriter fixture.", func() {
	sys := SoftwareSystem("StudioTW", "Studio testwriter system.", func() {
		Key("studiotw")
		Container(alphadesign.ServiceDef, "Alpha service.", func() {
			Key("alpha")
		})
	})
	Person("Caller", "External caller.", func() {
		Key("caller")
		Uses("StudioTW/Alpha service.", "Calls ping", "HTTP", func() {
			Key("call_ping_edge")
			Transport("http")
			Calls("ping")
		})
	})
	Views(func() {
		ContainerView(sys, "containers", "Containers.", func() {
			AddAll()
		})
	})
})
`,
		"design/stories/stories.go": `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Ping", func() {
	Actor("caller", "Caller", func() {
		Description("External caller.")
	})
	Area("area_alpha", "Alpha area", func() {
		InContainer("alpha")
	})
	Flow("ping-ok", "Ping succeeds.", func() {
		Trigger("call_ping", "caller", "Caller calls alpha ping", func() {
			InArea("area_alpha")
			Calls("alpha", "ping")
		})
		Happens("ping_done", "Ping returns pong", func() {
			After("call_ping")
			InArea("area_alpha")
			AsOutcome()
		})
	})
})
`,
		"docs/design/index.md": "# StudioTW\n\n@service:alpha handles @method:alpha.ping.\n",
		"docs/design/alpha.md": "# Alpha\n\n@service:alpha implements @method:alpha.ping.\n",
	}
	manifests := testmodule.FixtureManifests(t, "../testmodule/testdata/studio-build-design")
	manifests = testmodule.Replace(t, manifests, "go.mod", "module example.com/studiobuild\n", "module example.com/studiotw\n")

	authored := make(map[string]string)
	for rel, content := range rootFiles {
		if designeval.IsAuthoredDesignPath(rel) || designeval.IsGoaEntrySourcePath(rel, entryDir) {
			authored[rel] = content
		}
	}
	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: authored, Manifests: manifests, EntryDir: entryDir,
	})
	require.NoError(t, err)
	require.NotEmpty(t, sysEval.DesignDeps)

	// Goa's generated code does not depend on where the API package lives,
	// so the committed gen/ comes from the same design at design/.
	genInput := make(map[string]string, len(rootFiles))
	for rel, content := range rootFiles {
		switch {
		case rel == entryDir+"/design.go":
			genInput["design/design.go"] = strings.Replace(content, "package public", "package design", 1)
		case strings.HasSuffix(rel, ".go"):
			genInput[rel] = content
		}
	}
	genInput["go.mod"] = manifests["go.mod"]
	genInput["go.sum"] = manifests["go.sum"]
	generatedRoot, err := testEvaluator.Generate(t.Context(), designeval.ModuleSnapshot{Files: genInput})
	require.NoError(t, err)

	evalGoMod := "module example.com/studiotw/eval\n\ngo 1.24\n\nrequire (\n" +
		"\texample.com/studiotw v0.0.0\n" +
		"\tgithub.com/goadesign/highbay " + localHighbayVer + "\n" +
		"\tgithub.com/kr/text " + testmodule.KRTextVersion + "\n" +
		"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
		"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
		")\n\nreplace example.com/studiotw => ..\n"
	evalDesign := `package design

import (
	_ "example.com/studiotw/api/public"
	. "goa.design/goa-ai/eval/dsl"
	. "goa.design/goa/v3/dsl"
)

var _ = Suite("studiotw_acceptance", func() {
	Description("StudioTW acceptance suite.")
	Timeout("30s")
})
`
	fixtureTree := maps.Clone(genInput)
	delete(fixtureTree, "design/design.go")
	fixtureTree[entryDir+"/design.go"] = rootFiles[entryDir+"/design.go"]
	for rel, b := range generatedRoot {
		fixtureTree[rel] = string(b)
	}
	fixtureTree["services/alpha/secretimpl/secret.go"] = "package secretimpl\n\nconst Secret = \"hidden\"\n"
	fixtureTree["eval/go.mod"] = evalGoMod
	fixtureTree["eval/design/design.go"] = evalDesign
	fixtureTree["eval/acceptance/hooks.go"] = `package acceptance

import (
	"context"

	"goa.design/goa-ai/eval"
)

type Hooks struct{}

func New(_ any) *Hooks { return &Hooks{} }

func (*Hooks) PingOK(context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}
`

	stageDir := t.TempDir()
	fixtureTree["eval/go.sum"] += highbaySum
	for rel, content := range fixtureTree {
		full := filepath.Join(stageDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	evalDir := filepath.Join(stageDir, "eval")
	resolveStudioFixturePackages(t, evalDir)
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, rErr := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, rErr)
		fixtureTree["eval/"+name] = string(raw)
	}

	closure := designeval.ContractFilesClosure{
		Files:      map[string]string{},
		Manifests:  manifests,
		DesignDeps: maps.Clone(sysEval.DesignDeps),
		EntryDir:   entryDir,
	}
	for rel, content := range fixtureTree {
		if designeval.IsContractClosurePath(rel, entryDir) {
			closure.Files[rel] = content
		}
	}
	stories := sysEval.Stories
	table, _, err := designeval.StoryTests(os.DirFS(evalDir), stories)
	require.NoError(t, err)
	evalSnap := map[string]string{
		"go.mod":                  fixtureTree["eval/go.mod"],
		"go.sum":                  fixtureTree["eval/go.sum"],
		"design/design.go":        evalDesign,
		designeval.StoryTestsPath: string(table),
		"acceptance/hooks.go":     fixtureTree["eval/acceptance/hooks.go"],
	}
	suiteGen, err := testEvaluator.GenerateSuite(t.Context(), closure, evalSnap)
	require.NoError(t, err)
	for rel, b := range suiteGen {
		fixtureTree["eval/"+rel] = string(b)
	}
	fixtureTree["eval/"+designeval.StoryTestsPath] = string(table)
	fixtureTree["eval/acceptance/hooks.go"] = `package acceptance

import (
	"context"

	gentopology "example.com/studiotw/eval/gen/topology"
	"goa.design/goa-ai/eval"
)

type Hooks struct{}

func New(_ *gentopology.Harness) *Hooks { return &Hooks{} }

func (*Hooks) PingOK(context.Context) (eval.Result, error) {
	return eval.Result{}, nil
}
`
	fixtureTree["eval/go.sum"] += highbaySum
	for rel, content := range fixtureTree {
		full := filepath.Join(stageDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	resolveStudioFixturePackages(t, evalDir)
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, rErr := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, rErr)
		fixtureTree["eval/"+name] = string(raw)
	}

	// The project starts a second build with the published evaluator from a
	// previous generation already committed, including the owned Story table.
	fixtureTree["eval/gen/highbay_manifest.json"] = `{"design/story_tests.go":""}`
	repo, _ := newProject(t, fixtureTree)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, TestsRole.Branch(1), "HEAD")
	require.NoError(t, err)

	studioSuite := Suite{
		Module:     "eval",
		Command:    "./gen/cmd/studiotw-evals",
		DesignDeps: maps.Clone(sysEval.DesignDeps),
	}

	// 1. Prepare succeeds via GenerateSuite against baseCommit's ContractFilesClosure.
	required, err := testChecker.Prepare(t.Context(), wc, studioSuite, TestsRole.Branch(1), "HEAD", stories)
	require.NoError(t, err)
	require.Len(t, required, 1)
	assert.Equal(t, "PingOK", required[0].Hook)
	publishedTable, err := os.ReadFile(filepath.Join(wc.Project(), "eval", designeval.StoryTestsPath))
	require.NoError(t, err, "preparing a new assignment keeps the published Story table")
	assert.Equal(t, string(table), string(publishedTable))

	// 2. Clean acceptance package passes Check.
	res, err := testChecker.Check(t.Context(), wc, studioSuite, TestsRole.Branch(1), "HEAD", stories)
	require.NoError(t, err)
	assert.True(t, res.Accepted(), "compliant Studio acceptance package should be accepted; findings: %+v", res.Findings)

	// 3. Acceptance importing services/alpha/secretimpl MUST fail via stripped compile root.
	hooksPath := filepath.Join(wc.Project(), "eval", "acceptance", "hooks.go")
	origHooks, err := os.ReadFile(hooksPath)
	require.NoError(t, err)
	badHooks := strings.Replace(string(origHooks), "\"context\"", "\"context\"\n\t_ \"example.com/studiotw/services/alpha/secretimpl\"", 1)
	require.NoError(t, os.WriteFile(hooksPath, []byte(badHooks), 0o600))
	badRes, err := testChecker.Check(t.Context(), wc, studioSuite, TestsRole.Branch(1), "HEAD", stories)
	require.NoError(t, err)
	assert.False(t, badRes.Accepted(), "importing services/ implementation must be rejected by stripped compile root")
	require.NotEmpty(t, badRes.Findings)
	assert.Equal(t, FindingBuild, badRes.Findings[0].Kind)

	// 4. Restored hooks + added eval/go.work MUST be rejected cleanly.
	require.NoError(t, os.WriteFile(hooksPath, origHooks, 0o600))
	goWorkPath := filepath.Join(wc.Project(), "eval", "go.work")
	require.NoError(t, os.WriteFile(goWorkPath, []byte("go 1.24\n\nuse .\n"), 0o600))
	workRes, err := testChecker.Check(t.Context(), wc, studioSuite, TestsRole.Branch(1), "HEAD", stories)
	require.NoError(t, err)
	assert.False(t, workRes.Accepted(), "go.work inside Studio test copy must be rejected")
	require.NotEmpty(t, workRes.Findings)
	assert.Contains(t, workRes.Findings[0].Message, "go.work")
}

// configureLocalHighbayProxy publishes the local Highbay working tree as a
// temporary file:// GOPROXY module backed by the host's existing module cache
// and configured GOPROXY, returning the exact go.sum lines for the synthetic
// module version so Studio eval/ fixtures compile against current verify/suite
// without local replace directives or disabling GOSUMDB/GONOSUMDB checksum
// verification. The host cache is shared, never copied: fixture commands keep
// the ambient GOMODCACHE, whose extracted trees need no writes, and cleanup
// removes only the synthetic module version this test downloaded into it. The
// synthetic version is unique per call (testmodule.UniqueSyntheticVersion)
// and versions older than a day are swept at startup, so concurrent runs from
// different working trees never read each other's module from the shared
// cache and a killed run leaves no residue. It returns that version and the
// exact go.sum lines.
func configureLocalHighbayProxy(t *testing.T) (string, string) {
	t.Helper()
	repoRoot, err := filepath.Abs("../..")
	require.NoError(t, err)
	return configureLocalHighbayProxyFrom(t, repoRoot)
}

// configureLocalHighbayProxyFrom publishes the tree at repoRoot as a unique
// synthetic Highbay version (see testmodule.UniqueSyntheticVersion, so
// concurrent runs from different working trees never share a cache entry).
func configureLocalHighbayProxyFrom(t *testing.T, repoRoot string) (string, string) {
	t.Helper()
	goEnvVal := func(name string) string {
		cmd := exec.CommandContext(t.Context(), "go", "env", name)
		out, err := cmd.Output()
		require.NoError(t, err)
		return strings.TrimSpace(string(out))
	}
	origCache := goEnvVal("GOMODCACHE")
	require.NotEmpty(t, origCache)
	origProxy := goEnvVal("GOPROXY")
	ver, err := testmodule.UniqueSyntheticVersion("v0.99.0-test-tw")
	require.NoError(t, err)
	if err := testmodule.SweepStaleSyntheticVersions(origCache, "v0.99.0-test-tw", 24*time.Hour); err != nil {
		t.Logf("sweep stale synthetic module versions: %v", err)
	}
	releaseVersion, err := testmodule.LockSyntheticVersion(origCache, ver)
	require.NoError(t, err)
	// Register cleanup now, before any later setup step can stop the test:
	// a failed setup must not leave a locked synthetic version behind.
	t.Cleanup(func() {
		removeErr := testmodule.RemoveSyntheticVersion(origCache, ver)
		if removeErr != nil {
			t.Logf("remove synthetic module version: %v", removeErr)
		}
		if err := releaseVersion(removeErr == nil); err != nil {
			t.Logf("release synthetic module version lock: %v", err)
		}
	})

	proxyDir := t.TempDir()
	modVerDir := filepath.Join(proxyDir, "github.com", "goadesign", "highbay", "@v")
	require.NoError(t, os.MkdirAll(modVerDir, 0o700))

	modPath := filepath.Join(modVerDir, ver+".mod")
	goModBytes, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(modPath, goModBytes, 0o600))
	infoJSON := fmt.Sprintf(`{"Version":%q,"Time":"2026-11-30T00:00:00Z"}`, ver)
	require.NoError(t, os.WriteFile(filepath.Join(modVerDir, ver+".info"), []byte(infoJSON), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(modVerDir, "list"), []byte(ver+"\n"), 0o600))

	// Stage only Go sources (skipping .git, ui/, examples/, and symlinks) so
	// modzip.CreateFromDir never zips ui/node_modules.
	modStage := t.TempDir()
	require.NoError(t, filepath.WalkDir(repoRoot, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == repoRoot {
			return nil
		}
		rel, rErr := filepath.Rel(repoRoot, full)
		if rErr != nil {
			return rErr
		}
		slashRel := filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || slashRel == "ui" || slashRel == "examples" || slashRel == "docs" || slashRel == "skills" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		dst := filepath.Join(modStage, rel)
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o700); mkErr != nil {
			return mkErr
		}
		data, rErr := os.ReadFile(full)
		if rErr != nil {
			return rErr
		}
		return os.WriteFile(dst, data, 0o600)
	}))

	zipPath := filepath.Join(modVerDir, ver+".zip")
	zipFile, err := os.Create(zipPath)
	require.NoError(t, err)
	zipErr := modzip.CreateFromDir(zipFile, module.Version{Path: "github.com/goadesign/highbay", Version: ver}, modStage)
	closeErr := zipFile.Close()
	require.NoError(t, zipErr)
	require.NoError(t, closeErr)

	zipHash, err := dirhash.HashZip(zipPath, dirhash.DefaultHash)
	require.NoError(t, err)
	modHash, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return os.Open(modPath)
	})
	require.NoError(t, err)

	// Share the host cache instead of copying it into a temp GOMODCACHE:
	// extracted trees serve every real module read-only, so a run writes
	// only the synthetic module's download and extraction. Cleanup removes
	// exactly that residue (chmod first: extracted trees are read-only).
	proxy := "file://" + filepath.Join(origCache, "cache", "download") + ",file://" + proxyDir
	if origProxy != "" && origProxy != "off" {
		proxy += "," + origProxy
	}
	t.Setenv("GOPROXY", proxy)
	return ver, fmt.Sprintf("github.com/goadesign/highbay %s %s\ngithub.com/goadesign/highbay %s/go.mod %s\n", ver, zipHash, ver, modHash)
}

// TestConfigureLocalHighbayProxyVersionsIsolateSources proves two
// publications from different trees into the shared host cache stay
// isolated: each gets a unique synthetic version, each downloads its own
// tree's content, and the first publication is intact after the second.
func TestConfigureLocalHighbayProxyVersionsIsolateSources(t *testing.T) {
	sourceTree := func(marker string) string {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/goadesign/highbay\n\ngo 1.24\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, "marker.txt"), []byte(marker), 0o600))
		return root
	}
	downloadMarker := func(version string) string {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/probe\n\ngo 1.24\n\nrequire github.com/goadesign/highbay "+version+"\n"), 0o600))
		cmd := exec.CommandContext(t.Context(), "go", "mod", "download", "github.com/goadesign/highbay")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GONOSUMDB=*", "GOSUMDB=off")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "go mod download %s:\n%s", version, out)
		cacheOut, err := exec.CommandContext(t.Context(), "go", "env", "GOMODCACHE").Output()
		require.NoError(t, err)
		cacheDir := strings.TrimSpace(string(cacheOut))
		body, err := os.ReadFile(filepath.Join(cacheDir, "github.com", "goadesign", "highbay@"+version, "marker.txt"))
		require.NoError(t, err)
		return string(body)
	}

	verA, _ := configureLocalHighbayProxyFrom(t, sourceTree("alpha"))
	assert.Equal(t, "alpha", downloadMarker(verA))
	verB, _ := configureLocalHighbayProxyFrom(t, sourceTree("beta"))
	assert.NotEqual(t, verA, verB)
	assert.Equal(t, "beta", downloadMarker(verB))
	assert.Equal(t, "alpha", downloadMarker(verA), "first publication must survive the second")
}

// resolveStudioFixturePackages records the modules needed to build the
// fixture's current sources. Dependency tests are outside this build.
func resolveStudioFixturePackages(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "go list -deps ./... in %s:\n%s", dir, out)
}
