// These tests replay design changes through real draft, Git and storage owners.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/mod/modfile"
)

const updateDesignFile = "design/design.go"

// draftUpdateFixture owns only test files and real Git commits. Saved cards
// are explicit storage fixtures, not claims of a native evaluator journey.
type draftUpdateFixture struct {
	t         *testing.T
	cp        *ControlPlane
	dir       string
	branch    string
	candidate string
	// candidateOutside is the user's live text already incorporated in R.
	candidateOutside string
	saves            int
}

type cachedDraftRepo struct {
	once    sync.Once
	branch  string
	entries []cachedFixtureTreeEntry
	err     error
}

var draftUpdateRepoTrees sync.Map

// TestUpdateDraftOpensAProjectWithoutEmbeddedFiles checks the first update
// compares the newly saved provenance to the same values after reading it.
func TestUpdateDraftOpensAProjectWithoutEmbeddedFiles(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	writeWorkspaceFiles(t, project, validWorkspaceStub("package design\n"))
	productionBuildGit(t, project, "init", "--initial-branch=main")
	productionBuildGit(t, project, "add", "go.mod", "go.sum", "design")
	productionBuildGit(t, project, "commit", "-m", "Add a design")
	cp := newControlPlane(t, Options{WorkspaceDir: project})

	result, err := cp.UpdateDraft(asCaller("alice@example.com", CallerGuide))
	require.NoError(t, err)
	assert.Empty(t, result.ToCorrect)
	assert.FileExists(t, filepath.Join(result.DraftFolder, "design", "design.go"))
}

// TestUpdateDraftKeepsImportedProjectPackagesReadOnly opens an existing
// design without copying its imported Go package into the guide's draft.
func TestUpdateDraftKeepsImportedProjectPackagesReadOnly(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	files := validWorkspaceStub("package design\n\nimport _ \"example.com/shop/internal/limits\"\n")
	files["go.mod"] = "module example.com/shop\n\ngo 1.27.3\n"
	files["internal/limits/limits.go"] = "package limits\n"
	writeWorkspaceFiles(t, project, files)
	productionBuildGit(t, project, "init", "--initial-branch=main")
	productionBuildGit(t, project, "add", "go.mod", "go.sum", "design", "internal/limits/limits.go")
	productionBuildGit(t, project, "commit", "-m", "Add a design using a project package")
	cp := newControlPlane(t, Options{WorkspaceDir: project})

	result, err := cp.UpdateDraft(asCaller("alice@example.com", CallerGuide))
	require.NoError(t, err)
	assert.Empty(t, result.ToCorrect)
	assert.FileExists(t, filepath.Join(result.DraftFolder, "design", "design.go"))
	assert.NoDirExists(t, filepath.Join(result.DraftFolder, "internal", "limits"))
}

