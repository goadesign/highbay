// This file tests deterministic repository classification, readiness findings,
// and bounded scan safety across Go and non-Go workspace layouts.
package repoclass

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		assert.Contains(t, insp.Findings, ReadinessFinding{
			Code:     FindingExistingGitHeadOnNew,
			Severity: SeverityInfo,
			Title:    "Start from the existing files",
			Detail:   "Highbay adds the starter to your current branch and keeps your existing commits.",
		})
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

	t.Run("unreadable submodule cannot hide working changes", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			".gitmodules": "[submodule \"lib\"]\n path = lib\n ignore = all\n",
		})
		initGitCommit(t, dir)
		cmd := exec.CommandContext(t.Context(), "git", "-C", dir, "update-index", "--add",
			"--cacheinfo", "160000,"+strings.Repeat("1", 40)+",lib")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		writeFiles(t, dir, map[string]string{
			"lib/.git": "gitdir: ../missing\n",
			"go.mod":   "module example.com/fresh\n",
		})
		_, err = Inspect(t.Context(), dir)
		require.ErrorContains(t, err, "git status")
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

	t.Run("nested service module main over 1 KB keeps full read for serving signal", func(t *testing.T) {
		dir := t.TempDir()
		mainSrc := "package main\n\nimport \"net/http\"\n\n" +
			strings.Repeat("// padding comment line to push ListenAndServe past 1024 bytes\n", 25) +
			"func main() { _ = http.ListenAndServe(\":8080\", nil) }\n"
		writeFiles(t, dir, map[string]string{
			"services/api/go.mod":          "module example.com/services/api\n\ngo 1.24\n",
			"services/api/cmd/api/main.go": mainSrc,
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassNotGo, insp.Class)
		require.Len(t, insp.CandidateModules, 1)
		assert.Equal(t, "services/api", insp.CandidateModules[0].RelDir)
		assert.True(t, insp.CandidateModules[0].HasServingSignal)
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
		f, found := insp.FindingByCode(FindingUnreadableGoMod)
		require.True(t, found)
		assert.Empty(t, f.Paths)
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
		assert.Equal(t, []FindingPath{{Path: "design/design.go", Regular: true}}, f.Paths)
		assert.Contains(t, f.Detail, "expected ')'")
		assert.Contains(t, f.Detail, "For design/design.go, Highbay first reported")
		require.ErrorIs(t, insp.UnsupportedError(), ErrUnsupportedRepository)
		assert.Contains(t, insp.UnsupportedError().Error(), "design/design.go")
	})

	t.Run("working tree keeps both malformed and symlinked Go paths", func(t *testing.T) {
		outside := t.TempDir()
		writeFiles(t, outside, map[string]string{
			"ext.go": "package ext\n",
		})
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"a.go":    "broken package declaration\n",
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
		assert.Equal(t, []FindingPath{
			{Path: "a.go", Regular: true}, {Path: "linked.go", Regular: false},
		}, f.Paths)
		assert.Contains(t, f.Detail, "For a.go, Highbay first reported")
		assert.NotContains(t, f.Detail, "linked.go")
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
		assert.Equal(t, []FindingPath{{Path: "design/design.go", Regular: true}}, f.Paths)
		assert.NotContains(t, f.Detail, "will read them as specification input and migrate")
		assert.Equal(t, []string{"design"}, insp.Goa.LegacyV1V2Packages)
	})
}

