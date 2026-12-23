package designeval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/candidate"
)

// TestSameVersionsRequiresEachLoadedModule checks that a query matching a
// nested module cannot stand in for the exact module either build loaded.
func TestSameVersionsRequiresEachLoadedModule(t *testing.T) {
	const name = "example.test/root"
	loaded := map[string]bool{name: true}
	selected := map[string]listedModule{name: {Path: name, Version: "v1.0.0"}}
	nested := map[string]listedModule{name + "/child": {Path: name + "/child", Version: "v1.0.0"}}
	assert.ErrorContains(t, sameVersions(loaded, nested, selected), "loaded module "+name+" is missing from the target's selection")
	assert.ErrorContains(t, sameVersions(loaded, selected, nested), name+" v1.0.0 is not in the evaluator build")
}

func TestEvaluateTreatsArchiveLookingTextAsPlainGo(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	design := strings.Replace(minimalDesign, `Service("orders"`, "Service(\"orders\", func() {\n\tDescription(`first line\n-- example.go --\nlast line`)\n})\n\nvar _ = Service(\"orders2\"", 1)
	res, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: testmodule.Snapshot(t, "", design)})
	require.NoError(t, err)
	assert.Contains(t, res.Declarations, "Service:orders2/Method:get_order")
}

func TestEvaluateRejectsAnIncompleteModule(t *testing.T) {
	files := testmodule.Snapshot(t, "", minimalDesign)
	files["go.sum"] = ""
	_, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: files})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "target module is incomplete or unresolvable")
}

func TestEvaluateRefusesToUpgradeTheTargetsGenerator(t *testing.T) {
	// The target requires only goa, at a version older than the evaluator's
	// goa-ai needs; building the evaluator against it would upgrade goa.
	old := testmodule.OlderThanGoaAIGoaVersion
	files := testmodule.Tidy(t, map[string]string{
		"go.mod":           "module example.com/design\n\ngo 1.24\n\nrequire goa.design/goa/v3 " + old + "\n",
		"design/design.go": minimalDesign,
	})
	require.Contains(t, files["go.mod"], "goa.design/goa/v3 "+old, "tidy keeps the target's own goa version")
	_, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: files})
	require.Error(t, err, "goa %s is older than the evaluator needs, so evaluating it would upgrade goa", old)
	assert.Contains(t, err.Error(), "goa.design/goa/v3: target selects "+old)
}

func TestEvaluateKeepsTheTargetsOwnCoreVersions(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	// A target that requires only goa, at an older version than Highbay's
	// own, is evaluated with that version. The evaluator supplies the
	// goa-ai it compiles, and that goa-ai must not raise the target's goa.
	files := testmodule.Snapshot(t, preCompleteSourcesGoa, minimalDesign)
	target, err := modfile.Parse("go.mod", []byte(files["go.mod"]), nil)
	require.NoError(t, err)
	required := map[string]string{}
	for _, r := range target.Require {
		required[r.Mod.Path] = r.Mod.Version
	}
	require.Equal(t, preCompleteSourcesGoa, required[harnessGoaModule], "the target keeps its older goa")
	require.NotContains(t, required, harnessGoaAIModule, "the target does not require goa-ai")
	res, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: files})
	require.NoError(t, err)
	assert.Contains(t, res.Declarations, "Service:orders/Method:get_order")
}

func TestEvaluateUsesTheTargetsOwnGeneratorVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	// A target at Highbay's own goa that does not require goa-ai.
	res, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: testmodule.Snapshot(t, "", minimalDesign)})
	require.NoError(t, err)
	assert.Contains(t, res.Declarations, "Service:orders/Method:get_order")
}