// TestUpdateDraftKeepsProjectModuleChanges requires committed manifest edits
// before advancing the draft basis, and keeps the draft's own requirement,
// tool and newer Go version.
func TestUpdateDraftKeepsProjectModuleChanges(t *testing.T) {
	t.Parallel()
	const originalMod = "// Deprecated: Use the old store.\nmodule example.com/shop\n\ngo 1.27.2\n\ntoolchain go1.27.2\n\n" +
		"godebug asynctimerchan=0\n\ngodebug panicnil=1\n\nrequire (\n" +
		"\texample.com/alpha v1.0.0\n)\n" +
		"\nexclude example.com/old v1.0.0\n\nretract v1.0.0\n\nretract v1.5.0 // Wrong totals.\n\ntool example.com/oldtool\n\nignore ./old\n"
	const added = "exclude example.com/current v1.0.0"
	const removed = "exclude example.com/old v1.0.0"
	directives := strings.NewReplacer(
		removed, added,
		"go 1.27.2", "go 1.27.3",
		"toolchain go1.27.2", "toolchain go1.28.0-corp",
		"godebug asynctimerchan=0", "godebug asynctimerchan=1",
		"godebug panicnil=1\n", "",
		"godebug panicnil=0\n", "",
		"retract v1.0.0", "retract [v1.0.0, v1.1.0]",
		"// Wrong totals.", "// Wrong refund totals.",
		"// Deprecated: Use the old store.", "// Deprecated: Use the new store.",
		"tool example.com/oldtool", "tool example.com/newtool",
		"ignore ./old", "ignore ./current",
	)
	repo := realTempDir(t)
	files := validWorkspaceStub("package design\n")
	files["go.mod"] = originalMod
	writeWorkspaceFiles(t, repo, files)
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--", "go.mod", "go.sum", "design")
	productionBuildGit(t, repo, "commit", "-m", "Save the original module")
	before := productionBuildGit(t, repo, "rev-parse", "HEAD")
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	guide := asCaller(cp.team.Owner, CallerGuide)
	start, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, start.ToCorrect)

	projectMod := strings.Replace(originalMod, "alpha v1.0.0", "alpha v1.1.0", 1)
	guideMod := strings.Replace(projectMod, "alpha v1.1.0\n", "alpha v1.1.0\n\texample.com/beta v1.1.0\n", 1)
	// The draft changed a setting the project removes and added its own tool.
	guideMod = strings.Replace(guideMod, "panicnil=1", "panicnil=0", 1) + "\ntool example.com/drafttool\n"
	projectMod = directives.Replace(projectMod)
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": projectMod})
	productionBuildGit(t, repo, "commit", "-m", "Update the project module", "--", "go.mod")
	current := productionBuildGit(t, repo, "rev-parse", "HEAD")
	// A live edit puts the old exclusion back. The committed exclusion
	// change still needs to reach the draft before its basis can advance.
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": strings.Replace(projectMod, added, removed, 1)})
	writeWorkspaceFiles(t, start.DraftFolder, map[string]string{"go.mod": guideMod})

	blocked, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Len(t, blocked.ToCorrect, 1)
	assert.Equal(t, "go.mod", blocked.ToCorrect[0].Path)
	assert.Equal(t, "draft_folder", blocked.ToCorrect[0].Folder)
	for _, required := range []string{
		added, removed, "go 1.27.3", "toolchain go1.28.0-corp", "godebug asynctimerchan=1",
		"retract [v1.0.0, v1.1.0]", "retract v1.0.0", "tool example.com/newtool",
		"tool example.com/oldtool", "ignore ./current", "ignore ./old",
		"godebug panicnil=1", "remove the godebug panicnil=0 line",
		`retract v1.5.0 with reason "Wrong refund totals."`, `module notice "Deprecated: Use the new store."`,
	} {
		assert.Contains(t, blocked.ToCorrect[0].Problem, required)
	}
	assert.NotContains(t, blocked.ToCorrect[0].Problem, "drafttool")
	saved, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Equal(t, before, saved.snapshot().projectCommit())
	draftPath := filepath.Join(start.DraftFolder, "go.mod")
	bytesBefore, err := os.ReadFile(draftPath)
	require.NoError(t, err)
	assert.Equal(t, guideMod, string(bytesBefore))

	// The draft may need a newer Go version than the one the project committed.
	guideMod = strings.Replace(directives.Replace(guideMod), "go 1.27.3", "go 1.28.0", 1)
	writeWorkspaceFiles(t, start.DraftFolder, map[string]string{"go.mod": guideMod})
	updated, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, updated.ToCorrect, "the draft's own requirement, tool and newer Go version can coexist with the project change")
	saved, _, err = cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Equal(t, current, saved.snapshot().projectCommit())
	bytesAfter, err := os.ReadFile(draftPath)
	require.NoError(t, err)
	assert.Equal(t, guideMod, string(bytesAfter), "UpdateDraft leaves manifest edits in the draft")
}

// TestUpdateDraftLeavesUnloadableToolchainToOwner verifies that an owner
// decision keeps the starting basis until the project and draft can agree.
func TestUpdateDraftLeavesUnloadableToolchainToOwner(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		beforeGo, projectGo, draftGo string
		previousToolchain, toolchain string
		choice, effect               string
	}{
		"default": {
			beforeGo: "1.27.3", projectGo: "1.27.3", draftGo: "1.27.3", toolchain: "default",
			choice: "a standard toolchain newer than go 1.27.3", effect: "can allow Go to switch toolchains",
		},
		"same language version": {
			beforeGo: "1.27", projectGo: "1.27", draftGo: "1.27", toolchain: "go1.27",
			choice: "a standard toolchain newer than go 1.27",
		},
		"older language version": {
			beforeGo: "1.27.3", projectGo: "1.27.3", draftGo: "1.27.3", toolchain: "go1.27",
			choice: "a standard toolchain newer than go 1.27.3", effect: "deleting the line keeps the current selection",
		},
		"older custom version": {
			beforeGo: "1.27.3", projectGo: "1.27.3", draftGo: "1.27.3", toolchain: "go1.27.2-corp",
			choice: "a custom toolchain for go 1.27.3 or newer", effect: "deleting the line keeps the current selection",
		},
		"project raises Go with a retained custom line": {
			beforeGo: "1.27.2", projectGo: "1.27.3", draftGo: "1.27.2",
			previousToolchain: "go1.27.2-corp", toolchain: "go1.27.2-corp",
			choice: "a custom toolchain for go 1.27.3 or newer", effect: "Use at least go 1.27.3 in the draft.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			module := func(goVersion, toolchain string) string {
				text := "module example.com/shop\n\ngo " + goVersion + "\n"
				if toolchain != "" {
					text += "\ntoolchain " + toolchain + "\n"
				}
				return text
			}
			repo := realTempDir(t)
			files := validWorkspaceStub("package design\n")
			files["go.mod"] = module(test.beforeGo, test.previousToolchain)
			writeWorkspaceFiles(t, repo, files)
			productionBuildGit(t, repo, "init", "--initial-branch=main")
			productionBuildGit(t, repo, "add", "--", "go.mod", "go.sum", "design")
			productionBuildGit(t, repo, "commit", "-m", "Save the module")
			original := productionBuildGit(t, repo, "rev-parse", "HEAD")
			cp := newControlPlane(t, Options{WorkspaceDir: repo})
			guide := asCaller(cp.team.Owner, CallerGuide)
			start, err := cp.UpdateDraft(guide)
			require.NoError(t, err)
			require.Empty(t, start.ToCorrect)
			commit := func(text string) string {
				writeWorkspaceFiles(t, repo, map[string]string{"go.mod": text})
				productionBuildGit(t, repo, "commit", "-m", "Choose a toolchain", "--", "go.mod")
				return productionBuildGit(t, repo, "rev-parse", "HEAD")
			}
			basis := func() string {
				cp.draftMu.Lock()
				defer cp.draftMu.Unlock()
				list, found, err := cp.cards.loadMadeFrom()
				require.NoError(t, err)
				require.True(t, found)
				return list.snapshot().projectCommit()
			}

			commit(module(test.projectGo, test.toolchain))
			for _, toolchain := range []string{"", test.toolchain} {
				writeWorkspaceFiles(t, start.DraftFolder, map[string]string{"go.mod": module(test.draftGo, toolchain)})
				blocked, err := cp.UpdateDraft(guide)
				require.NoError(t, err)
				if assert.Len(t, blocked.ToCorrect, 1) {
					correction := blocked.ToCorrect[0]
					assert.Equal(t, "project_folder", correction.Folder)
					assert.Contains(t, correction.Problem, "toolchain "+test.toolchain+", which the design check can't load")
					assert.Contains(t, correction.Problem, test.choice)
					assert.Contains(t, correction.Problem, "remove any copy of a deleted line from the draft")
					if test.effect != "" {
						assert.Contains(t, correction.Problem, test.effect)
					}
				}
				assert.Equal(t, original, basis())
			}

			removed := commit(module(test.projectGo, ""))
			writeWorkspaceFiles(t, start.DraftFolder, map[string]string{"go.mod": module(test.projectGo, "")})
			resolved, err := cp.UpdateDraft(guide)
			require.NoError(t, err)
			require.Empty(t, resolved.ToCorrect)
			assert.Equal(t, removed, basis())
		})
	}
}