func TestInspectGoaOffPathAndReadinessFindings(t *testing.T) {
	// A custom layout may have no misplaced service to point to. Report the
	// expected design locations not found in the committed module.
	for _, tt := range []struct {
		name           string
		designFile     string
		declaration    string
		missingProject bool
		missingService bool
	}{
		{
			name:           "only a service design",
			designFile:     "services/orders/design/service.go",
			declaration:    `Service("orders", func() {})`,
			missingProject: true,
		},
		{
			name:           "API design in another directory",
			designFile:     "api/project.go",
			declaration:    `API("shop", func() {})`,
			missingProject: true,
			missingService: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"go.mod": "module example.com/shop\n\ngo 1.24\n",
				tt.designFile: "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = " +
					tt.declaration + "\n",
			})
			initGitCommit(t, dir)

			insp, err := Inspect(t.Context(), dir)
			require.NoError(t, err)
			assert.Equal(t, SourceCommittedTree, insp.Source)
			assert.Equal(t, ClassGoaOffPath, insp.Class)
			assert.Empty(t, insp.Goa.OutsideServiceDesignPackages)
			project, hasProject := insp.FindingByCode(FindingMissingGoaProjectDesign)
			service, hasService := insp.FindingByCode(FindingMissingGoaServiceDesign)
			assert.Equal(t, tt.missingProject, hasProject)
			assert.Equal(t, tt.missingService, hasService)
			if tt.missingProject {
				assert.Equal(t, SeverityInfo, project.Severity)
				assert.Contains(t, project.Detail, "design/")
			}
			if tt.missingService {
				assert.Equal(t, SeverityInfo, service.Severity)
				assert.Contains(t, service.Detail, "services/<service>/design/")
			}
		})
	}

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
		assert.False(t, insp.HasFinding("third_party_goa_plugin"), "a plugin import alone is not a readiness finding")
		for code, name := range map[FindingCode]string{
			FindingCustomProtocCmd:  "design/design.go",
			FindingUnmarkedGenFiles: "gen/orders/hand.go",
		} {
			finding, found := insp.FindingByCode(code)
			require.True(t, found, "%s", code)
			assert.Equal(t, []FindingPath{{Path: name, Regular: true}}, finding.Paths, "%s", code)
		}
		assert.Equal(t, []string{"gen/orders/hand.go"}, insp.Goa.UnmarkedGenFiles)
		evalFinding, ok := insp.FindingByCode(FindingNonHighbayEvalDir)
		require.True(t, ok)
		assert.Contains(t, evalFinding.Detail, `"example.com/shop/eval"`)
		localRep, ok := insp.FindingByCode(FindingLocalReplace)
		require.True(t, ok)
		assert.Equal(t, SeverityBlocker, localRep.Severity)
		assert.Contains(t, localRep.Detail, "example.com/shared => ../shared")
		assert.Equal(t, []FindingPath{{Path: "go.mod", Regular: true}}, localRep.Paths)
	})

	t.Run("in-module replacement and independent modules leave the root eligible", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":                 "module example.com/root\n\ngo 1.24\n\nreplace example.com/shared => ./shared\n",
			"cmd/api/main.go":        "package main\nimport \"net/http\"\nfunc main() { _ = http.ListenAndServe(\":8080\", nil) }\n",
			"shared/go.mod":          "module example.com/shared\n\ngo 1.24\n",
			"shared/contract.go":     "package shared\n",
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
		assert.False(t, insp.HasFinding(FindingLocalReplace))
		assert.False(t, insp.HasFinding(FindingCode("nested_go_modules")))
	})

	t.Run("workspace files share the path origin of the scanned tree", func(t *testing.T) {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"go.work":                  "go 1.24\n\nuse ./backend\n",
			"go.work.sum":              "",
			"backend/go.work":          "go 1.24\n\nuse .\n",
			"backend/go.work.sum":      "",
			"backend/go.mod":           "module example.com/backend\n\ngo 1.24\n",
			"backend/design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"backend\", func() {})\nvar _ = Service(\"api\", func() {})\n",
		})
		module := filepath.Join(root, "backend")
		init := exec.CommandContext(t.Context(), "git", "-C", root, "init", "-b", "main")
		out, err := init.CombinedOutput()
		require.NoError(t, err, "%s", out)

		working, err := Inspect(t.Context(), module)
		require.NoError(t, err)
		assert.Equal(t, SourceWorkingTree, working.Source)
		assert.Equal(t, "backend", working.ModulePrefix)
		assert.True(t, working.HasFinding(FindingNoGitHead))
		require.NotNil(t, working.Module)
		assert.Equal(t, []string{"go.work", "go.work.sum"}, working.Module.GoWorkPaths)

		initGitCommit(t, root)
		writeFiles(t, root, map[string]string{"backend/local/go.work": "go 1.24\n"})
		insp, err := Inspect(t.Context(), module)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, insp.Class)
		assert.Equal(t, "backend", insp.ModulePrefix)
		assert.Equal(t, SourceCommittedTree, insp.Source)
		require.NotNil(t, insp.Module)
		paths := []string{"backend/go.work", "backend/go.work.sum", "go.work", "go.work.sum"}
		assert.Equal(t, paths, insp.Module.GoWorkPaths)
		finding, ok := insp.FindingByCode(FindingGoWorkPresent)
		require.True(t, ok)
		assert.Equal(t, []FindingPath{
			{Path: "backend/go.work", Regular: true}, {Path: "backend/go.work.sum", Regular: true},
			{Path: "go.work", Regular: true}, {Path: "go.work.sum", Regular: true},
		}, finding.Paths)
		assert.NotContains(t, finding.Detail, "backend/go.work")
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
		assert.False(t, insp.HasFinding(FindingMissingGoaProjectDesign))
		assert.False(t, insp.HasFinding(FindingMissingGoaServiceDesign))
	})
}

