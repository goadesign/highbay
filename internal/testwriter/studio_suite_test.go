// This file tests Studio suite preparation and checking in testwriter:
// GenerateSuite execution against the stripped base ContractFilesClosure,
// go.work refusal, and compile-time isolation preventing eval/acceptance from
// importing services/<svc> implementation packages.
package testwriter

import (
	"errors"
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

	// The starter resolves the same Highbay version in both modules before
	// evaluating the design so the suite cannot advance its dependencies.
	rootFiles := map[string]string{
		"go.mod": "module example.com/studiotw\n\ngo 1.24\n\nrequire (\n" +
			"\tgithub.com/goadesign/highbay " + localHighbayVer + "\n" +
			"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
			"\tgithub.com/kr/text " + testmodule.KRTextVersion + "\n" +
			"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
			"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
			"\tgoa.design/model " + testmodule.HighbayVersion(t, "goa.design/model") + "\n" +
			")\n",
		"go.sum": highbaySum,
		"design/design.go": `package design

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
	tidiedRoot := testmodule.Tidy(t, rootFiles)
	manifests := map[string]string{"go.mod": tidiedRoot["go.mod"], "go.sum": tidiedRoot["go.sum"]}

	authored := make(map[string]string)
	for rel, content := range rootFiles {
		if designeval.IsAuthoredDesignPath(rel) {
			authored[rel] = content
		}
	}
	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: authored, Manifests: manifests})
	require.NoError(t, err)
	require.NotEmpty(t, sysEval.DesignDeps)

	genInput := make(map[string]string, len(rootFiles))
	for rel, content := range rootFiles {
		if strings.HasSuffix(rel, ".go") {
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
	_ "example.com/studiotw/design"
	. "goa.design/goa-ai/eval/dsl"
	. "goa.design/goa/v3/dsl"
)

var _ = Suite("studiotw_acceptance", func() {
	Description("StudioTW acceptance suite.")
	Timeout("30s")
})
`
	tidyTree := make(map[string]string)
	maps.Copy(tidyTree, genInput)
	for rel, b := range generatedRoot {
		tidyTree[rel] = string(b)
	}
	tidyTree["services/alpha/secretimpl/secret.go"] = "package secretimpl\n\nconst Secret = \"hidden\"\n"
	tidyTree["eval/go.mod"] = evalGoMod
	tidyTree["eval/design/design.go"] = evalDesign
	tidyTree["eval/acceptance/hooks.go"] = `package acceptance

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
	tidyTree["eval/go.sum"] += highbaySum
	for rel, content := range tidyTree {
		full := filepath.Join(stageDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	evalDir := filepath.Join(stageDir, "eval")
	runGoModTidyInDir(t, evalDir)
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, rErr := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, rErr)
		tidyTree["eval/"+name] = string(raw)
	}

	closure := designeval.ContractFilesClosure{
		Files:      map[string]string{},
		Manifests:  manifests,
		DesignDeps: maps.Clone(sysEval.DesignDeps),
	}
	for rel, content := range tidyTree {
		if designeval.IsContractClosurePath(rel) {
			closure.Files[rel] = content
		}
	}
	stories := sysEval.Stories
	table, _, err := designeval.StoryTests(os.DirFS(evalDir), stories)
	require.NoError(t, err)
	evalSnap := map[string]string{
		"go.mod":                  tidyTree["eval/go.mod"],
		"go.sum":                  tidyTree["eval/go.sum"],
		"design/design.go":        evalDesign,
		designeval.StoryTestsPath: string(table),
		"acceptance/hooks.go":     tidyTree["eval/acceptance/hooks.go"],
	}
	suiteGen, err := testEvaluator.GenerateSuite(t.Context(), closure, evalSnap)
	require.NoError(t, err)
	for rel, b := range suiteGen {
		tidyTree["eval/"+rel] = string(b)
	}
	tidyTree["eval/"+designeval.StoryTestsPath] = string(table)
	tidyTree["eval/acceptance/hooks.go"] = `package acceptance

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
	tidyTree["eval/go.sum"] += highbaySum
	for rel, content := range tidyTree {
		full := filepath.Join(stageDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	editCmd := exec.CommandContext(t.Context(), "go", "mod", "edit", "-require=github.com/goadesign/highbay@"+localHighbayVer)
	editCmd.Dir = evalDir
	editOut, err := editCmd.CombinedOutput()
	require.NoError(t, err, "go mod edit: %s", editOut)
	runGoModTidyInDir(t, evalDir)
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, rErr := os.ReadFile(filepath.Join(evalDir, name))
		require.NoError(t, rErr)
		tidyTree["eval/"+name] = string(raw)
	}

	// The project starts a second build with the published evaluator from a
	// previous generation already committed, including the owned Story table.
	tidyTree["eval/gen/highbay_manifest.json"] = `{"design/story_tests.go":""}`
	repo, _ := newProject(t, tidyTree)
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
// temporary file:// GOPROXY module backed only by the host's existing module
// cache (primed in CI by modprime), returning the exact go.sum lines for the
// synthetic module version so Studio eval/ fixtures compile against current
// verify/suite without local replace directives. The host cache is shared,
// never copied: fixture commands keep the ambient GOMODCACHE, whose primed
// extracted trees need no writes, and cleanup removes only the synthetic
// module version this test downloaded into it. The proxy chain has no
// network fallback and tidy skips sumdb verification
// (runGoModTidyInDir): the synthetic module's sums are the exact lines
// returned here, and every other module must already be in the cache — a
// miss fails the test instead of downloading. The synthetic version is
// unique per call (testmodule.UniqueSyntheticVersion) and versions older
// than a day are swept at startup, so concurrent runs from different
// working trees never read each other's module from the shared cache and
// a killed run leaves no residue. It returns that version and the exact
// go.sum lines.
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
	ver, err := testmodule.UniqueSyntheticVersion("v0.99.0-test-tw")
	require.NoError(t, err)
	if err := testmodule.SweepStaleSyntheticVersions(origCache, "v0.99.0-test-tw", 24*time.Hour); err != nil {
		t.Logf("sweep stale synthetic module versions: %v", err)
	}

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
	// primed extracted trees serve every real module read-only, so a run
	// writes only the synthetic module's download and extraction. Cleanup
	// removes exactly that residue (chmod first: extracted trees are
	// read-only).
	t.Cleanup(func() {
		modVerDir := filepath.Join(origCache, "cache", "download", "github.com", "goadesign", "highbay", "@v")
		for _, ext := range []string{".info", ".lock", ".mod", ".zip", ".ziphash"} {
			if err := os.Remove(filepath.Join(modVerDir, ver+ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Logf("remove synthetic module cache file: %v", err)
			}
		}
		extracted := filepath.Join(origCache, "github.com", "goadesign", "highbay@"+ver)
		if err := filepath.WalkDir(extracted, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				if chErr := os.Chmod(p, 0o700); chErr != nil {
					t.Logf("chmod synthetic module tree: %v", chErr)
				}
			}
			return nil
		}); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Logf("walk synthetic module tree: %v", err)
		}
		if err := os.RemoveAll(extracted); err != nil {
			t.Logf("remove synthetic module tree: %v", err)
		}
	})
	proxy := "file://" + filepath.Join(origCache, "cache", "download") + ",file://" + proxyDir
	t.Setenv("GOPROXY", proxy)
	return ver, fmt.Sprintf("github.com/goadesign/highbay %s %s\ngithub.com/goadesign/highbay %s/go.mod %s\n", ver, zipHash, ver, modHash)
}

// runGoModTidyInDir runs `go mod tidy` with GOWORK=off in dir. Resolution
// comes only from the file proxies configureLocalHighbayProxy installed
// (GOPROXY via t.Setenv): sumdb verification is off, GOPRIVATE/GONOPROXY are
// cleared so no pattern bypasses the file chain for a direct fetch, and
// every version-control fetch is refused (GOVCS=*:off) as a backstop. The
// tidy never touches the network; a cache miss fails instead of downloading.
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
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GONOSUMDB=*", "GOSUMDB=off", "GOVCS=*:off", "GOPRIVATE=", "GONOPROXY=")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "go mod download %s:\n%s", version, out)
		proxy, err := testmodule.DownloadCacheProxy()
		require.NoError(t, err)
		cacheDir := strings.TrimSuffix(strings.TrimPrefix(proxy, "file://"), "/cache/download")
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

func runGoModTidyInDir(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GONOSUMDB=*", "GOVCS=*:off", "GOPRIVATE=", "GONOPROXY=")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "go mod tidy in %s:\n%s\na required module may be missing from the primed module cache; run `go run ./.github/scripts/modprime` to prime it, then retry", dir, out)
}