// TestCommittedModuleProblemsForGoVersions covers the go and toolchain lines,
// which the go command can raise or delete while the guide adds a dependency.
func TestCommittedModuleProblemsForGoVersions(t *testing.T) {
	t.Parallel()
	omit := func(redundant, drafted string) string {
		return "With go 1.27.3, a toolchain " + redundant + " line has no effect and the design check can't load it. " +
			"Remove the toolchain " + drafted + " line from the draft; don't replace it."
	}
	for name, test := range map[string]struct {
		before, after, draft string
		want                 []string
	}{
		"draft keeps the version the project lowered": {"go 1.27.3", "go 1.27.0", "go 1.27.3", nil},
		"draft raised its version":                    {"go 1.27.0", "go 1.27.2", "go 1.27.3", nil},
		"project removed its version":                 {"go 1.27.3", "", "go 1.27.3", nil},
		"draft is below the project": {
			"go 1.27.0", "go 1.27.3", "go 1.27.0", []string{"Keep the project's go 1.27.3 line in go.mod."},
		},
		"go deleted an older toolchain":  {"go 1.27.0", "go 1.27.0\ntoolchain go1.27.2", "go 1.27.3", nil},
		"go deleted an equal toolchain":  {"go 1.27.0", "go 1.27.0\ntoolchain go1.27.3", "go 1.27.3", nil},
		"unchanged toolchain is ignored": {"toolchain go1.28.0", "toolchain go1.28.0\ngo 1.27.3", "go 1.27.3", nil},
		"project chose the toolchain its go line selects": {
			"go 1.27.3\ntoolchain go1.27.4", "go 1.27.3\ntoolchain go1.27.3", "go 1.27.3\ntoolchain go1.27.4",
			[]string{omit("go1.27.3", "go1.27.4")},
		},
		"project chose an older toolchain": {
			"go 1.27.3\ntoolchain go1.27.4", "go 1.27.3\ntoolchain go1.27.2", "go 1.27.3\ntoolchain go1.27.4",
			[]string{omit("go1.27.2", "go1.27.4")},
		},
		"draft already copied a redundant toolchain": {
			"go 1.27.3\ntoolchain go1.27.4", "go 1.27.3\ntoolchain go1.27.3", "go 1.27.3\ntoolchain go1.27.3",
			[]string{omit("go1.27.3", "go1.27.3")},
		},
		"project raised go to its toolchain": {
			"go 1.27.2\ntoolchain go1.27.3", "go 1.27.3\ntoolchain go1.27.3", "go 1.27.2\ntoolchain go1.27.3",
			[]string{"Keep the project's go 1.27.3 line in go.mod.", omit("go1.27.3", "go1.27.3")},
		},
		"project raised go and added its toolchain": {
			"go 1.27.2", "go 1.27.3\ntoolchain go1.27.3", "go 1.27.2",
			[]string{"Keep the project's go 1.27.3 line in go.mod."},
		},
		"draft at the raised go repeats it": {
			"go 1.27.2", "go 1.27.3", "go 1.27.3\ntoolchain go1.27.3", []string{omit("go1.27.3", "go1.27.3")},
		},
		"project raised go below the draft's own toolchain": {
			"go 1.27.2", "go 1.27.3", "go 1.27.2\ntoolchain go1.27.4",
			[]string{"Keep the project's go 1.27.3 line in go.mod."},
		},
		"toolchain is newer than the draft's go": {
			"go 1.27.2\ntoolchain go1.27.4", "go 1.27.2\ntoolchain go1.27.3", "go 1.27.2\ntoolchain go1.27.4",
			[]string{"Keep the project's toolchain go1.27.3 line in go.mod."},
		},
		"newer toolchain": {
			"go 1.27.3", "go 1.27.3\ntoolchain go1.28.0", "go 1.27.3",
			[]string{"Keep the project's toolchain go1.28.0 line in go.mod."},
		},
		"custom toolchain at the same version": {
			"go 1.27.3", "go 1.27.3\ntoolchain go1.27.3-corp", "go 1.27.3",
			[]string{"Keep the project's toolchain go1.27.3-corp line in go.mod."},
		},
		"unchanged older custom toolchain": {
			"go 1.27.3\ntoolchain go1.27.2-corp", "go 1.27.3\ntoolchain go1.27.2-corp", "go 1.27.3", nil,
		},
		"one of two reasons changed": {
			"retract v1.2.0 // Lost data.\nretract v1.2.0 // Slow.", "retract v1.2.0 // Wrong data.\nretract v1.2.0 // Slow.",
			"retract v1.2.0 // Lost data.\nretract v1.2.0 // Slow.",
			[]string{`Keep the project's retract v1.2.0 with reason "Wrong data.", then retract v1.2.0 with reason "Slow." line in go.mod.`},
		},
		"project removed the default toolchain": {
			"go 1.27.3\ntoolchain default", "go 1.27.3", "go 1.27.3\ntoolchain default",
			[]string{"The project removed its toolchain default line; remove the toolchain default line from the draft."},
		},
	} {
		t.Run(name, func(t *testing.T) {
			parse := func(text string) *modfile.File {
				file, err := modfile.Parse("go.mod", []byte("module example.com/shop\n"+text+"\n"), nil)
				require.NoError(t, err)
				return file
			}
			before, after, draft := parse(test.before), parse(test.after), parse(test.draft)
			assert.Empty(t, committedToolchainProblem(before, after, draft))
			assert.Equal(t, test.want, committedModuleProblems(before, after, draft))
		})
	}
}