// TestInspectDesignOnlyGoa distinguishes a new design from a repository
// that already has local or generated service code wherever it is built.
func TestInspectDesignOnlyGoa(t *testing.T) {
	const api = "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"shop\", func() {})\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  Class
	}{
		{name: "root API", want: ClassGoaGoldenPath},
		{
			name: "nested service module",
			files: map[string]string{
				"services/orders/go.mod":            "module example.com/orders\n\ngo 1.24\n",
				"services/orders/design/service.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"orders\", func() {})\n",
			},
			want: ClassGoaOffPath,
		},
		{
			name: "imported service with generated code",
			files: map[string]string{
				"design/project.go":     "package design\nimport (\n_ \"example.com/orders/design\"\n. \"goa.design/goa/v3/dsl\"\n)\nvar _ = API(\"shop\", func() {})\n",
				"gen/orders/service.go": "// Code generated by Goa. DO NOT EDIT.\npackage orders\n",
			},
			want: ClassGoaOffPath,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"go.mod":            "module example.com/shop\n\ngo 1.24\n",
				"design/project.go": api,
			})
			writeFiles(t, dir, tc.files)
			before, err := Inspect(t.Context(), dir)
			require.NoError(t, err)
			assert.Equal(t, tc.want, before.Class)
			initGitCommit(t, dir)
			after, err := Inspect(t.Context(), dir)
			require.NoError(t, err)
			assert.Equal(t, tc.want, after.Class)
			if tc.want == ClassGoaGoldenPath {
				assert.False(t, after.HasFinding(FindingMissingGoaServiceDesign))
				assert.NotContains(t, after.GoldenPath.MissingAssets, "eval/go.mod (or highbay verification set)")
			}
		})
	}
}