func TestEvaluateUsesTheBuildToolchainToResolveModules(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	// Module resolution must run with the toolchain the build
	// compiles with, never whatever go is first on PATH: a design may require
	// that toolchain's exact Go version while PATH holds an older go.
	tc, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(tc.goroot, "VERSION"))
	require.NoError(t, err)
	version := strings.TrimPrefix(strings.SplitN(string(raw), "\n", 2)[0], "go")
	files := testmodule.Snapshot(t, "", minimalDesign)
	files["go.mod"] = strings.Replace(files["go.mod"], "go 1.24", "go "+version, 1)
	require.Contains(t, files["go.mod"], "go "+version)

	// The go on PATH only reports where the build toolchain and module cache
	// are, as `go env` does; any module command run with it fails.
	fakeBin := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2 $3\" = \"env GOROOT GOMODCACHE\" ]; then printf '%s\\n%s\\n' '" + tc.goroot + "' '" + tc.modCache + "'; exit 0; fi\n" +
		"echo 'go on PATH must not be used' >&2\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(fakeBin, "go"), []byte(script), 0o700))
	t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

	res, err := testEvaluator.Evaluate(t.Context(), ModuleSnapshot{Files: files})
	require.NoError(t, err)
	assert.Contains(t, res.Declarations, "Service:orders/Method:get_order")
}

// TestEvaluatorGoModIgnoresTheWorkingDirectory checks that the generator
// versions come from the go.mod compiled into Highbay even when highbay runs
// inside another module, such as a user's application that does not require
// goa.design/model.
func TestEvaluatorGoModIgnoresTheWorkingDirectory(t *testing.T) {
	app := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(app, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n"), 0o600))
	sourceRoot, err := filepath.Abs("../..")
	require.NoError(t, err)

	onDisk, err := os.ReadFile(filepath.Join(sourceRoot, "go.mod"))
	require.NoError(t, err)
	t.Chdir(app)

	mod, err := evaluatorGoMod()
	require.NoError(t, err)
	assert.Equal(t, string(onDisk), highbay.GoMod(), "the compiled-in go.mod is Highbay's own")
	assert.Equal(t, "github.com/goadesign/highbay", mod.Module.Mod.Path)
	for _, core := range []string{harnessGoaModule, harnessGoaAIModule, harnessModelModule} {
		version, ok := requiredVersion(mod, core)
		assert.True(t, ok, "Highbay's go.mod requires %s", core)
		assert.NotEmpty(t, version)
	}
}

// TestALoadFailureNamesTheStoryRequirementStepOnlyWhenItIsMissing checks
// which failures to load a design's dependencies name the step that requires
// the Story module, from the snapshot alone, and that the step names the
// version Highbay's own go.mod requires.
func TestALoadFailureNamesTheStoryRequirementStepOnlyWhenItIsMissing(t *testing.T) {
	evalMod, err := evaluatorGoMod()
	require.NoError(t, err)
	highbayStory, ok := requiredVersion(evalMod, harnessStoryModule)
	require.True(t, ok, "Highbay's go.mod requires the Story module")
	step := "\nThe design imports the Story language, but its module's go.mod does not require it. " +
		"In the folder that holds that go.mod, run: go get github.com/goadesign/highbay/story@" + highbayStory +
		", then try again."
	const (
		plainMod   = "module example.com/orders\n\ngo 1.24\n"
		storyFile  = "package design\n\nimport . \"github.com/goadesign/highbay/story/dsl\"\n\nvar _ = Story(\"Orders\", func() {})\n"
		plainFile  = "package design\n\nimport . \"goa.design/goa/v3/dsl\"\n\nvar _ = API(\"orders\", func() {})\n"
		olderStory = "v0.0.0-20261110000000-000000000000"
	)
	for _, test := range []struct {
		name  string
		files map[string]string
		step  bool
	}{
		{
			name:  "the design imports the language and go.mod does not require it",
			files: map[string]string{"go.mod": plainMod, "design/design.go": plainFile, "design/story.go": storyFile},
			step:  true,
		},
		{
			name: "a package under design imports the language and go.mod does not require it",
			files: map[string]string{
				"go.mod": plainMod, "design/design.go": plainFile, "design/stories/orders.go": storyFile,
			},
			step: true,
		},
		{
			name: "the design imports the language and go.mod requires it",
			files: map[string]string{
				"go.mod":          plainMod + "\nrequire github.com/goadesign/highbay/story " + highbayStory + "\n",
				"design/story.go": storyFile,
			},
		},
		{
			name:  "the design does not import the language",
			files: map[string]string{"go.mod": plainMod, "design/design.go": plainFile},
		},
		{
			// Only a package outside design/ imports the language: the
			// evaluator does not load it, so it is not why loading failed.
			name:  "only a package outside the design imports the language",
			files: map[string]string{"go.mod": plainMod, "design/design.go": plainFile, "stories/orders.go": storyFile},
		},
		{
			// The requirement resolves, so loading does not fail for want
			// of it, and the evaluation uses the project's version. Whether
			// that version fits is the compiler's to say, in a later phase
			// whose diagnostic carries the compiler's output.
			name: "the design imports the language and go.mod requires another version",
			files: map[string]string{
				"go.mod":          plainMod + "\nrequire github.com/goadesign/highbay/story " + olderStory + "\n",
				"design/story.go": storyFile,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			target, err := modfile.Parse("go.mod", []byte(test.files["go.mod"]), nil)
			require.NoError(t, err)
			cause := errors.New("go list -mod=readonly -deps ./design/...: exit status 1")
			loadErr := withStoryRequirementStep(cause, test.files, target, evalMod)
			assert.ErrorIs(t, loadErr, cause)
			assert.Equal(t, cause.Error(), loadErr.Error(), "the CLI and trace text is unchanged")
			diagnostic := GenerationDiagnostic(&phaseError{phase: phaseLoadModules, err: loadErr})
			want := "Code generation failed while loading the design module dependencies."
			if test.step {
				want += step
			}
			assert.Equal(t, want, diagnostic)
		})
	}
}

// TestGoEnvForwardsGOPATHWhenGOMODCACHEIsUnset verifies that module commands
// and resolveToolchainEnv agree on the module cache when GOPATH is set and
// GOMODCACHE is not, as in the official golang container image (GOPATH=/go).
func TestGoEnvForwardsGOPATHWhenGOMODCACHEIsUnset(t *testing.T) {
	gopath := t.TempDir()
	t.Setenv("GOPATH", gopath)
	t.Setenv("GOMODCACHE", "")
	require.NoError(t, os.Unsetenv("GOMODCACHE"))

	assert.Contains(t, GoEnv(), "GOPATH="+gopath)

	resolved, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)

	outPath := filepath.Join(t.TempDir(), "modcache.txt")
	logPath := filepath.Join(t.TempDir(), "modcache.log")
	gocmd := goCommand{bin: filepath.Join(resolved.goroot, "bin", "go")}
	require.NoError(t, gocmd.runTo(t.Context(), gopath, logPath, outPath,
		"env", "-json", "GOPATH", "GOMODCACHE"))
	got, err := os.ReadFile(outPath)
	require.NoError(t, err)
	var settings map[string]string
	require.NoError(t, json.Unmarshal(got, &settings))
	assert.Equal(t, gopath, settings["GOPATH"])
	assert.Equal(t, settings["GOMODCACHE"], resolved.modCache)
}