// TestUpdateDraftRule5Recovery replays all fourteen corrected-rule cases with
// canonical Go files, real Git history, actual pending writes and UpdateDraft.
func TestUpdateDraftRule5Recovery(t *testing.T) {
	t.Parallel()
	base, guide, user := updateGoTexts(t)
	q := func(s string) string { return strings.Replace(s, `Error("invalid")`, `Error("rejected")`, 1) }
	w := func(s string) string {
		return strings.Replace(s, "Method(\"m76\", func() {\n\t\tResult(Order)\n", "Method(\"m76\", func() {\n\t\tDescription(\"Update an order.\")\n\t\tResult(Order)\n", 1)
	}
	q2 := func(s string) string {
		return strings.Replace(s, "Method(\"m21\", func() {\n\t\tNoSecurity()", "Method(\"m21\", func() {\n\t\tSecurity(JWTAuth)", 1)
	}
	cases := []struct {
		name      string
		guideAdds bool
		plain     bool
		run       func(*draftUpdateFixture)
		want      int
	}{
		{"after file write", false, false, func(f *draftUpdateFixture) { f.stop(true); f.update() }, 1},
		{"plain Go comments after write", false, true, func(f *draftUpdateFixture) {
			f.stop(true)
			before := f.draft()
			f.update()
			assert.Equal(f.t, before, f.draft())
		}, 1},
		{"second uncommitted outside edit", false, false, func(f *draftUpdateFixture) { f.update(); f.project(q(f.projectText())); f.update() }, 1},
		{"before file write", false, false, func(f *draftUpdateFixture) { f.stop(false); f.update() }, 1},
		{"after write then guide edit", false, false, func(f *draftUpdateFixture) {
			f.stop(true)
			f.guide(w(f.draft()))
			r := f.update()
			assert.Len(f.t, r.ToCorrect, 1)
		}, 1},
		{"guide between outside edits", false, false, func(f *draftUpdateFixture) {
			f.update()
			f.guide(w(f.draft()))
			f.project(q(f.projectText()))
			f.update()
		}, 1},
		{"uncommitted revert residual", false, false, func(f *draftUpdateFixture) { f.update(); f.project(base); f.update() }, 1},
		{"committed edit and revert", false, false, func(f *draftUpdateFixture) { f.commit(); f.update(); f.project(base); f.commit(); f.update() }, 0},
		{"remake older saved revision", false, false, func(f *draftUpdateFixture) {
			f.project(base)
			f.save()
			f.project(user)
			f.update()
			f.remake()
			assert.NotContains(f.t, f.draft(), `Method("m92"`)
			f.update()
			f.commit()
		}, 1},
		{"remake from folder", false, false, func(f *draftUpdateFixture) {
			f.project(q(base))
			f.update()
			f.project(q(user))
			f.remake()
			f.guide(w(f.draft()))
			f.project(q2(f.projectText()))
			f.update()
		}, 1},
		{"revert then another edit", false, false, func(f *draftUpdateFixture) { f.update(); f.project(base); f.update(); f.project(q(base)); f.update() }, 0},
		{"build merged then outside edit", true, false, func(f *draftUpdateFixture) {
			f.update()
			f.save()
			f.merge()
			f.update()
			f.project(q(f.projectText()))
			f.update()
		}, 1},
		{"merged build reverted", true, false, func(f *draftUpdateFixture) {
			f.commit()
			f.update()
			f.save()
			prior := f.head()
			f.merge()
			text := gitForLayoutTest(f.t, f.dir, "show", prior+":"+updateDesignFile)
			f.project(text)
			f.commit()
			f.update()
			f.save()
		}, 0},
		{"drop after take", false, false, func(f *draftUpdateFixture) {
			f.project(q(base))
			f.update()
			f.project(user)
			publishDroppedDraftStartForTest(f.t, f.cp)
			f.remake()
			f.guide(w(f.draft()))
			f.project(q2(f.projectText()))
			f.update()
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, d, p := base, guide, user
			marker := `Method("m92"`
			if tc.guideAdds {
				d, p = user, guide
			}
			if tc.plain {
				b = "package design\n\n// A\n// B\n\n// C\n// D\n// E\n"
				d = "package design\n\n// A\n// B\n\n// C2\n// D2\n\n// E\n"
				p = "package design\n\n// A\n\n// B2\n// X\n\n// C\n// D\n// E\n"
				marker = "// X\n"
			}
			f := newDraftUpdateFixture(t, b, b, d)
			f.project(p)
			tc.run(f)
			assert.Equal(t, tc.want, strings.Count(f.draft(), marker))
			assert.NotContains(t, f.draft(), "<<<<<<<", "corrected rows have no accidental remerge")
		})
	}
}

