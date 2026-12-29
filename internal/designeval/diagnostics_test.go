package designeval

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

// TestFailedOnModuleNamesTheModulePhases checks every phase runProgram sets
// and the failures outside it: only checking, resolving, compiling and
// evaluating the module's own files count, whatever the underlying cause. Of
// those, only the phase that loads the module's dependencies is one
// FailedLoadingDependencies reports.
func TestFailedOnModuleNamesTheModulePhases(t *testing.T) {
	t.Parallel()
	cause := errors.New("exit status 1")
	for _, test := range []struct {
		name string
		err  error
		want bool
		// wantLoading is what FailedLoadingDependencies reports.
		wantLoading bool
	}{
		{name: "snapshot validation", err: &snapshotValidationError{err: cause}, want: true},
		{name: "checking the module files", err: &phaseError{phase: phaseCheckFiles, err: cause}, want: true},
		{name: "loading the module's dependencies", err: &phaseError{phase: phaseLoadModules, err: cause}, want: true, wantLoading: true},
		{
			name: "loading the module's dependencies, wrapped by a caller",
			err:  fmt.Errorf("generate: %w", &phaseError{phase: phaseLoadModules, err: cause}), want: true, wantLoading: true,
		},
		{name: "compiling the design", err: &phaseError{phase: phaseCompile, err: cause}, want: true},
		{name: "evaluating the design", err: &phaseError{phase: phaseEvaluateDSL, err: cause}, want: true},
		{name: "preparing the compiler", err: &phaseError{phase: "preparing the design compiler", err: cause}},
		{name: "preparing the temporary files", err: &phaseError{phase: "preparing the temporary compiler files", err: cause}},
		{name: "starting the design generator", err: &phaseError{phase: "starting the design generator", err: cause}},
		{name: "reading the generated output", err: &phaseError{phase: "reading the generated output", err: cause}},
		{name: "removing the temporary files", err: &phaseError{phase: "removing the temporary compiler files", err: cause}},
		{name: "a closed evaluator", err: errEvaluatorClosed},
		{
			name: "closed while loading the module's dependencies",
			err:  fmt.Errorf("%w: %w", errEvaluatorClosed, &phaseError{phase: phaseLoadModules, err: cause}),
		},
		{
			name: "a build that would not stop while compiling the design",
			err:  errors.Join(&procgroup.StopError{PGID: 1, Err: cause}, &phaseError{phase: phaseCompile, err: cause}),
		},
		{name: "wrapped by a caller", err: fmt.Errorf("generate: %w", &phaseError{phase: phaseCompile, err: cause}), want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, FailedOnModule(test.err))
			assert.Equal(t, test.wantLoading, FailedLoadingDependencies(test.err))
		})
	}
}

