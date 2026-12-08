// This file tests deterministic repository classification, readiness findings,
// and bounded scan safety across Go and non-Go workspace layouts.
package repoclass

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspectNewAndEmptyWorkspaces(t *testing.T) {
	t.Run("empty folder without git", func(t *testing.T) {
		dir := t.TempDir()
		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNew, insp.Class)
		assert.Equal(t, SourceWorkingTree, insp.Source)
		assert.True(t, insp.ScanComplete)
		assert.False(t, insp.Git.HasRepo)
		assert.NoError(t, insp.UnsupportedError())
	})

	t.Run("docs and design images only", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"README.md":        "# Notes\n",
			"LICENSE":          "MIT\n",
			"design/mock.png":  "png-bytes",
			"docs/overview.md": "# Spec\n",
		})
		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNew, insp.Class)
		assert.True(t, insp.ScanComplete)
		assert.Empty(t, insp.NonGoEcosystems)
	})

	t.Run("readme-only committed git repo with uncommitted go.mod", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"README.md": "# Fresh repo\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNew, insp.Class)
		assert.Equal(t, SourceCommittedTree, insp.Source)
		assert.True(t, insp.Git.HasHead)
		assert.True(t, insp.HasFinding(FindingExistingGitHeadOnNew))
		assert.False(t, insp.Git.Dirty)

		// Adding an uncommitted go.mod does not change HEAD's class; it reports
		// working-tree findings asking the user to commit.
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module example.com/fresh\n\ngo 1.24\n",
			"main.go": "package main\nfunc main() {}\n",
		})
		insp, err = Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNew, insp.Class)
		assert.True(t, insp.Git.Dirty)
		assert.True(t, insp.Git.UncommittedGoMod)
		assert.True(t, insp.HasFinding(FindingUncommittedGoMod))
		assert.True(t, insp.HasFinding(FindingUncommittedChanges))
	})
}