// TestUpdateDraftMainJourneyPairs preserves one added method across all 24
// guide/user pairs; only genuine same-line conflicts are reported.
func TestUpdateDraftMainJourneyPairs(t *testing.T) {
	t.Parallel()
	base, guide, user := updateGoTexts(t)
	edit := func(from, to string) func(string) string {
		return func(s string) string {
			require.Equal(t, 1, strings.Count(s, from))
			return strings.Replace(s, from, to, 1)
		}
	}
	guides := []struct {
		name string
		edit func(string) string
	}{
		{"none", func(s string) string { return s }},
		{"m44 result", edit("HTTP(func() { POST(\"/orders\") })\n\t\tResult(Order)\n\t})", "HTTP(func() { POST(\"/orders\") })\n\t\tResult(OrderView)\n\t})")},
		{"m92 meta", edit("Payload(UpdatePayload)\n\t\tMeta(\"swagger:summary\", \"x\")\n\t})\n\n\tMethod(\"m21\"", "Payload(UpdatePayload)\n\t})\n\n\tMethod(\"m21\"")},
		{"m21 blank", edit("NoSecurity()\n\n\t\tHTTP(func() { GET", "NoSecurity()\n\t\tHTTP(func() { GET")},
		{"adds m50", edit("\tMethod(\"m21\", func() {", "\tMethod(\"m50\", func() {\n\t\tResult(Order)\n\t})\n\n\tMethod(\"m21\", func() {")},
		{"m76", edit("Method(\"m76\", func() {\n\t\tResult(Order)\n", "Method(\"m76\", func() {\n\t\tDescription(\"Update an order.\")\n\t\tResult(Order)\n")},
	}
	users := updateUserEdits(t)
	seed := newDraftUpdateFixture(t, base, base, user)
	seed.project(guide)
	seed.update()
	seed.save()
	seed.merge()
	seedCardsDir := seed.cp.cards.dir
	require.NoError(t, seed.cp.Close())
	seedRepoTree, err := snapshotFixtureTree(seed.dir)
	require.NoError(t, err)
	seedCardsTree, err := snapshotFixtureTree(seedCardsDir)
	require.NoError(t, err)
	var conflicts atomic.Int32
	for _, g := range guides {
		for _, u := range users {
			t.Run(g.name+"/"+u.name, func(t *testing.T) {
				dir := t.TempDir()
				cardsDir := filepath.Join(t.TempDir(), "cards")
				require.NoError(t, materializeFixtureTree(dir, seedRepoTree))
				require.NoError(t, materializeFixtureTree(cardsDir, seedCardsTree))
				if err := os.Remove(filepath.Join(cardsDir, "lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
					require.NoError(t, err)
				}
				cp := newControlPlane(t, Options{WorkspaceDir: dir, CardsDir: cardsDir})
				f := &draftUpdateFixture{
					t:                t,
					cp:               cp,
					dir:              dir,
					branch:           seed.branch,
					candidate:        seed.candidate,
					candidateOutside: seed.candidateOutside,
					saves:            seed.saves,
				}
				f.guide(g.edit(f.draft()))
				f.project(u.edit(f.projectText()))
				r := f.update()
				assert.Equal(t, 1, strings.Count(f.draft(), `Method("m92"`))
				if len(r.ToCorrect) > 0 {
					conflicts.Add(1)
					assert.Contains(t, f.draft(), "<<<<<<<")
				}
			})
		}
	}
	assert.Equal(t, int32(2), conflicts.Load())
}

// TestUpdateDraftCrissCross uses a real side-branch candidate and a user merge,
// so C5 is decided by ancestry rather than by a model's merged-in flag.
func TestUpdateDraftCrissCross(t *testing.T) {
	t.Parallel()
	base, guide, user := updateGoTexts(t)
	for idx, u := range updateUserEdits(t)[1:] {
		t.Run(u.name, func(t *testing.T) {
			t.Parallel()
			subEdit := updateUserEdits(t)[idx+1]
			f := newDraftUpdateFixture(t, base, base, user)
			f.project(guide)
			f.commit()
			f.update()
			f.save()
			f.project(strings.Replace(f.projectText(), `Error("invalid")`, `Error("rejected")`, 1))
			f.commit()
			f.update()
			f.merge()
			f.guide(strings.Replace(f.draft(), "Method(\"m76\", func() {\n\t\tResult(Order)\n", "Method(\"m76\", func() {\n\t\tDescription(\"Guide edit.\")\n\t\tResult(Order)\n", 1))
			f.project(subEdit.edit(f.projectText()))
			r := f.update()
			require.Len(t, r.ToCorrect, 1)
			assert.Equal(t, canonicalUpdateText(t, f.projectText()), f.draft())
			assert.NotContains(t, f.draft(), "<<<<<<<")
			again := f.update()
			assert.Empty(t, again.Taken)
			assert.Empty(t, again.Merged)
			assert.Empty(t, again.ToCorrect)
			f.commit()
			list := f.list()
			assert.NoError(t, checkDesignBase(t.Context(), f.dir, f.head(), &madeFromSnapshot{Start: list.Start, Entries: list.Entries}))
		})
	}
}

// TestUpdateDraftKeepsOriginalFolderIdentity proves that identical later
// Entries/Taken cannot reconstruct the original folder after version re-entry.
func TestUpdateDraftKeepsOriginalFolderIdentity(t *testing.T) {
	t.Parallel()
	v0 := "package design\nvar A=0\nvar B=0\n"
	v1 := "package design\nvar A=1\nvar B=0\n"
	v2 := "package design\nvar A=2\nvar B=0\n"
	v3 := "package design\nvar A=3\nvar B=1\n"
	for _, initial := range []string{v1, v0} {
		t.Run(fmt.Sprint(initial == v1), func(t *testing.T) {
			f := newDraftUpdateFixture(t, v0, initial, initial)
			start := f.list().Start
			f.project(v2)
			f.update()
			f.guide(v1)
			f.save()
			f.project(v3)
			r := f.update()
			if initial == v1 {
				assert.Equal(t, canonicalUpdateText(t, v3), f.draft())
				assert.Empty(t, r.ToCorrect)
			} else {
				assert.NotEmpty(t, r.ToCorrect)
				assert.Contains(t, f.draft(), "<<<<<<<")
			}
			assert.Equal(t, start, f.list().Start)
		})
	}
}

// TestPendingDraftRecoveryKeepsTheOriginalProjectCommit advances HEAD after
// the pending write; completion retains the commit observed before the stop.
func TestPendingDraftRecoveryKeepsTheOriginalProjectCommit(t *testing.T) {
	t.Parallel()
	base, guide, user := updateGoTexts(t)
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			f := newDraftUpdateFixture(t, base, base, guide)
			f.project(user)
			f.commit()
			original := f.head()
			f.stop(after)
			gitForLayoutTest(t, f.dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "Advance HEAD after interrupted take")
			f.update()
			assert.Equal(t, original, f.list().Taken[updateDesignFile].ProjectCommit)
			assert.Nil(t, f.list().Pending)
			assert.Equal(t, 1, strings.Count(f.draft(), `Method("m92"`))
		})
	}
}