// TestGenerationDiagnosticReportsFactsWithoutBlamingSource verifies phase and
// command-output reporting without inferring a source cause from an exit code.
// Errors from module commands retain raw private output only for CLI/traces.
func TestGenerationDiagnosticReportsFactsWithoutBlamingSource(t *testing.T) {
	cause := errors.New("exit status 1")
	paths := diagnosticPaths{temporary: "/operator/run", work: "/operator/compiler"}
	storageFailure := &phaseError{phase: phaseCompile, err: &commandOutputError{
		err: cause, output: "create build cache directory: mkdir /operator/compiler/gocache: not a directory", paths: paths,
	}}
	const storageDetail = "create build cache directory: mkdir <compiler>/gocache: not a directory"
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{name: "compiler source error", err: &phaseError{phase: phaseCompile, err: &commandOutputError{err: cause, output: "design/design.go:7:9: undefined: Missing", paths: paths}}, want: "undefined: Missing"},
		{name: "compiler storage error", err: storageFailure, want: storageDetail},
		{name: "DSL error", err: &phaseError{phase: "evaluating the design and generating files", err: &commandOutputError{err: cause, output: "service orders: method get_order: result type is invalid", paths: paths}}, want: "result type is invalid"},
		{name: "module command", err: &phaseError{phase: "loading the design module dependencies", err: fmt.Errorf("private proxy https://private:credential@private-proxy.example: %w", cause)}, want: "loading the design module dependencies"},
		{name: "file setup", err: &phaseError{phase: "preparing the temporary compiler files", err: &os.PathError{Op: "mkdir", Path: "/operator/run", Err: os.ErrPermission}}, want: "preparing the temporary compiler files"},
		{name: "before admission", err: errors.New("create private /operator/run failed"), want: "starting the design compiler"},
	} {
		t.Run(test.name, func(t *testing.T) {
			diagnostic := GenerationDiagnostic(test.err)
			assert.Contains(t, diagnostic, test.want)
			assert.NotContains(t, diagnostic, "private-proxy")
			assert.NotContains(t, diagnostic, "credential")
			assert.NotContains(t, diagnostic, "/operator/")
			assert.NotContains(t, diagnostic, "did not compile")
			assert.NotContains(t, diagnostic, "Correct the design")
		})
	}
	action, remedy, details := EvaluationDiagnostic(storageFailure)
	assert.Equal(t, phaseCompile, action)
	assert.Empty(t, remedy)
	assert.Contains(t, details, storageDetail)
	assert.NotContains(t, details, "/operator/")
	original := &commandOutputError{err: cause, output: "raw /operator/run/output", paths: paths}
	wrapped := &phaseError{phase: "compiling the design", err: errors.Join(original, os.ErrPermission)}
	assert.Equal(t, cause.Error()+" (raw /operator/run/output)", original.Error())
	assert.Equal(t, errors.Join(original, os.ErrPermission).Error(), wrapped.Error())
	assert.ErrorIs(t, wrapped, cause)
	assert.ErrorIs(t, wrapped, os.ErrPermission)
	assert.Contains(t, GenerationDiagnostic(wrapped), "raw <generation>/output")
	assert.Equal(t, "Code generation failed while compiling the design.", GenerationDiagnosticSummary(wrapped))
}

// TestGenerationDiagnosticSummaryOnlyShowsKnownRemedies covers input errors
// and dependency failures whose original text must stay out of a saved summary.
func TestGenerationDiagnosticSummaryOnlyShowsKnownRemedies(t *testing.T) {
	const sensitive = "fixture-private-input-value"
	validation := &phaseError{phase: phaseCheckFiles, err: &snapshotValidationError{err: errors.New(sensitive)}}
	assert.Contains(t, GenerationDiagnostic(validation), sensitive)
	summary := GenerationDiagnosticSummary(validation)
	assert.Contains(t, summary, "Check the committed module manifests and design files.")
	assert.NotContains(t, summary, sensitive)
	story := &phaseError{phase: phaseLoadModules, err: &storyRequirementError{
		err: errors.New(sensitive), version: "v1.2.3",
	}}
	summary = GenerationDiagnosticSummary(story)
	assert.Contains(t, summary, phaseLoadModules)
	assert.Contains(t, summary, "go get "+harnessStoryModule+"@v1.2.3")
	assert.NotContains(t, summary, sensitive)
}

// TestEvaluationDiagnosticNamesConflictingFlows checks that only the design
// author's details name the flows, and that an unrecognized error stays out.
func TestEvaluationDiagnosticNamesConflictingFlows(t *testing.T) {
	_, _, err := StoryScenarios([]StorySummary{{Name: "Refunds", Flows: []StoryFlow{
		{Key: "a-b", Complete: true}, {Key: "a_b", Complete: true},
	}}})
	require.Error(t, err)
	_, remedy, details := EvaluationDiagnostic(fmt.Errorf("fixture-private-context: %w", err))
	assert.Empty(t, remedy)
	assert.Equal(t, "\nThe story flow \"a-b\" in story \"Refunds\" and flow \"a_b\" in story \"Refunds\" "+
		"both map to scenario \"a_b\". Change the flow's key or example IDs in the design.", details)
	assert.NotContains(t, GenerationDiagnosticSummary(err), "a-b")

	_, remedy, details = EvaluationDiagnostic(errors.New("fixture-private-context"))
	assert.Empty(t, remedy+details)
}