// TestGoEnvKeepsGitFetchesPacked checks the policy supplied to Go's Git
// children and its absence from the offline generator environment.
func TestGoEnvKeepsGitFetchesPacked(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "color.ui")
	t.Setenv("GIT_CONFIG_VALUE_0", "always")
	env := GoEnv()
	for _, setting := range []string{
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fetch.unpackLimit", "GIT_CONFIG_VALUE_0=1",
	} {
		assert.True(t, slices.Contains(env, setting), "missing dependency setting %s", setting)
	}
	assert.False(t, slices.Contains(env, "GIT_CONFIG_KEY_0=color.ui"))

	offline := generatorEnv(toolchainEnv{}, "", "")
	assert.Contains(t, offline, "GOPROXY=off")
	assert.NotContains(t, offline, "GIT_CONFIG_COUNT=1")
	assert.NotContains(t, offline, "GIT_CONFIG_KEY_0=fetch.unpackLimit")
}

// TestGoEnvSharesCandidateCacheEntries proves the environment designeval
// runs Go commands with selects the same build-cache entries as a
// verify/candidate build of the same module: candidate.Build primes a
// fresh cache, then building the module again under goEnv must compile
// zero packages. The two environments must carry the same compile flags
// (candidate.CompileGOFLAGS); when they differ, the second build
// recompiles the whole module graph.
func TestGoEnvSharesCandidateCacheEntries(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the same module twice with a cold cache; the full suite covers it")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":     "module example.com/cacheprobe\n\ngo 1.23\n",
		"main.go":    "package main\n\nimport (\"fmt\"; \"example.com/cacheprobe/sub\")\n\nfunc main() { fmt.Println(sub.V()) }\n",
		"sub/sub.go": "package sub\n\nfunc V() int { return 1 }\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	tc, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)
	cache := filepath.Join(t.TempDir(), "cache")
	modCache := filepath.Join(t.TempDir(), "modcache")
	require.NoError(t, os.MkdirAll(modCache, 0o750))
	spec := candidate.BuildSpec{
		SourceDir: dir, ModuleDir: dir, Package: ".",
		Out: filepath.Join(t.TempDir(), "bin"), GOROOT: tc.goroot,
		ModCache: modCache, WorkDir: t.TempDir(),
		BuildCacheDir: cache, LogFile: filepath.Join(t.TempDir(), "build.log"),
	}
	require.NoError(t, candidate.Build(t.Context(), spec, func(cmd *exec.Cmd) error { return runInGroup(cmd, syscall.SIGKILL) }))

	cmd := exec.CommandContext(t.Context(), filepath.Join(tc.goroot, "bin", "go"), "build", "-x", "-o", filepath.Join(t.TempDir(), "bin2"), ".")
	cmd.Dir = dir
	cmd.Env = append(GoEnv(), "GOCACHE="+cache, "GOPROXY=off")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Zero(t, strings.Count(string(out), "compile -o"),
		"building under goEnv recompiled packages candidate already built:\n%s", out)
}