// newDraftUpdateFixture commits the base before materializing the actual draft.
func newDraftUpdateFixture(t *testing.T, base, initial, draft string) *draftUpdateFixture {
	t.Helper()
	return newDraftUpdateFixtureWith(t, Options{}, base, initial, draft)
}

// newDraftUpdateFixtureWith is newDraftUpdateFixture for a control plane made
// with opts, whose WorkspaceDir it sets to the fixture's project folder.
func newDraftUpdateFixtureWith(t *testing.T, opts Options, base, initial, draft string) *draftUpdateFixture {
	t.Helper()
	raw, _ := draftUpdateRepoTrees.LoadOrStore(base, &cachedDraftRepo{})
	cached := raw.(*cachedDraftRepo)
	cached.once.Do(func() {
		var tmp string
		tmp, cached.err = os.MkdirTemp("", "highbay-draft-repo-*")
		if cached.err != nil {
			return
		}
		defer os.RemoveAll(tmp)
		for rel, content := range validWorkspaceStub(base) {
			p := filepath.Join(tmp, filepath.FromSlash(rel))
			if cached.err = os.MkdirAll(filepath.Dir(p), 0o755); cached.err != nil {
				return
			}
			if cached.err = os.WriteFile(p, []byte(content), 0o600); cached.err != nil {
				return
			}
		}
		runGit := func(args ...string) (string, error) {
			cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
			cmd.Dir = tmp
			cmd.Env = append(gitread.Environment(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("git %v: %w: %s", args, err, string(out))
			}
			return string(out), nil
		}
		if _, cached.err = runGit("init", "-q"); cached.err != nil {
			return
		}
		for _, kv := range [][2]string{{"maintenance.auto", "false"}, {"gc.auto", "0"}} {
			if _, cached.err = runGit("config", kv[0], kv[1]); cached.err != nil {
				return
			}
		}
		if _, cached.err = runGit("add", "go.mod", "go.sum", updateDesignFile); cached.err != nil {
			return
		}
		if _, cached.err = runGit("commit", "-qm", "Initial design"); cached.err != nil {
			return
		}
		var br string
		if br, cached.err = runGit("symbolic-ref", "--short", "HEAD"); cached.err != nil {
			return
		}
		cached.branch = strings.TrimSpace(br)
		cached.entries, cached.err = snapshotFixtureTree(tmp)
	})
	require.NoError(t, cached.err)
	dir := t.TempDir()
	require.NoError(t, materializeFixtureTree(dir, cached.entries))
	writeWorkspaceFiles(t, dir, map[string]string{updateDesignFile: initial})
	opts.WorkspaceDir = dir
	cp := newControlPlane(t, opts)
	readDraftForTest(t, cp)
	f := &draftUpdateFixture{t: t, cp: cp, dir: dir, branch: cached.branch}
	f.guide(draft)
	return f
}

// update calls the real public owner and returns its result without evaluation.
func (f *draftUpdateFixture) update() *genhighbay.DraftUpdateResult {
	f.t.Helper()
	r, err := f.cp.UpdateDraft(asCaller("alice@example.com", CallerGuide))
	require.NoError(f.t, err)
	return r
}

// project writes only the test-owned project design.
func (f *draftUpdateFixture) project(text string) {
	f.t.Helper()
	writeWorkspaceFiles(f.t, f.dir, map[string]string{updateDesignFile: text})
}

// guide writes only the test-owned draft design.
func (f *draftUpdateFixture) guide(text string) {
	f.t.Helper()
	writeWorkspaceFiles(f.t, filepath.Join(f.dir, draftFolderName), map[string]string{updateDesignFile: text})
}

// draft reads the result including any intentional conflict markers.
func (f *draftUpdateFixture) draft() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, draftFolderName, updateDesignFile))
	require.NoError(f.t, err)
	return string(b)
}