func TestInspectGoaGoldenPath(t *testing.T) {
	t.Run("complete golden path system has zero missing assets", func(t *testing.T) {
		for _, tc := range []struct {
			name, module, evalModule string
		}{
			{name: "ordinary module", module: "example.com/orders", evalModule: "example.com/orders/eval"},
			{name: "gopkg.in module", module: "gopkg.in/shop.v2", evalModule: "gopkg.in/shop.v2/eval.v0"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writeFiles(t, dir, map[string]string{
					"go.mod":                           "module " + tc.module + "\n\ngo 1.24\n\nrequire goa.design/goa/v3 v3.36.0\n",
					"design/design.go":                 "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"orders\", func() {})\n",
					"design/stories/orders.go":         "package stories\nimport _ \"github.com/goadesign/highbay/story/dsl\"\n",
					"services/api/design/design.go":    "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"api\", func() {})\n",
					"services/api/dependencies_gen.go": "// Code generated by highbay; DO NOT EDIT.\npackage api\n",
					"diagram/model/model.go":           "package model\nimport _ \"goa.design/model/dsl\"\n",
					"diagram/design.json":              "{}",
					"docs/design/index.md":             "# Orders\n",
					"eval/go.mod":                      "module " + tc.evalModule + "\n\ngo 1.24\n",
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
				assert.False(t, insp.GoldenPath.HasNonHighbayEvalDir)
				assert.False(t, insp.HasFinding(FindingNonHighbayEvalDir))
				assert.Empty(t, insp.GoldenPath.MissingAssets)
				assert.False(t, insp.HasFinding(FindingMissingGoldenPathAssets))
			})
		}
	})

	t.Run("polyglot golden path keeps its class and reports missing assets", func(t *testing.T) {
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
		assert.Equal(t, []string{"ui"}, insp.Backend.NonGoSiblings)
		assert.Empty(t, insp.NonGoEcosystems)
		assert.True(t, insp.HasFinding(FindingMissingGoldenPathAssets))
		missing, ok := insp.FindingByCode(FindingMissingGoldenPathAssets)
		require.True(t, ok)
		assert.Equal(t, "Missing Golden Path assets", missing.Title)
		assert.Contains(t, missing.Detail, "diagram/design.json")
		assert.Contains(t, missing.Detail, "eval/go.mod (or highbay verification set)")
		assert.NotEmpty(t, insp.GoldenPath.MissingAssets)
		for _, finding := range insp.Findings {
			assert.NotEqual(t, "custom_service_wiring", string(finding.Code))
		}
	})

	t.Run("large generated gen files stay complete in committed and working trees", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxFileBytes = 4096
		largeGen := "// Code generated by goa, DO NOT EDIT.\npackage orders\n" + strings.Repeat("// padding\n", 600)
		largeUnmarked := "package custom\n" + strings.Repeat("// handwritten\n", 600)

		for _, committed := range []bool{true, false} {
			name := "working_tree"
			if committed {
				name = "committed_tree"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				writeFiles(t, dir, map[string]string{
					"go.mod":                           "module example.com/orders\n\ngo 1.24\n",
					"design/design.go":                 "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"orders\", func() {})\n",
					"services/orders/design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = Service(\"orders\", func() {})\n",
					"gen/orders/service.go":            largeGen,
					"gen/orders/custom.go":             largeUnmarked,
				})
				if committed {
					initGitCommit(t, dir)
				}

				insp, err := InspectWithLimits(t.Context(), dir, limits)
				require.NoError(t, err)
				assert.True(t, insp.ScanComplete)
				assert.Equal(t, ClassGoaGoldenPath, insp.Class)
				assert.False(t, insp.HasFinding(FindingUnreadableGoFile))
				assert.Equal(t, []string{"gen/orders/custom.go"}, insp.Goa.UnmarkedGenFiles)
			})
		}
	})

	t.Run("root design annotating declared services stays golden path while adding methods stays off path", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"pkg/names/services.go": `package names
const OrderProcessor = "order_processor"
`,
			"design/design.go": `package design
import (
	_ "example.com/orders/services/orders/design"
	_ "example.com/orders/services/order-processor/design"
	. "goa.design/goa/v3/dsl"
	modeldsl "goa.design/plugins/v3/model/dsl"
)
var _ = API("orders", func() {})
var _ = Service("orders", func() { Meta("model:container", "Orders") })
var _ = Service("order_processor", func() { modeldsl.ModelContainer("Order Processor") })
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
			"services/order-processor/design/design.go": `package design
import (
	"example.com/orders/pkg/names"
	. "goa.design/goa/v3/dsl"
)
var _ = Service(names.OrderProcessor, func() {
	Method("run", func() {})
})
`,
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaGoldenPath, insp.Class)
		assert.Equal(t, []string{"order-processor", "orders"}, insp.Goa.ServiceDesignKeys)
		assert.Empty(t, insp.Goa.OutsideServiceDesignPackages)

		// A directory key alone must not authorize a root Service annotation when
		// services/orders/design actually declares Service("ledger", ...).
		dirWrongName := t.TempDir()
		writeFiles(t, dirWrongName, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"design/design.go": `package design
import (
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
var _ = API("orders", func() {})
var _ = Service("orders", func() { Description("Different service than ledger") })
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("ledger", func() {
	Method("post", func() {})
})
`,
		})
		initGitCommit(t, dirWrongName)

		inspWrongName, err := Inspect(t.Context(), dirWrongName)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspWrongName.Class)
		assert.Equal(t, []string{"design"}, inspWrongName.Goa.OutsideServiceDesignPackages)

		// Adding a contract method in root design/ is an off-path service definition.
		dirWithMethod := t.TempDir()
		writeFiles(t, dirWithMethod, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"design/design.go": `package design
import (
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
var _ = API("orders", func() {})
var _ = Service("orders", func() {
	Method("extra", func() {})
})
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
		})
		initGitCommit(t, dirWithMethod)

		inspWithMethod, err := Inspect(t.Context(), dirWithMethod)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspWithMethod.Class)
		assert.Equal(t, []string{"design"}, inspWithMethod.Goa.OutsideServiceDesignPackages)

		// Calling an uninspected helper inside root design/ Service(...) stays
		// off-path even when the model DSL is dot-imported.
		dirWithHelper := t.TempDir()
		writeFiles(t, dirWithHelper, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"design/design.go": `package design
import (
	_ "example.com/orders/services/orders/design"
	goadsl "goa.design/goa/v3/dsl"
	. "goa.design/plugins/v3/model/dsl"
)
func attachRoutes() { goadsl.Method("extra", func() {}) }
var _ = goadsl.API("orders", func() {})
var _ = goadsl.Service("orders", func() { attachRoutes() })
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
		})
		initGitCommit(t, dirWithHelper)

		inspWithHelper, err := Inspect(t.Context(), dirWithHelper)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspWithHelper.Class)
		assert.Equal(t, []string{"design"}, inspWithHelper.Goa.OutsideServiceDesignPackages)

		// Shadowed local const inside init() must not resolve to the package-level const.
		dirShadowed := t.TempDir()
		writeFiles(t, dirShadowed, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"design/design.go": `package design
import (
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
const serviceName = "orders"
var _ = API("orders", func() {})
func init() {
	const serviceName = "other"
	_ = Service(serviceName, func() { Description("Shadowed service") })
}
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
		})
		initGitCommit(t, dirShadowed)

		inspShadowed, err := Inspect(t.Context(), dirShadowed)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspShadowed.Class)
		assert.Equal(t, []string{"design"}, inspShadowed.Goa.OutsideServiceDesignPackages)

		// Conflicting package constants across build-tagged files stay unresolved
		// (off-path). a.go holds the matching value first so dropping the conflict
		// check would falsely classify as Golden Path.
		dirConflictingConst := t.TempDir()
		writeFiles(t, dirConflictingConst, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"pkg/names/a.go": `//go:build linux

package names

const ServiceOrder = "orders"
`,
			"pkg/names/b.go": `//go:build darwin

package names

const ServiceOrder = "other"
`,
			"design/design.go": `package design
import (
	"example.com/orders/pkg/names"
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
var _ = API("orders", func() {})
var _ = Service(names.ServiceOrder, func() { Description("Ambiguous target") })
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
		})
		initGitCommit(t, dirConflictingConst)

		inspConflicting, err := Inspect(t.Context(), dirConflictingConst)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspConflicting.Class)
		assert.Equal(t, []string{"design"}, inspConflicting.Goa.OutsideServiceDesignPackages)

		// A var colliding with a build-tagged const of the same name stays unresolved.
		dirVarCollision := t.TempDir()
		writeFiles(t, dirVarCollision, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"pkg/names/a.go": `//go:build linux

package names

const ServiceOrder = "orders"
`,
			"pkg/names/b.go": `//go:build darwin

package names

var ServiceOrder = "orders"
`,
			"design/design.go": `package design
import (
	"example.com/orders/pkg/names"
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
var _ = API("orders", func() {})
var _ = Service(names.ServiceOrder, func() { Description("Var collision target") })
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
		})
		initGitCommit(t, dirVarCollision)

		inspVarCollision, err := Inspect(t.Context(), dirVarCollision)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspVarCollision.Class)
		assert.Equal(t, []string{"design"}, inspVarCollision.Goa.OutsideServiceDesignPackages)

		// An unparsable sibling file (syntax error after imports) fails closed for
		// that constants package so a valid constant in a.go is not trusted.
		dirUnparsableConst := t.TempDir()
		writeFiles(t, dirUnparsableConst, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"pkg/names/a.go": `package names

const ServiceOrder = "orders"
`,
			"pkg/names/b.go": `package names

func broken( {
`,
			"design/design.go": `package design
import (
	"example.com/orders/pkg/names"
	_ "example.com/orders/services/orders/design"
	. "goa.design/goa/v3/dsl"
)
var _ = API("orders", func() {})
var _ = Service(names.ServiceOrder, func() { Description("Unparsable sibling") })
`,
			"services/orders/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("create", func() {})
})
`,
		})
		initGitCommit(t, dirUnparsableConst)

		inspUnparsable, err := Inspect(t.Context(), dirUnparsableConst)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaOffPath, inspUnparsable.Class)
		assert.Equal(t, []string{"design"}, inspUnparsable.Goa.OutsideServiceDesignPackages)
	})

	t.Run("non-goa Service call in a file with aliased goa dsl import is ignored", func(t *testing.T) {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
			"design/design.go": `package design
import (
	goadsl "goa.design/goa/v3/dsl"
)
type helper struct{}
func (helper) Service(string) {}
var _ = goadsl.API("orders", func() {})
func init() { helper{}.Service("not-a-goa-service") }
`,
			"services/orders/design/design.go": `package design
import goadsl "goa.design/goa/v3/dsl"
var _ = goadsl.Service("orders", func() {})
`,
		})
		initGitCommit(t, dir)

		insp, err := Inspect(t.Context(), dir)
		require.NoError(t, err)
		assert.Equal(t, ClassGoaGoldenPath, insp.Class)
		assert.Empty(t, insp.Goa.OutsideServiceDesignPackages)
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