func TestInspectNotGoAndCandidateModules(t *testing.T) {
	t.Run("python project stopped cleanly", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"pyproject.toml": "[project]\nname = \"demo\"\n",
			"app.py":         "print('hi')\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.True(t, insp.ScanComplete)
		assert.Contains(t, insp.NonGoEcosystems, "python")
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), "python")
	})

	t.Run("node monorepo root suggests nested go backend", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"package.json":    `{"name":"web"}`,
			"src/index.ts":    "export const ok = true;\n",
			"backend/go.mod":  "module example.com/app/backend\n\ngo 1.24\n",
			"backend/main.go": "package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.True(t, insp.ScanComplete)
		assert.Contains(t, insp.NonGoEcosystems, "node")
		require.Len(t, insp.CandidateModules, 1)
		assert.Equal(t, "backend", insp.CandidateModules[0].RelDir)
		assert.Equal(t, "example.com/app/backend", insp.CandidateModules[0].ModulePath)
		assert.True(t, insp.CandidateModules[0].HasServingSignal)
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), "backend")
	})

	t.Run("hugo site with root go.mod and nested go-app ranks server first", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":           "module example.com/site\n\ngo 1.24\n\nrequire github.com/google/docsy v0.15.0\n",
			"config.toml":      "title = 'Site'\n",
			"package.json":     `{"name":"site"}`,
			"diagrams/go.mod":  "module example.com/site/diagrams\n\ngo 1.24\n",
			"diagrams/draw.go": "package diagrams\nfunc Draw() {}\n",
			"go-app/go.mod":    "module example.com/site/app\n\ngo 1.24\n",
			"go-app/main.go":   "package main\nimport stdhttp \"net/http\"\nfunc main() { _ = stdhttp.ListenAndServe(\":8080\", nil) }\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.Contains(t, insp.NonGoEcosystems, "hugo")
		require.Len(t, insp.CandidateModules, 2)
		assert.Equal(t, "go-app", insp.CandidateModules[0].RelDir)
		assert.True(t, insp.CandidateModules[0].HasServingSignal)
		assert.Equal(t, "diagrams", insp.CandidateModules[1].RelDir)
		assert.False(t, insp.CandidateModules[1].HasServingSignal)
	})

	t.Run("sibling ui package.json without go code is not new", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"ui/package.json": `{"name":"frontend"}`,
		})
		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.Contains(t, insp.NonGoEcosystems, "node")
	})

	t.Run("committed nested go source without go.mod is not_go with missing_go_mod blocker", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"cmd/app/main.go": "package main\nfunc main() {}\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		f, ok := insp.FindingByCode(FindingMissingGoMod)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, f.Severity)
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), "contains Go source files without a go.mod")
		assert.NotContains(t, insp.UnsupportedError().Error(), "is not a Go backend project")
	})

	t.Run("working tree go test file without go.mod is not_go", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"pkg/foo_test.go": "package pkg\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n",
		})

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.True(t, insp.HasFinding(FindingMissingGoMod))
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
	})

	t.Run("standalone non-go script in services without manifest is not_go", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"services/worker/app.py": "print('worker')\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.Contains(t, insp.NonGoEcosystems, "python")
	})

	t.Run("empty nested go.mod without root go.mod is not_go", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"tools/go.mod": "module example.com/tools\n\ngo 1.24\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
	})

	t.Run("go package subdirectory inside an enclosing go module names the module root", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"go.mod":          "module example.com/app\n\ngo 1.24\n",
			"cmd/app/main.go": "package main\nfunc main() {}\n",
		})
		initGitCommit(t, root)

		realRoot, err := filepath.EvalSymlinks(root)
		require.NoError(t, err)

		insp, err := Inspect(t.Context(), filepath.Join(root, "cmd", "app"))
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.Equal(t, realRoot, insp.EnclosingModuleDir)
		assert.True(t, insp.HasFinding(FindingMissingGoMod))
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), realRoot)
		assert.Contains(t, insp.UnsupportedError().Error(), "is inside the Go module at")
		assert.NotContains(t, insp.UnsupportedError().Error(), "is not a Go backend project")
	})

	t.Run("git lacking --no-lazy-fetch returns an explicit error instead of falling back", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module example.com/app\n\ngo 1.24\n",
			"main.go": "package main\nfunc main() {}\n",
		})
		fakeBin := t.TempDir()
		script := "#!/bin/sh\nprintf 'unknown option: --no-lazy-fetch\\n' >&2\nexit 129\n"
		require.NoError(t, os.WriteFile(filepath.Join(fakeBin, "git"), []byte(script), 0o700))
		t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

		_, err := Inspect(t.Context(), dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--no-lazy-fetch")
	})
}