// projectText reads the actual live design supplied to the owner.
func (f *draftUpdateFixture) projectText() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, updateDesignFile))
	require.NoError(f.t, err)
	return string(b)
}

// head returns the real project commit.
func (f *draftUpdateFixture) head() string {
	return strings.TrimSpace(gitForLayoutTest(f.t, f.dir, "rev-parse", "HEAD"))
}

// commit records only this fixture's project design.
func (f *draftUpdateFixture) commit() {
	f.t.Helper()
	gitForLayoutTest(f.t, f.dir, "add", updateDesignFile)
	gitForLayoutTest(f.t, f.dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "Project design edit")
}

// list reads through the real strict provenance store.
func (f *draftUpdateFixture) list() madeFromRecord {
	f.t.Helper()
	f.cp.draftMu.Lock()
	defer f.cp.draftMu.Unlock()
	list, found, err := f.cp.cards.loadMadeFrom()
	require.NoError(f.t, err)
	require.True(f.t, found)
	return list
}

// remake removes only the test-owned draft, then uses real materialization.
func (f *draftUpdateFixture) remake() {
	f.t.Helper()
	require.NoError(f.t, os.RemoveAll(filepath.Join(f.dir, draftFolderName)))
	readDraftForTest(f.t, f.cp)
}

// save authors a complete stored revision through the existing provenance
// writer; it deliberately avoids claiming a native refresh/evaluation.
func (f *draftUpdateFixture) save() {
	f.t.Helper()
	files, history := readDraftForTest(f.t, f.cp)
	source := saveDesignFixture(f.t, f.cp, files)
	snapshot := refreshedSnapshot{files: files, architecture: &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}, madeFrom: cloneMadeFromSnapshot(&history)}
	f.cp.draftMu.Lock()
	f.cp.mu.Lock()
	err := f.cp.recordRefreshedSnapshot(trace.SpanFromContext(context.Background()), snapshot)
	f.cp.mu.Unlock()
	f.cp.draftMu.Unlock()
	require.NoError(f.t, err)
	f.saves++
	id := fmt.Sprintf("revision-%d", f.saves)
	saveProposedCardFixture(f.t, f.cp, "alice@example.com", id, "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
	record := loadMetadataRecord(f.t, f.cp, id)
	record.designCommit = source
	record.architecture = snapshot.architecture
	record.systemEval = evaluationFixture()
	record.madeFrom = snapshot.madeFrom
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, source)
	require.NoError(f.t, err)
	saveMetadataRecord(f.t, f.cp, record)
	// A real candidate side branch makes C5's ancestry observable. Restore
	// the user's branch and uncommitted folder text after authoring it.
	live := f.projectText()
	f.candidateOutside = live
	branch := fmt.Sprintf("fixture-candidate-%d", f.saves)
	gitForLayoutTest(f.t, f.dir, "checkout", "-qb", branch)
	f.project(files[updateDesignFile])
	f.commit()
	f.candidate = branch
	gitForLayoutTest(f.t, f.dir, "checkout", "-q", f.branch)
	f.project(live)
}