// TestSuiteDependencyUpdatesOnlyRaisesReleasedVersions checks that one
// difference the owner cannot fix with go get withholds the whole command.
func TestSuiteDependencyUpdatesOnlyRaisesReleasedVersions(t *testing.T) {
	raised := suiteDependencyDifference{dependency: "example.com/a", agreed: "v1.0.0#h1:a", suite: "v1.1.0#h1:b"}
	for _, tc := range []struct {
		name  string
		other suiteDependencyDifference
		want  []string
	}{
		{"two older versions", suiteDependencyDifference{dependency: "example.com/b", agreed: "v1.0.0#h1:a", suite: "v1.2.0#h1:b"},
			[]string{"example.com/a@v1.1.0", "example.com/b@v1.2.0"}},
		{"the project is newer", suiteDependencyDifference{dependency: "example.com/b", agreed: "v1.3.0#h1:a", suite: "v1.2.0#h1:b"}, nil},
		{"same version, other contents", suiteDependencyDifference{dependency: "example.com/b", agreed: "v1.2.0#h1:a", suite: "v1.2.0#h1:b"}, nil},
		{"the test module does not load it", suiteDependencyDifference{dependency: "example.com/b", agreed: "v1.2.0#h1:a"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := fmt.Errorf("resolve: %w", &suiteDependencyError{differences: []suiteDependencyDifference{raised, tc.other}})
			assert.Equal(t, tc.want, SuiteDependencyUpdates(err))
		})
	}
}

// TestGenerationDiagnosticMapsExactEscapedPaths covers raw and Go %q spellings
// before less-specific parent paths can alter their escaped representation.
func TestGenerationDiagnosticMapsExactEscapedPaths(t *testing.T) {
	for _, special := range []string{"quote\"", "back\\slash", "tab\tline\nreturn\r", "control\x1bbyte\xff"} {
		t.Run(strconv.Quote(special), func(t *testing.T) {
			parent := "/operator/" + special
			paths := diagnosticPaths{
				source: parent + "/run/build/target", temporary: parent + "/run",
				work: parent + "/compiler", buildCache: parent + "/packages",
				goroot: parent + "/toolchain", modCache: parent + "/modules",
			}
			var output strings.Builder
			for _, dir := range []string{paths.source, paths.temporary, paths.work, paths.buildCache, paths.goroot, paths.modCache} {
				fmt.Fprintf(&output, "%s\n%q\n%s/file.go\n%q\n", dir, dir, dir, dir+"/file.go")
			}
			raw := output.String()
			failure := &commandOutputError{err: errors.New("exit status 1"), output: raw, paths: paths}
			diagnostic := GenerationDiagnostic(failure)
			assert.NotContains(t, diagnostic, "/operator/")
			assert.NotContains(t, diagnostic, special)
			for _, label := range []string{"./file.go", "<generation>/file.go", "<compiler>/file.go", "<build-cache>/file.go", "<toolchain>/file.go", "<modules>/file.go"} {
				assert.Contains(t, diagnostic, label)
			}
			assert.Equal(t, "exit status 1 ("+raw+")", failure.Error(), "raw CLI/trace text is unchanged")
		})
	}
}