func TestInspectScanBoundsAndSymlinkSafety(t *testing.T) {
	t.Run("partial scan reports scan_incomplete rather than not_go", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"a.txt": "1",
			"b.txt": "2",
			"c.txt": "3",
		})
		limits := DefaultLimits()
		limits.MaxEntries = 2
		insp, err := InspectWithLimits(t.Context(), dir, limits)
		require.NoError(t, err)
		assert.Equal(t, ClassScanIncomplete, insp.Class)
		assert.False(t, insp.ScanComplete)
		assert.NotEmpty(t, insp.IncompleteAt)
		assert.True(t, insp.HasFinding(FindingScanIncomplete))
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
	})

	t.Run("symlinked go.mod is rejected without following link", func(t *testing.T) {
		outside := t.TempDir()
		writeFiles(t, outside, map[string]string{
			"real.mod": "module example.com/secret\n\ngo 1.24\n",
		})
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"main.go": "package main\nfunc main() {}\n",
		})
		require.NoError(t, os.Symlink(filepath.Join(outside, "real.mod"), filepath.Join(dir, "go.mod")))

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		assert.True(t, insp.HasFinding(FindingUnreadableGoMod))
		assert.Nil(t, insp.Module)
	})

	t.Run("syntax error after imports in goa design reports scan_incomplete with unreadable_go_file", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod": "module example.com/broken\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.20.0\n",
			"design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = API("broken", func(
`,
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassScanIncomplete, insp.Class)
		assert.False(t, insp.ScanComplete)
		assert.Equal(t, "design/design.go", insp.IncompleteAt)
		f, ok := insp.FindingByCode(FindingUnreadableGoFile)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, f.Severity)
		assert.Contains(t, f.Detail, "design/design.go")
		assert.Contains(t, f.Detail, "committed tree")
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), "design/design.go")
	})

	t.Run("symlinked go file in working tree reports scan_incomplete with unreadable_go_file", func(t *testing.T) {
		outside := t.TempDir()
		writeFiles(t, outside, map[string]string{
			"ext.go": "package ext\n",
		})
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module example.com/sym\n\ngo 1.24\n",
			"main.go": "package main\nfunc main() {}\n",
		})
		require.NoError(t, os.Symlink(filepath.Join(outside, "ext.go"), filepath.Join(dir, "linked.go")))

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassScanIncomplete, insp.Class)
		assert.False(t, insp.ScanComplete)
		f, ok := insp.FindingByCode(FindingUnreadableGoFile)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, f.Severity)
		assert.Contains(t, f.Detail, "linked.go")
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
	})

	t.Run("exceeding MaxGoParseFiles on a goa repo reports scan_incomplete instead of guessing class", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":           "module example.com/big\n\ngo 1.24\n",
			"design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"big\", func() {})\nvar _ = Service(\"orders\", func() {})\n",
			"cmd/api/main.go":  "package main\nfunc main() {}\n",
		})
		initGitCommit(t, dir)

		limits := DefaultLimits()
		limits.MaxGoParseFiles = 1
		insp, err := InspectWithLimits(t.Context(), dir, limits)
		require.NoError(t, err)
		assert.Equal(t, ClassScanIncomplete, insp.Class)
		assert.False(t, insp.ScanComplete)
		assert.Equal(t, "cmd/api/main.go", insp.IncompleteAt)
		f, ok := insp.FindingByCode(FindingScanIncomplete)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, f.Severity)
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), "cmd/api/main.go")
		assert.NotContains(t, insp.UnsupportedError().Error(), "open Highbay directly")
	})
}

func TestInspectGoWithoutGoa(t *testing.T) {
	t.Run("plain go http server with ui sibling and no git commit", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":          "module example.com/orders\n\ngo 1.24\n",
			"cmd/api/main.go": "package main\nimport \"net/http\"\nfunc main() { http.HandleFunc(\"/health\", nil); _ = http.ListenAndServe(\":8080\", nil) }\n",
			"ui/package.json": `{"name":"orders-ui"}`,
		})
		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGo, insp.Class)
		assert.Equal(t, SourceWorkingTree, insp.Source)
		assert.True(t, insp.HasFinding(FindingNoGitHead))
		assert.False(t, insp.HasFinding(FindingNoServingEntrypoint))
		assert.Equal(t, []string{"cmd/api"}, insp.Backend.ServingPackages)
		assert.Equal(t, []string{"ui"}, insp.Backend.NonGoSiblings)
	})

	t.Run("stdio mcp service counts as serving backend without listening port", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module example.com/mcp\n\ngo 1.24\n",
			"main.go": "package main\nimport _ \"github.com/modelcontextprotocol/go-sdk/mcp\"\nfunc main() {}\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGo, insp.Class)
		assert.False(t, insp.HasFinding(FindingNoServingEntrypoint))
		assert.Equal(t, []string{""}, insp.Backend.ServingPackages)
	})

	t.Run("outbound-only http cli and indirect goa pkg client stay plain go with no_serving_entrypoint", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module example.com/cli\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.20.0 // indirect\n",
			"main.go": "package main\nimport (\n\t\"net/http\"\n\t_ \"goa.design/goa/v3/pkg\"\n)\nfunc main() { _, _ = http.Get(\"https://example.com\") }\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGo, insp.Class)
		assert.Empty(t, insp.Goa.V3DesignPackages)
		assert.True(t, insp.HasFinding(FindingNoServingEntrypoint))
	})

	t.Run("legacy goa v1/v2 repo classifies as go with legacy finding", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":           "module example.com/legacy\n\ngo 1.24\n",
			"design/design.go": "package design\nimport . \"github.com/goadesign/goa/design/apidsl\"\nvar _ = API(\"legacy\", func() {})\n",
			"main.go":          "package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGo, insp.Class)
		f, ok := insp.FindingByCode(FindingLegacyGoa)
		require.True(t, ok)
		assert.Equal(t, SeverityInfo, f.Severity)
		assert.NotContains(t, f.Detail, "will read them as specification input and migrate")
		assert.Equal(t, []string{"design"}, insp.Goa.LegacyV1V2Packages)
	})
}

func TestInspectGoaOffPathAndReadinessFindings(t *testing.T) {
	t.Run("single-root goa v3 with custom protoc, plugin, unmarked gen, local replace, non-highbay eval", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod": "module example.com/shop\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.20.0\n\nreplace example.com/shared => ../shared\n",
			"design/design.go": `package design
import (
	. "goa.design/goa/v3/dsl"
	_ "goa.design/plugins/v3/cors/dsl"
)
var _ = API("shop", func() {
	Meta("protoc:cmd", "/usr/local/bin/protoc")
})
var _ = Service("orders", func() {})
`,
			"gen/orders/hand.go": "package orders\nfunc Manual() {}\n",
			"gen/orders/gen.go":  "// Code generated by goa v3, DO NOT EDIT.\npackage orders\n",
			"eval/engine.go":     "package eval\nfunc Run() {}\n",
			"cmd/shop/main.go":   "package main\nfunc main() {}\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, insp.Class)
		assert.True(t, insp.Goa.RootDeclaresAPI)
		assert.Equal(t, []string{"design"}, insp.Goa.OutsideServiceDesignPackages)
		assert.True(t, insp.HasFinding(FindingCustomProtocCmd))
		assert.True(t, insp.HasFinding(FindingThirdPartyGoaPlugin))
		assert.True(t, insp.HasFinding(FindingUnmarkedGenFiles))
		assert.Equal(t, []string{"gen/orders/hand.go"}, insp.Goa.UnmarkedGenFiles)
		assert.True(t, insp.HasFinding(FindingNonHighbayEvalDir))
		localRep, ok := insp.FindingByCode(FindingLocalReplace)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, localRep.Severity)
		assert.Contains(t, localRep.Detail, "example.com/shared => ../shared")
	})

	t.Run("nested non-eval go module is a blocker and cannot starve root AST parsing", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":                 "module example.com/root\n\ngo 1.24\n",
			"cmd/api/main.go":        "package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n",
			"sub/go.mod":             "module example.com/root/sub\n\ngo 1.24\n",
			"sub/design/design_a.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"sub_a\", func() {})\n",
			"sub/design/design_b.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"sub_b\", func() {})\n",
		})
		initGitCommit(t, dir)

		limits := DefaultLimits()
		limits.MaxGoParseFiles = 1
		insp, err := InspectWithLimits(t.Context(), dir, limits)
		require.NoError(t, err)
		assert.Equal(t, ClassGo, insp.Class)
		assert.Equal(t, []string{"cmd/api"}, insp.Backend.ServingPackages)
		assert.Empty(t, insp.Goa.V3DesignPackages)
		f, ok := insp.FindingByCode(FindingNestedGoModules)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, f.Severity)
		assert.Contains(t, f.Detail, "sub/go.mod")
	})

	t.Run("ancestor committed go.work flagged when inspecting nested module", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"go.work":                  "go 1.24\n\nuse ./backend\n",
			"backend/go.mod":           "module example.com/backend\n\ngo 1.24\n",
			"backend/design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"backend\", func() {})\nvar _ = Service(\"api\", func() {})\n",
		})
		initGitCommit(t, root)

		insp, err := Inspect(t.Context(), filepath.Join(root, "backend"))
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, insp.Class)
		assert.Equal(t, "backend", insp.ModulePrefix)
		assert.True(t, insp.HasFinding(FindingGoWorkPresent))
		require.NotNil(t, insp.Module)
		assert.Contains(t, insp.Module.GoWorkPaths, "go.work")
	})

	t.Run("mixed root service and services/<svc>/design stays off_path", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":                        "module example.com/mixed\n\ngo 1.24\n",
			"design/design.go":              "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"mixed\", func() {})\nvar _ = Service(\"legacy\", func() {})\n",
			"services/api/design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"api\", func() {})\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, insp.Class)
		assert.Equal(t, []string{"design"}, insp.Goa.OutsideServiceDesignPackages)
		assert.Equal(t, []string{"api"}, insp.Goa.ServiceDesignKeys)
	})
}

func TestInspectGoaGoldenPath(t *testing.T) {
	t.Run("complete golden path system has zero missing assets", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":                           "module example.com/orders\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.36.0\n",
			"design/design.go":                 "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"orders\", func() {})\n",
			"design/stories/orders.go":         "package stories\nimport _ \"github.com/goadesign/highbay/story/dsl\"\n",
			"services/api/design/design.go":    "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"api\", func() {})\n",
			"services/api/dependencies_gen.go": "// Code generated by highbay; DO NOT EDIT.\npackage api\n",
			"diagram/model/model.go":           "package model\nimport _ \"goa.design/model/dsl\"\n",
			"diagram/design.json":              "{}",
			"docs/design/index.md":             "# Orders\n",
			"eval/go.mod":                      "module example.com/orders/eval\n\ngo 1.24\n",
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaGoldenPath, insp.Class)
		assert.Equal(t, []string{"api"}, insp.Goa.ServiceDesignKeys)
		assert.True(t, insp.GoldenPath.HasStories)
		assert.True(t, insp.GoldenPath.HasDiagramModel)
		assert.True(t, insp.GoldenPath.HasDiagramJSON)
		assert.True(t, insp.GoldenPath.HasDesignDocs)
		assert.True(t, insp.GoldenPath.HasEvalModule)
		assert.True(t, insp.GoldenPath.HasGeneratedServiceWiring)
		assert.Empty(t, insp.GoldenPath.MissingAssets)
		assert.False(t, insp.HasFinding(FindingMissingGoldenPathAssets))
		assert.False(t, insp.HasFinding(FindingCustomServiceWiring))
	})

	t.Run("polyglot golden path preserves non-go services and reports missing assets", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":                           "module example.com/platform\n\ngo 1.24\n",
			"design/design.go":                 "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"platform\", func() {})\n",
			"services/api/design/design.go":    "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"api\", func() {})\n",
			"services/api/service.go":          "package api\n",
			"services/api/cmd/api/main.go":     "package main\nfunc main() {}\n",
			"services/executor/pyproject.toml": "[project]\nname = \"executor\"\n",
			"services/executor/runner.py":      "print('ok')\n",
			"services/legacyworker/worker.go":  "package legacyworker\n",
			"ui/package.json":                  `{"name":"platform-ui"}`,
			".agents/package.json":             `{"name":"tooling"}`,
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaGoldenPath, insp.Class)
		assert.Equal(t, []string{"api"}, insp.Goa.ServiceDesignKeys)
		assert.Equal(t, []string{"executor"}, insp.Backend.NonGoServices)
		assert.Equal(t, []string{"legacyworker"}, insp.Backend.UnadoptedGoServices)
		assert.Equal(t, []string{"ui"}, insp.Backend.NonGoSiblings)
		assert.Empty(t, insp.NonGoEcosystems)
		assert.False(t, insp.GoldenPath.HasGeneratedServiceWiring)
		assert.True(t, insp.HasFinding(FindingMissingGoldenPathAssets))
		assert.True(t, insp.HasFinding(FindingCustomServiceWiring))
		unadopted, ok := insp.FindingByCode(FindingUnadoptedGoServices)
		require.True(t, ok)
		assert.Equal(t, SeverityWarning, unadopted.Severity)
	})
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o750))
		require.NoError(t, os.WriteFile(abs, []byte(content), 0o600))
	}
}

func initGitCommit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test Author"},
		{"config", "user.email", "test@example.com"},
		{"add", "-A"},
		{"commit", "-m", "initial commit"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v failed: %s", args, string(out))
	}
}