// merge uses Git's actual graph and merge result, not a model history flag.
func (f *draftUpdateFixture) merge() {
	f.t.Helper()
	f.commit()
	cmd := exec.Command("git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "core.hooksPath=/dev/null", "merge", "--no-edit", f.candidate)
	cmd.Dir = f.dir
	cmd.Env = append(gitread.Environment(), "GIT_CONFIG_GLOBAL="+os.DevNull)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return
	}
	var exit *exec.ExitError
	require.True(f.t, errors.As(err, &exit), string(output))
	require.Equal(f.t, 1, exit.ExitCode(), string(output))
	// The model's main journey says the user took R. Git can require a
	// resolution on these repeated Goa lines even though R already holds
	// the complete earlier outside edit. Resolve to R only in that case;
	// criss-crosses with a later outside edit must merge without this step.
	current := gitForLayoutTest(f.t, f.dir, "show", "HEAD:"+updateDesignFile)
	require.Equal(f.t, canonicalUpdateText(f.t, f.candidateOutside), canonicalUpdateText(f.t, current))
	resolved := gitForLayoutTest(f.t, f.dir, "show", f.candidate+":"+updateDesignFile)
	f.project(resolved)
	f.commit()
}

// stop writes actual owner-prepared pending state and optionally its atomic
// file replacement, then leaves completion to the public recovery path.
func (f *draftUpdateFixture) stop(after bool) {
	f.t.Helper()
	list := f.list()
	projectRoot, err := os.OpenRoot(f.dir)
	require.NoError(f.t, err)
	defer func() { assert.NoError(f.t, projectRoot.Close()) }()
	draftRoot, err := openDraftFolder(projectRoot, draftFolderName)
	require.NoError(f.t, err)
	defer func() { assert.NoError(f.t, draftRoot.Close()) }()
	draft, err := readDraftUpdateFiles(filepath.Join(f.dir, draftFolderName), draftRoot, "design")
	require.NoError(f.t, err)
	project, err := readDraftUpdateFiles(f.dir, projectRoot, "design")
	require.NoError(f.t, err)
	updates, _, err := f.cp.planDraftUpdates(f.t.Context(), f.dir, f.head(), list, draft, project, "design", nil, &genhighbay.DraftUpdateResult{})
	require.NoError(f.t, err)
	require.NotEmpty(f.t, updates)
	u := updates[0]
	f.cp.draftMu.Lock()
	defer f.cp.draftMu.Unlock()
	if u.pending.OutsideVersion != absentDesignVersion {
		_, err = f.cp.cards.saveDesignVersion(u.outside)
		require.NoError(f.t, err)
	}
	list.Write++
	list.Pending = &u.pending
	require.NoError(f.t, f.cp.cards.saveMadeFrom(list))
	if after {
		require.NoError(f.t, writeUpdatedDraftFile(draftRoot, u.pending.File, u.text, u.pending.Result))
	}
}

// updateGoTexts is the original Go-shaped three-way merge counterexample.
func updateGoTexts(t *testing.T) (string, string, string) {
	t.Helper()
	texts := []string{}
	for _, name := range []string{"base", "draft", "project"} {
		b, err := os.ReadFile(filepath.Join("testdata", "draft_update", name+".go.txt"))
		require.NoError(t, err)
		texts = append(texts, canonicalUpdateText(t, string(b)))
	}
	return texts[0], texts[1], texts[2]
}

// canonicalUpdateText delegates version identity to the production owner.
func canonicalUpdateText(t *testing.T, text string) string {
	t.Helper()
	canonical, err := designversion.Canonical(updateDesignFile, text)
	require.NoError(t, err)
	return canonical
}

// updateUserEdits supplies the four distinct outside edits in the 24-pair proof.
func updateUserEdits(t *testing.T) []struct {
	name string
	edit func(string) string
} {
	edit := func(from, to string) func(string) string {
		return func(s string) string {
			require.Equal(t, 1, strings.Count(s, from))
			return strings.Replace(s, from, to, 1)
		}
	}
	return []struct {
		name string
		edit func(string) string
	}{
		{"m1 error", edit(`Error("invalid")`, `Error("rejected")`)},
		{"m21 security", edit("Method(\"m21\", func() {\n\t\tNoSecurity()", "Method(\"m21\", func() {\n\t\tSecurity(JWTAuth)")},
		{"m44 error", edit("Result(Order)\n\t})\n\n\tMethod(\"m92\"", "Result(Order)\n\t\tError(\"not_found\")\n\t})\n\n\tMethod(\"m92\"")},
		{"m92 description", edit("Method(\"m92\", func() {\n\t\tResult(OrderView)", "Method(\"m92\", func() {\n\t\tDescription(\"x\")\n\t\tResult(OrderView)")},
	}
}