// TestGoCommandStopsItsDownloadsWhenCanceled stands in for a module download
// that a dependency check's deadline ends. The go command starts git to fetch
// a module from its repository, and git holds a lock in the module cache that
// it removes when it is stopped. When the deadline cancels the command, runTo
// must return only after that child has removed its lock and stopped. A child
// still fetching would write to the module cache after the check reported its
// failure; a child killed mid-fetch would leave its lock behind.
func TestGoCommandStopsItsDownloadsWhenCanceled(t *testing.T) {
	dir := t.TempDir()
	// The child runs its trap once its current 50 ms sleep ends, and a sleep
	// left by a killed child ends as soon.
	child := `trap "rm -f fetch.lock; exit 143" TERM INT; touch fetch.lock; ` +
		`echo $$ > fetch.pid; while :; do sleep 0.05; done`
	bin := filepath.Join(dir, "go")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nsh -c '"+child+"' &\nwait\n"), 0o700))
	pidPipe := filepath.Join(dir, "fetch.pid")
	require.NoError(t, syscall.Mkfifo(pidPipe, 0o600))

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- goCommand{bin: bin}.run(ctx, dir, filepath.Join(dir, "go.log"), "mod", "download") }()
	pid := readFIFOPID(t, pidPipe)
	t.Cleanup(func() { killLeftover(t, pid) })
	cancel()
	var err error
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "runTo did not return after cancellation")
	}

	assert.Error(t, err, "the canceled command reports that it failed")
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "the download stopped before runTo returned")
	_, statErr := os.Stat(filepath.Join(dir, "fetch.lock"))
	assert.ErrorIs(t, statErr, os.ErrNotExist, "the download removed its lock before it stopped")
}

// readFIFOPID reads the PID the stand-in download writes to the named pipe at
// path. The write blocks until this read opens the pipe, so the PID is there
// once the child is ready; the read gives up after 30 seconds.
func readFIFOPID(t *testing.T, path string) int {
	t.Helper()
	read := make(chan []byte, 1)
	go func() {
		b, err := os.ReadFile(path)
		if err != nil {
			b = nil
		}
		read <- b
	}()
	select {
	case b := <-read:
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		require.NoError(t, err)
		return pid
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the stand-in download never wrote its PID")
		return 0
	}
}

// killLeftover kills the stand-in download if it outlived runTo and waits up
// to five seconds for it to exit, so a failing run leaves no process behind.
func killLeftover(t *testing.T, pid int) {
	if errors.Is(syscall.Kill(pid, syscall.SIGKILL), syscall.ESRCH) {
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("the stand-in download %d is still running", pid)
}