// TestGenerationDiagnosticPreservesSnapshotValidationDetail exercises the
// validator's exact safe provenance before commands or temporary files run.
func TestGenerationDiagnosticPreservesSnapshotValidationDetail(t *testing.T) {
	for _, test := range []struct {
		name, mod, want     string
		omitSum, omitDesign bool
	}{
		{name: "missing checksum file", omitSum: true, want: "run `GOWORK=off go mod tidy`"},
		{name: "malformed module", mod: "module (\n", want: "parse snapshot go.mod"},
		{name: "missing design", omitDesign: true, want: "design snapshot has no design/*.go file"},
		{name: "replacement outside the module", mod: "module example.com/design\ngo 1.24\nreplace example.com/local => ../local\n", want: "Highbay reads only clean replacement paths inside this module"},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := validSnapshotStub()
			if test.mod != "" {
				files["go.mod"] = test.mod
			}
			if test.omitSum {
				delete(files, "go.sum")
			}
			if test.omitDesign {
				delete(files, "design/design.go")
			}
			ev := NewEvaluatorInDir(t.TempDir())
			t.Cleanup(func() { assert.NoError(t, ev.Close()) })
			_, err := ev.Generate(t.Context(), ModuleSnapshot{Files: files})
			require.Error(t, err)
			var validation *snapshotValidationError
			require.ErrorAs(t, err, &validation)
			assert.Equal(t, validation.err.Error(), err.Error(), "raw CLI/trace text is unchanged")
			assert.Contains(t, GenerationDiagnostic(err), test.want)
		})
	}
}

// TestGenerationUsesPhysicalOperatorPaths observes the exact facts supplied to
// a real Go build, despite relative and symlinked owner settings.
func TestGenerationUsesPhysicalOperatorPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	files := testmodule.Snapshot(t, "", minimalDesign)
	toolchain, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)
	modCache, err := filepath.EvalSymlinks(toolchain.modCache)
	require.NoError(t, err)
	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, os.Mkdir("physical\"compiler\\storage", 0o700))
	require.NoError(t, os.Symlink("physical\"compiler\\storage", "compiler-link"))
	require.NoError(t, os.Symlink(toolchain.goroot, "toolchain-link"))
	require.NoError(t, os.Symlink(modCache, "modules-link"))
	t.Setenv("GOROOT", filepath.Join(root, "toolchain-link"))
	t.Setenv("GOMODCACHE", filepath.Join(root, "modules-link"))
	ev := NewEvaluatorInDir(filepath.Join("compiler-link", "work"))
	t.Cleanup(func() { assert.NoError(t, ev.Close()) })
	work, err := ev.admit()
	require.NoError(t, err)
	ev.finish(nil)
	require.NoError(t, os.WriteFile(filepath.Join(work, "gocache"), []byte("a file prevents cache setup\n"), 0o600))
	_, err = ev.Generate(t.Context(), ModuleSnapshot{Files: files})
	require.ErrorContains(t, err, "create build cache directory")
	var output *commandOutputError
	require.ErrorAs(t, err, &output)
	assert.Equal(t, toolchain.goroot, output.paths.goroot)
	assert.Equal(t, modCache, output.paths.modCache)
	assert.Equal(t, work, output.paths.work)
	assert.Equal(t, filepath.Dir(work), filepath.Dir(output.paths.temporary))
	assert.Equal(t, filepath.Join(output.paths.temporary, "build", "target"), output.paths.source)
	diagnostic := GenerationDiagnostic(err)
	assert.NotContains(t, diagnostic, work)
	assert.NotContains(t, diagnostic, filepath.Base(filepath.Dir(filepath.Dir(work))))
	quoted := strconv.Quote(work)
	assert.NotContains(t, diagnostic, quoted[1:len(quoted)-1])
	assert.Contains(t, diagnostic, "<compiler>/gocache")
}

// TestToolchainSettingsLeaveMissingModuleCacheForGo preserves first-run Go
// behavior: reading settings does not create a module cache before loading deps.
func TestToolchainSettingsLeaveMissingModuleCacheForGo(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "not-created-yet")
	t.Setenv("GOMODCACHE", cache)
	settings, err := resolveToolchainEnv(t.Context())
	require.NoError(t, err)
	assert.Equal(t, cache, settings.modCache)
	assert.NoDirExists(t, cache)
}
