// This file tests saved diagram arrangements: SaveCurrentDesignLayout writing
// the project's diagram/layout.json, and the layout a change merges.
package controlplane

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestStudioRepositoryHeadAndLayoutSave exercises GetStudioSnapshot on a
// committed 4-layer incidents_v2 repository, saves an arrangement of its
// diagrams, and proposes a change based on the project that has them.
func TestStudioRepositoryHeadAndLayoutSave(t *testing.T) {
	t.Parallel()

	repoDir := copyIncidentsRepo(t)
	cardsDir := filepath.Join(t.TempDir(), "cards")
	team := &teamServiceFixture{}
	cp, err := newControlPlaneFixture(Options{
		CardsDir:      cardsDir,
		WorkspaceDir:  repoDir,
		BuildCacheDir: testmodule.CompilerCache(t),
		Team:          &TeamBinding{Owner: studioOwner, Service: team},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, cp.Close())
	})

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	snap, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "repository_head", snap.SubjectKind)
	require.NotNil(t, snap.HeadCommit)
	assert.Len(t, *snap.HeadCommit, 40)
	assert.NotEmpty(t, snap.Flows)
	assert.NotEmpty(t, snap.Decisions)
	require.NotNil(t, snap.LayoutDigest)
	beforeLayout, err := cp.GetWorkspace(userCtx)
	require.NoError(t, err)
	require.NotNil(t, beforeLayout.CurrentDesignSource)
	assert.EqualValues(t, *snap.HeadCommit, beforeLayout.CurrentDesignSource.Commit)
	assert.Equal(t, snap.HeadVerified, beforeLayout.CurrentDesignSource.Verified)

	// The saved arrangement is in the project folder, the next snapshot shows
	// it, and the workspace tells the page to read that snapshot.
	saved, err := cp.SaveCurrentDesignLayout(userCtx, &genhighbay.SaveCurrentDesignLayoutPayload{
		HeadCommit:     genhighbay.RepositoryCommit(*snap.HeadCommit),
		LayoutDigest:   *snap.LayoutDigest,
		ViewKey:        "containers",
		ViewLayoutJSON: `{"intake":{"x":140,"y":280},"correlator":{"x":560,"y":280}}`,
	})
	require.NoError(t, err)
	withLayout, err := cp.GetWorkspace(userCtx)
	require.NoError(t, err)
	require.NotNil(t, withLayout.CurrentDesignSource)
	assert.Equal(t, beforeLayout.CurrentDesignSource.Commit, withLayout.CurrentDesignSource.Commit)
	assert.NotEqual(t, beforeLayout.CurrentDesignSource.LayoutVersion, withLayout.CurrentDesignSource.LayoutVersion)
	assert.NotEqual(t, beforeLayout.Version, withLayout.Version)
	diskRaw, err := os.ReadFile(filepath.Join(repoDir, "diagram", "layout.json"))
	require.NoError(t, err)
	afterSave, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.JSONEq(t, string(diskRaw), afterSave.LayoutJSON)
	assert.Equal(t, saved.ViewLayoutDigest, afterSave.ViewLayoutDigests["containers"])

	productionBuildGit(t, repoDir, "add", "diagram/layout.json")
	productionBuildGit(t, repoDir, "commit", "-m", "Commit diagram layout")
	headSHA := productionBuildGit(t, repoDir, "rev-parse", "HEAD")

	// An initial Day-2 proposal based on the committed project can change only
	// a service specification and use the evidence from its existing finished flows.
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	_, err = cp.UpdateDraft(guideCtx)
	require.NoError(t, err)
	madeList, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Equal(t, headSHA, madeList.Start.ProjectCommit)

	committedAuthored, _, err := committedDesignAt(userCtx, repoDir, repoDir, "", headSHA)
	require.NoError(t, err)
	goModRaw, err := os.ReadFile(filepath.Join(repoDir, "go.mod"))
	require.NoError(t, err)
	goSumRaw, err := os.ReadFile(filepath.Join(repoDir, "go.sum"))
	require.NoError(t, err)
	day2Authored := make(map[string]string, len(committedAuthored))
	for k, v := range committedAuthored {
		day2Authored[k] = v
	}
	day2Authored["docs/design/commander.md"] += "\nUse one rule to check an expired timeout wherever it is read.\n"
	day2Eval, err := cp.evaluator.EvaluateSystem(userCtx, designeval.SystemSnapshot{Authored: day2Authored, Manifests: map[string]string{
		"go.mod": string(goModRaw),
		"go.sum": string(goSumRaw),
	}})
	require.NoError(t, err)
	encodedDay2, err := designSourceFromModuleSnapshot(day2Authored)
	require.NoError(t, err)

	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	opDay2 := "abababababababababababababababab"
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}: {
			id:             opDay2,
			state:          storyRefreshStateSucceeded,
			evalOutcome:    day2Eval.Outcome,
			snapshotDigest: strings.Repeat("a", 64),
			files:          decodeFixtureDesign(t, encodedDay2, string(goModRaw)),
			designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
			architecture: &savedArchitecture{
				DesignDigest:  strings.Repeat("a", 64),
				SystemName:    "incidents",
				Containers:    []*genhighbay.C4Container{},
				Edges:         []*genhighbay.C4Edge{},
				AgentPolicies: []*genhighbay.AgentPolicy{},
				Tools:         []*genhighbay.ToolContract{},
			},
			systemEval: day2Eval,
			listWrite:  madeList.Write,
			madeFrom: &madeFromSnapshot{
				Start:   madeList.Start,
				Entries: madeList.Entries,
			},
		},
	}
	cp.storyRefreshMu.Unlock()

	day2Card, err := proposeWithBriefFixture(t, cp, guideCtx, "Clarify commander timeout note", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-initial-day2-parity",
		StoryRefreshOpID: &opDay2,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	for _, dec := range day2Eval.Decisions {
		if dec == nil || len(dec.Options) == 0 {
			continue
		}
		_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
			ChangeID:        day2Card.ChangeID,
			RequestRevision: day2Card.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: dec.Key,
				Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(dec.Options[0].Label)),
			}},
		})
		require.NoError(t, err)
	}

	day2Snap, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &day2Card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, day2Snap.Agreement)
	assert.Equal(t, "skeptic_running", day2Snap.Agreement.State)
	assert.Empty(t, day2Snap.ProposalFlowKeys)
	assert.Empty(t, changedFinishedFlowKeys(
		workflowOf(loadMetadataRecord(t, cp, day2Card.ChangeID).baselineEval), workflowOf(day2Eval),
	))

	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        day2Card.ChangeID,
		RequestRevision: day2Card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        day2Card.Examples,
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)

	// When committed HEAD has an uncompilable 4-layer design, ProposeChange from
	// a repaired draft evaluation still succeeds without aborting on HEAD's baseline.
	require.NoError(t, os.WriteFile(
		filepath.Join(repoDir, "design", "stories", "incidents.go"),
		[]byte("package stories\nvar _ = BrokenSymbol\n"),
		0o600,
	))
	productionBuildGit(t, repoDir, "add", "design/stories/incidents.go")
	productionBuildGit(t, repoDir, "commit", "-m", "Simulate broken 4-layer HEAD")
	// Refresh draft provenance on the broken HEAD commit via UpdateDraft after
	// fixing the file in .highbay-draft, or directly inspect loadMadeFrom after UpdateDraft.
	_, err = cp.UpdateDraft(guideCtx)
	require.NoError(t, err)
	brokenHeadList, hasBrokenList, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	require.True(t, hasBrokenList)
	opRepair := "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}] = &storyRefreshOp{
		id:             opRepair,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    day2Eval.Outcome,
		snapshotDigest: strings.Repeat("b", 64),
		files:          decodeFixtureDesign(t, encodedDay2, string(goModRaw)),
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		architecture: &savedArchitecture{
			DesignDigest:  strings.Repeat("b", 64),
			SystemName:    "incidents",
			Containers:    []*genhighbay.C4Container{},
			Edges:         []*genhighbay.C4Edge{},
			AgentPolicies: []*genhighbay.AgentPolicy{},
			Tools:         []*genhighbay.ToolContract{},
		},
		systemEval: day2Eval,
		listWrite:  brokenHeadList.Write,
		madeFrom: &madeFromSnapshot{
			Start:   brokenHeadList.Start,
			Entries: brokenHeadList.Entries,
		},
	}
	cp.storyRefreshMu.Unlock()

	repairCard, err := proposeWithBriefFixture(t, cp, guideCtx, "Repair broken Story DSL at HEAD", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-repair-broken-head",
		StoryRefreshOpID: &opRepair,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	assert.Equal(t, "chg-repair-broken-head", repairCard.ChangeID)
}

// layoutSaveFixture is a committed project whose diagram arrangements a user saves.
type layoutSaveFixture struct {
	// cp serves the project in repo.
	cp *ControlPlane
	// ctx carries the project's user.
	ctx context.Context
	// repo is the project folder and Git repository.
	repo string
	// file is repo's diagram/layout.json.
	file string
}

const (
	// layoutCommitted is the arrangement the fixture's repository commits.
	layoutCommitted = `{"components":{"api":{"x":1,"y":2}},"containers":{"intake":{"x":10,"y":20},"store":{"x":30,"y":40}}}`
	// layoutElsewhere is another program's arrangement of the same diagram.
	layoutElsewhere = `{"containers":{"intake":{"x":555,"y":555}}}`
)

// newLayoutSaveFixture commits a Go module, with layout as its
// diagram/layout.json unless layout is empty.
func newLayoutSaveFixture(t *testing.T, layout string) *layoutSaveFixture {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	f := &layoutSaveFixture{repo: repo, file: filepath.Join(repo, "diagram", "layout.json")}
	require.NoError(t, os.MkdirAll(filepath.Dir(f.file), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/layoutcheck\n\ngo 1.24\n"), 0o600))
	productionBuildGit(t, repo, "init", "-b", "main")
	productionBuildGit(t, repo, "add", "go.mod")
	if layout != "" {
		require.NoError(t, os.WriteFile(f.file, []byte(layout), 0o600))
		productionBuildGit(t, repo, "add", "diagram/layout.json")
	}
	productionBuildGit(t, repo, "commit", "-m", "Initial module")
	cp, err := newControlPlaneFixture(Options{
		CardsDir:     filepath.Join(t.TempDir(), "cards"),
		WorkspaceDir: repo,
		Team:         &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cp.Close()) })
	f.cp = cp
	f.ctx = WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	return f
}

// shown returns the save of one moved element on the diagram a page draws now.
func (f *layoutSaveFixture) shown(t *testing.T) *genhighbay.SaveCurrentDesignLayoutPayload {
	t.Helper()
	dir, dev, ino := f.cp.currentWorkspaceTarget()
	repo, prefix, commit, err := currentProjectCommit(f.ctx, dir)
	require.NoError(t, err)
	_, digest, err := readProjectDiagramLayout(f.ctx, dir, dev, ino, repo, prefix, commit)
	require.NoError(t, err)
	return &genhighbay.SaveCurrentDesignLayoutPayload{
		HeadCommit:     genhighbay.RepositoryCommit(commit),
		LayoutDigest:   digest,
		ViewKey:        "containers",
		ViewLayoutJSON: `{"intake":{"x":120,"y":240}}`,
	}
}

// read returns the project's layout file, or "" when there is none.
func (f *layoutSaveFixture) read(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(f.file)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(raw)
}

// TestSaveCurrentDesignLayout covers the project states a user can save an
// arrangement in. Each save replaces one view and keeps the others.
func TestSaveCurrentDesignLayout(t *testing.T) {
	t.Parallel()
	// A view is saved whole: what it leaves out, the person saw without. A call
	// drawn straight has no entry, so an earlier bend of it must not come back.
	t.Run("the saved view is the one the person saw", func(t *testing.T) {
		t.Parallel()
		f := newLayoutSaveFixture(t, `{
  "components": {"api": {"x": 1, "y": 2}, "e-api_store": [{"x": 3, "y": 4}]},
  "containers": {
    "intake": {"x": 10, "y": 20}, "retired": {"x": 30, "y": 40},
    "e-intake_store": [{"x": 5, "y": 6}], "e-intake_mail-deleted": true, "e-intake_queue": [{"x": 7, "y": 8}]
  }
}`)
		payload := f.shown(t)
		payload.ViewLayoutJSON = `{"intake":{"x":120,"y":240},"e-intake_queue":[{"x":7,"y":8}]}`
		saved, err := f.cp.SaveCurrentDesignLayout(f.ctx, payload)
		require.NoError(t, err)
		assert.JSONEq(t, `{
  "components": {"api": {"x": 1, "y": 2}, "e-api_store": [{"x": 3, "y": 4}]},
  "containers": {"intake": {"x": 120, "y": 240}, "e-intake_queue": [{"x": 7, "y": 8}]}
}`, f.read(t))
		layout, err := decodeStrictRawObject([]byte(f.read(t)))
		require.NoError(t, err)
		digests, err := viewLayoutDigests(layout)
		require.NoError(t, err)
		assert.Equal(t, digests["containers"], saved.ViewLayoutDigest)
	})
	const merged = `{"components":{"api":{"x":1,"y":2}},"containers":{"intake":{"x":120,"y":240}}}`
	cases := []struct {
		name      string
		committed string
		arrange   func(*testing.T, *layoutSaveFixture)
		want      string
	}{
		{name: "the commit has no layout", want: `{"containers":{"intake":{"x":120,"y":240}}}`},
		{name: "the commit has a layout", committed: layoutCommitted, want: merged},
		{
			name:      "the person edited the layout file and other tracked files",
			committed: layoutCommitted,
			arrange: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.WriteFile(f.file, []byte(`{"deploy":{"node":{"x":5,"y":6}}}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(f.repo, "go.mod"), []byte("module example.com/edited\n"), 0o600))
			},
			want: `{"containers":{"intake":{"x":120,"y":240}},"deploy":{"node":{"x":5,"y":6}}}`,
		},
		{
			name: "an uncommitted layout already exists",
			arrange: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.WriteFile(f.file, []byte(layoutCommitted), 0o600))
			},
			want: merged,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLayoutSaveFixture(t, tc.committed)
			if tc.arrange != nil {
				tc.arrange(t, f)
			}
			head := productionBuildGit(t, f.repo, "rev-parse", "HEAD")

			first := f.shown(t)
			saved, err := f.cp.SaveCurrentDesignLayout(f.ctx, first)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, f.read(t))
			layout, err := decodeStrictRawObject([]byte(f.read(t)))
			require.NoError(t, err)
			digests, err := viewLayoutDigests(layout)
			require.NoError(t, err)
			assert.Equal(t, digests["containers"], saved.ViewLayoutDigest)

			// Moving an element again needs no commit in between, and the page
			// has to draw the saved file first.
			_, err = f.cp.SaveCurrentDesignLayout(f.ctx, first)
			assertServiceError(t, err, "conflict")
			assert.JSONEq(t, tc.want, f.read(t))
			second := f.shown(t)
			second.ViewLayoutJSON = `{"intake":{"x":7,"y":8}}`
			_, err = f.cp.SaveCurrentDesignLayout(f.ctx, second)
			require.NoError(t, err)
			assert.JSONEq(t, strings.Replace(tc.want, `{"x":120,"y":240}`, `{"x":7,"y":8}`, 1), f.read(t))
			assert.Equal(t, head, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
			entries, err := os.ReadDir(filepath.Dir(f.file))
			require.NoError(t, err)
			assert.Len(t, entries, 1)
		})
	}
}

// TestSaveCurrentDesignLayoutRefuses covers the project states in which a save
// would lose someone's work or could not be committed. Nothing is written.
func TestSaveCurrentDesignLayoutRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		committed string
		// before prepares the project the page draws.
		before func(*testing.T, *layoutSaveFixture)
		// after changes the project once the page has drawn it.
		after func(*testing.T, *layoutSaveFixture)
		// edit changes the request.
		edit    func(*genhighbay.SaveCurrentDesignLayoutPayload)
		want    string
		message string
	}{
		{
			name:      "the project moved to a commit with the same layout",
			committed: layoutCommitted,
			after: func(t *testing.T, f *layoutSaveFixture) {
				productionBuildGit(t, f.repo, "commit", "--allow-empty", "-m", "Next commit")
			},
			want: "conflict", message: "moved to another commit",
		},
		{
			name:      "the layout file changed",
			committed: layoutCommitted,
			after: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.WriteFile(f.file, []byte(layoutElsewhere), 0o600))
			},
			want: "conflict", message: "changed after this diagram was drawn",
		},
		{
			name: "a layout file appeared",
			after: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.WriteFile(f.file, []byte(layoutElsewhere), 0o600))
			},
			want: "conflict", message: "changed after this diagram was drawn",
		},
		{
			name:      "the layout file is deleted",
			committed: layoutCommitted,
			before: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.Remove(f.file))
			},
			want: "unprocessable", message: "The layout was not saved: diagram/layout.json is deleted",
		},
		{
			name: "a staged layout file is deleted",
			before: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.WriteFile(f.file, []byte(layoutElsewhere), 0o600))
				productionBuildGit(t, f.repo, "add", "diagram/layout.json")
				require.NoError(t, os.Remove(f.file))
			},
			want: "unprocessable", message: "The layout was not saved: diagram/layout.json is deleted",
		},
		{
			name: "Git ignores the layout file",
			before: func(t *testing.T, f *layoutSaveFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte("diagram/\n"), 0o600))
			},
			want: "unprocessable", message: "The layout was not saved: Git ignores diagram/layout.json",
		},
		{
			name:      "the layout file became a link",
			committed: layoutCommitted,
			after: func(t *testing.T, f *layoutSaveFixture) {
				moved := filepath.Join(f.repo, "moved.json")
				require.NoError(t, os.Rename(f.file, moved))
				require.NoError(t, os.Symlink(moved, f.file))
			},
			want: "unprocessable", message: "layout.json",
		},
		{
			name:      "a merge waits to be finished",
			committed: layoutCommitted,
			before: func(t *testing.T, f *layoutSaveFixture) {
				productionBuildGit(t, f.repo, "switch", "-c", "side")
				productionBuildGit(t, f.repo, "commit", "--allow-empty", "-m", "Side commit")
				productionBuildGit(t, f.repo, "switch", "main")
				productionBuildGit(t, f.repo, "merge", "--no-ff", "--no-commit", "side")
			},
			want: "working_copy_busy", message: "The layout was not saved: a merge, rebase or other Git operation is in progress",
		},
		{
			name:      "Highbay is changing the project folder",
			committed: layoutCommitted,
			before: func(t *testing.T, f *layoutSaveFixture) {
				f.cp.workingCopyTurn <- struct{}{}
				t.Cleanup(func() { <-f.cp.workingCopyTurn })
			},
			want: "working_copy_busy", message: "The layout was not saved: Highbay is updating the project folder",
		},
		{
			name:      "the arrangement is not a layout",
			committed: layoutCommitted,
			edit: func(p *genhighbay.SaveCurrentDesignLayoutPayload) {
				p.ViewLayoutJSON = `{"intake":"left"}`
			},
			want: "unprocessable", message: "invalid view_layout_json",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLayoutSaveFixture(t, tc.committed)
			if tc.before != nil {
				tc.before(t, f)
			}
			payload := f.shown(t)
			if tc.after != nil {
				tc.after(t, f)
			}
			if tc.edit != nil {
				tc.edit(payload)
			}
			before := f.read(t)
			status := productionBuildGit(t, f.repo, "status", "--porcelain")

			_, err := f.cp.SaveCurrentDesignLayout(f.ctx, payload)
			assertServiceError(t, err, tc.want)
			assert.ErrorContains(t, err, tc.message)
			assert.Equal(t, before, f.read(t))
			assert.Equal(t, status, productionBuildGit(t, f.repo, "status", "--porcelain"))
		})
	}
}

// TestSaveCurrentDesignLayoutFileLimit saves beside another view whose
// arrangement makes the merged file exactly as large as Highbay reads, and one
// byte larger. The refused save leaves a file the page can still draw.
func TestSaveCurrentDesignLayoutFileLimit(t *testing.T) {
	t.Parallel()
	layoutWith := func(padding int) string {
		return `{"components":{"` + strings.Repeat("a", padding) + `":{"x":1,"y":2}}}`
	}
	for _, tc := range []struct {
		name    string
		size    int
		refused bool
	}{
		{name: "the largest file", size: maxLayoutFileBytes},
		{name: "one byte more", size: maxLayoutFileBytes + 1, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base, err := decodeStrictRawObject([]byte(layoutWith(1)))
			require.NoError(t, err)
			small, err := marshalPrettyMergedLayout(base, map[string]json.RawMessage{
				"containers": json.RawMessage(`{"intake":{"x":120,"y":240}}`),
			})
			require.NoError(t, err)
			f := newLayoutSaveFixture(t, layoutWith(1+tc.size-len(small)))
			before := f.read(t)

			_, err = f.cp.SaveCurrentDesignLayout(f.ctx, f.shown(t))
			if tc.refused {
				assertServiceError(t, err, "unprocessable")
				assert.ErrorContains(t, err, "diagram/layout.json would be larger than 1 MiB")
				assert.True(t, before == f.read(t), "the refused save changed the layout file")
				assert.Empty(t, productionBuildGit(t, f.repo, "status", "--porcelain"))
			} else {
				require.NoError(t, err)
				assert.Len(t, f.read(t), tc.size)
			}

			// The page can draw the file, and a smaller arrangement saves.
			next := f.shown(t)
			next.ViewLayoutJSON = `{"intake":{"x":7,"y":8}}`
			_, err = f.cp.SaveCurrentDesignLayout(f.ctx, next)
			require.NoError(t, err)
		})
	}
}

// TestSaveCurrentDesignLayoutConcurrentChanges changes the project between a
// save's checks and its write. The other change stays, and the save reports
// where it kept a second one. It sets package hooks, so it is not parallel.
func TestSaveCurrentDesignLayoutConcurrentChanges(t *testing.T) {
	t.Cleanup(func() {
		testBeforePublishDiagramLayout = nil
		testBeforeExchangeDiagramLayout = nil
		testAfterExchangeDiagramLayout = nil
		testBeforeRollbackExchange = nil
	})
	const again = `{"containers":{"intake":{"x":602,"y":602}}}`
	writeAgain := func(t *testing.T, f *layoutSaveFixture) {
		next := filepath.Join(f.repo, "next.json")
		if assert.NoError(t, os.WriteFile(next, []byte(again), 0o600)) {
			assert.NoError(t, os.Rename(next, f.file))
		}
	}
	remove := func(t *testing.T, f *layoutSaveFixture) { assert.NoError(t, os.Remove(f.file)) }
	edit := func(t *testing.T, f *layoutSaveFixture) {
		assert.NoError(t, os.WriteFile(f.file, []byte(layoutElsewhere), 0o600))
	}
	replace := func(t *testing.T, f *layoutSaveFixture) {
		next := filepath.Join(f.repo, "next.json")
		if assert.NoError(t, os.WriteFile(next, []byte(layoutElsewhere), 0o600)) {
			assert.NoError(t, os.Rename(next, f.file))
		}
	}
	cases := []struct {
		name      string
		committed string
		hook      *func()
		change    func(*testing.T, *layoutSaveFixture)
		want      string
		message   string
	}{
		{"a layout file appears", "", &testBeforePublishDiagramLayout, edit, layoutElsewhere, "changed after this diagram was drawn"},
		{"the file is edited before the last check", layoutCommitted, &testBeforePublishDiagramLayout, edit, layoutElsewhere, "changed after this diagram was drawn"},
		{"the file is replaced before the last check", layoutCommitted, &testBeforePublishDiagramLayout, replace, layoutElsewhere, "changed after this diagram was drawn"},
		{"the file is edited after the last check", layoutCommitted, &testBeforeExchangeDiagramLayout, edit, layoutElsewhere, "changed after this diagram was drawn"},
		{"the file is replaced after the last check", layoutCommitted, &testBeforeExchangeDiagramLayout, replace, layoutElsewhere, "changed after this diagram was drawn"},
		{
			"the project moves to a commit with the same layout", layoutCommitted, &testBeforePublishDiagramLayout,
			func(t *testing.T, f *layoutSaveFixture) {
				productionBuildGit(t, f.repo, "commit", "--allow-empty", "-m", "Next commit")
			},
			layoutCommitted, "moved to another commit",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLayoutSaveFixture(t, tc.committed)
			payload := f.shown(t)
			*tc.hook = func() { tc.change(t, f) }
			_, err := f.cp.SaveCurrentDesignLayout(f.ctx, payload)
			*tc.hook = nil
			assertServiceError(t, err, "conflict")
			assert.ErrorContains(t, err, tc.message)
			assert.Equal(t, tc.want, f.read(t))
			entries, err := os.ReadDir(filepath.Dir(f.file))
			require.NoError(t, err)
			assert.Len(t, entries, 1)
		})
	}

	// A second edit lands while the first one is being put back. The first
	// returns to layout.json and the second stays in the file the error names.
	t.Run("the file is edited again during recovery", func(t *testing.T) {
		f := newLayoutSaveFixture(t, layoutCommitted)
		payload := f.shown(t)
		testBeforeExchangeDiagramLayout = func() { edit(t, f) }
		testBeforeRollbackExchange = func() {
			writeAgain(t, f)
		}
		_, err := f.cp.SaveCurrentDesignLayout(f.ctx, payload)
		assertServiceError(t, err, "conflict")
		assert.Equal(t, layoutElsewhere, f.read(t))
		kept, globErr := filepath.Glob(f.file + ".conflict-*")
		require.NoError(t, globErr)
		require.Len(t, kept, 1)
		assert.ErrorContains(t, err, "diagram/"+filepath.Base(kept[0]))
		raw, readErr := os.ReadFile(kept[0])
		require.NoError(t, readErr)
		assert.Equal(t, again, string(raw))
	})

	// Another program replaces the file twice during the save, or deletes it
	// after replacing it. The project keeps the last state, and the version the
	// save displaced stays in the file the error names.
	for _, tc := range []struct {
		name, want string
		hook       *func()
		change     func(*testing.T, *layoutSaveFixture)
	}{
		{"the file is replaced again before recovery", again, &testAfterExchangeDiagramLayout, writeAgain},
		{"the file is rewritten in place before recovery", again, &testAfterExchangeDiagramLayout, func(t *testing.T, f *layoutSaveFixture) {
			assert.NoError(t, os.WriteFile(f.file, []byte(again), 0o600))
		}},
		{"the file is deleted before recovery", "", &testAfterExchangeDiagramLayout, remove},
		{"the file is deleted during recovery", "", &testBeforeRollbackExchange, remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLayoutSaveFixture(t, layoutCommitted)
			payload := f.shown(t)
			testBeforeExchangeDiagramLayout = func() { edit(t, f) }
			testAfterExchangeDiagramLayout, testBeforeRollbackExchange = nil, nil
			*tc.hook = func() { tc.change(t, f) }
			_, err := f.cp.SaveCurrentDesignLayout(f.ctx, payload)
			*tc.hook = nil
			assertServiceError(t, err, "conflict")
			assert.Equal(t, tc.want, f.read(t))
			kept, globErr := filepath.Glob(f.file + ".conflict-*")
			require.NoError(t, globErr)
			require.Len(t, kept, 1)
			assert.ErrorContains(t, err, "Nothing was saved, and the other version is at diagram/"+filepath.Base(kept[0]))
			raw, readErr := os.ReadFile(kept[0])
			require.NoError(t, readErr)
			assert.Equal(t, layoutElsewhere, string(raw))
		})
	}

	// The folder stops accepting changes, so neither the swap back nor the
	// rename works. The error says which file holds which version.
	t.Run("the other version cannot be put back", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores folder permissions")
		}
		f := newLayoutSaveFixture(t, layoutCommitted)
		payload := f.shown(t)
		dir := filepath.Dir(f.file)
		t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0o700)) })
		testBeforeExchangeDiagramLayout = func() { edit(t, f) }
		testBeforeRollbackExchange = func() { assert.NoError(t, os.Chmod(dir, 0o500)) }
		_, err := f.cp.SaveCurrentDesignLayout(f.ctx, payload)
		assertServiceError(t, err, "conflict")
		assert.JSONEq(t, `{"components":{"api":{"x":1,"y":2}},"containers":{"intake":{"x":120,"y":240}}}`, f.read(t))
		kept, globErr := filepath.Glob(filepath.Join(dir, diagramLayoutTempPrefix+"*"))
		require.NoError(t, globErr)
		require.Len(t, kept, 1)
		assert.ErrorContains(t, err, "diagram/layout.json has your arrangement, and the other version is at diagram/"+filepath.Base(kept[0]))
		assert.NotContains(t, err.Error(), "Nothing was saved")
		raw, readErr := os.ReadFile(kept[0])
		require.NoError(t, readErr)
		assert.Equal(t, layoutElsewhere, string(raw))
	})
}

// TestValidateAndCanonicalizeViewLayout verifies that ViewLayout validation
// accepts and preserves ModelViewer node positions, relationship bend points
// (including optional boolean label and auto flags), deleted-route booleans,
// and nodes whose keys start with "e-", while rejecting invalid shapes, null
// flags, and unknown fields.
func TestValidateAndCanonicalizeViewLayout(t *testing.T) {
	t.Parallel()

	t.Run("accepts and preserves valid ModelViewer entries", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name string
			in   string
			want string
		}{
			{
				name: "auto-routed bend point from ModelViewer",
				in:   `{"concierge":{"x":100,"y":200},"e-concierge_home":[{"x":120,"y":240,"auto":true}]}`,
				want: `{"concierge":{"x":100,"y":200},"e-concierge_home":[{"x":120,"y":240,"auto":true}]}`,
			},
			{
				name: "preserves explicit false and label flags while omitting absent flags",
				in: `{
					"e-route": [
						{"x": 10, "y": 20},
						{"x": 30, "y": 40, "auto": false},
						{"x": 50, "y": 60, "label": true, "auto": true},
						{"x": 70, "y": 80, "label": false}
					]
				}`,
				want: `{"e-route":[{"x":10,"y":20},{"x":30,"y":40,"auto":false},{"x":50,"y":60,"label":true,"auto":true},{"x":70,"y":80,"label":false}]}`,
			},
			{
				name: "empty route array stays [] rather than null",
				in:   `{"e-empty":[]}`,
				want: `{"e-empty":[]}`,
			},
			{
				name: "deleted-route boolean flags",
				in:   `{"e-concierge_home-deleted":true,"e-other-deleted":false}`,
				want: `{"e-concierge_home-deleted":true,"e-other-deleted":false}`,
			},
			{
				name: "nodes keyed e-* and edge keyed *-deleted disambiguated by value shape",
				in: `{
					"e-mail": {"x": 10, "y": 20},
					"e-mail-deleted": {"x": 30, "y": 40},
					"e-foo-deleted": [{"x": 5, "y": 6, "auto": true}]
				}`,
				want: `{"e-foo-deleted":[{"x":5,"y":6,"auto":true}],"e-mail":{"x":10,"y":20},"e-mail-deleted":{"x":30,"y":40}}`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := validateAndCanonicalizeViewLayout([]byte(tc.in))
				require.NoError(t, err)
				assert.Equal(t, tc.want, string(got))
			})
		}
	})

	t.Run("rejects malformed entries, null flags, and unknown fields", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name           string
			in             string
			wantErr        string
			coordinatePath string // JSON pointer for a coordinate with the wrong type.
		}{
			{
				name:    "non-object root",
				in:      `[]`,
				wantErr: "expected a JSON object",
			},
			{
				name:    "trailing JSON data",
				in:      `{}{}`,
				wantErr: "unexpected trailing JSON data",
			},
			{
				name:    "blank entry key",
				in:      `{"   ":{"x":1,"y":2}}`,
				wantErr: "layout entry key must not be empty",
			},
			{
				name:    "node position rejects route-only auto flag",
				in:      `{"concierge":{"x":10,"y":20,"auto":true}}`,
				wantErr: `unknown object member name "auto"`,
			},
			{
				name:    "e-* node position also rejects route-only auto flag",
				in:      `{"e-mail":{"x":10,"y":20,"auto":true}}`,
				wantErr: `unknown object member name "auto"`,
			},
			{
				name:    "node position rejects case-folded coordinate field",
				in:      `{"concierge":{"x":10,"y":20,"X":99}}`,
				wantErr: `unknown object member name "X"`,
			},
			{
				name:           "node position rejects an invalid coordinate followed by a duplicate",
				in:             `{"concierge":{"x":"bad","x":10,"y":20}}`,
				wantErr:        `element "concierge" must be an {x, y} object`,
				coordinatePath: "/x",
			},
			{
				name:    "node position rejects null coordinate",
				in:      `{"concierge":{"x":null,"y":20}}`,
				wantErr: "x and y coordinates are required",
			},
			{
				name:    "node missing y coordinate",
				in:      `{"concierge":{"x":10}}`,
				wantErr: "x and y coordinates are required",
			},
			{
				name:    "route point rejects unknown field",
				in:      `{"e-concierge_home":[{"x":10,"y":20,"extra":1}]}`,
				wantErr: `unknown object member name "extra"`,
			},
			{
				name:    "route point rejects case-folded auto field",
				in:      `{"e-concierge_home":[{"x":120,"y":240,"auto":true,"Auto":false}]}`,
				wantErr: `unknown object member name "Auto"`,
			},
			{
				name:    "route point rejects case-folded label field",
				in:      `{"e-concierge_home":[{"x":120,"y":240,"Label":true}]}`,
				wantErr: `unknown object member name "Label"`,
			},
			{
				name:           "route point rejects duplicate coordinate member with invalid first value",
				in:             `{"e-route":[{"x":"bad","x":1,"y":2}]}`,
				wantErr:        `route "e-route" must be an array of {x, y, label?, auto?} bend points`,
				coordinatePath: "/0/x",
			},
			{
				name:    "route point rejects duplicate valid coordinate member",
				in:      `{"e-route":[{"x":1,"x":2,"y":3}]}`,
				wantErr: `duplicate object member name "x"`,
			},
			{
				name:    "route point rejects duplicate auto member after null",
				in:      `{"e-route":[{"x":1,"y":2,"auto":null,"auto":true}]}`,
				wantErr: `duplicate object member name "auto"`,
			},
			{
				name:    "route point rejects unicode-escaped duplicate auto member",
				in:      `{"e-route":[{"x":1,"y":2,"auto":true,"\u0061uto":false}]}`,
				wantErr: `duplicate object member name "auto"`,
			},
			{
				name:    "route point rejects null auto flag",
				in:      `{"e-concierge_home":[{"x":10,"y":20,"auto":null}]}`,
				wantErr: "expected a boolean",
			},
			{
				name:    "route point rejects null label flag",
				in:      `{"e-concierge_home":[{"x":10,"y":20,"label":null}]}`,
				wantErr: "expected a boolean",
			},
			{
				name:    "route point rejects non-boolean auto flag",
				in:      `{"e-concierge_home":[{"x":10,"y":20,"auto":"yes"}]}`,
				wantErr: "expected a boolean",
			},
			{
				name:    "route array rejects null point element",
				in:      `{"e-concierge_home":[null]}`,
				wantErr: "x and y coordinates are required",
			},
			{
				name:    "non-edge key rejects route array",
				in:      `{"concierge":[{"x":10,"y":20}]}`,
				wantErr: `only "e-<key>" routes accept bend-point arrays`,
			},
			{
				name:    "empty edge key rejects route array",
				in:      `{"e-":[{"x":10,"y":20}]}`,
				wantErr: `only "e-<key>" routes accept bend-point arrays`,
			},
			{
				name:    "non-deleted key rejects boolean",
				in:      `{"concierge":true}`,
				wantErr: `only "e-<key>-deleted" keys accept deleted-route flags`,
			},
			{
				name:    "route key without -deleted suffix rejects boolean",
				in:      `{"e-concierge_home":true}`,
				wantErr: `only "e-<key>-deleted" keys accept deleted-route flags`,
			},
			{
				name:    "e-deleted with empty edge key rejects boolean",
				in:      `{"e-deleted":true}`,
				wantErr: `only "e-<key>-deleted" keys accept deleted-route flags`,
			},
			{
				name:    "e--deleted with empty edge key rejects boolean",
				in:      `{"e--deleted":true}`,
				wantErr: `only "e-<key>-deleted" keys accept deleted-route flags`,
			},
			{
				name:    "null value for route key rejected",
				in:      `{"e-concierge_home":null}`,
				wantErr: "must be a route array or {x, y} object",
			},
			{
				name:    "string value for deleted key rejected",
				in:      `{"e-concierge_home-deleted":"true"}`,
				wantErr: "must be a boolean, route array, or {x, y} object",
			},
			{
				name:    "number value for node key rejected",
				in:      `{"concierge":42}`,
				wantErr: "must be an {x, y} object",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := validateAndCanonicalizeViewLayout([]byte(tc.in))
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				if tc.coordinatePath != "" {
					var cause *jsonv2.SemanticError
					require.ErrorAs(t, err, &cause)
					assert.Equal(t, tc.coordinatePath, string(cause.JSONPointer))
					assert.Equal(t, reflect.TypeFor[float64](), cause.GoType)
				}
			})
		}
	})
}

// TestMergeDiagramViewLayouts verifies key-by-key merging of ModelViewer view
// layouts, including route/deleted-flag cross-cleanup and preserving nodes
// whose keys start with "e-" or end with "-deleted".
func TestMergeDiagramViewLayouts(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		base     map[string]json.RawMessage
		override map[string]json.RawMessage
		want     string
	}{
		{
			name: "preserves route auto and label flags on untouched and updated edges",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"concierge":{"x":10,"y":20},"e-concierge_home":[{"x":120,"y":240,"auto":true}]}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"concierge":{"x":30,"y":40}}`),
			},
			want: `{"services":{"concierge":{"x":30,"y":40},"e-concierge_home":[{"x":120,"y":240,"auto":true}]}}`,
		},
		{
			name: "deleted flag removes previous route array",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-concierge_home":[{"x":120,"y":240,"auto":true}]}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-concierge_home-deleted":true}`),
			},
			want: `{"services":{"e-concierge_home-deleted":true}}`,
		},
		{
			name: "new route array clears previous deleted flag",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-concierge_home-deleted":true}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-concierge_home":[{"x":150,"y":250,"label":true,"auto":false}]}`),
			},
			want: `{"services":{"e-concierge_home":[{"x":150,"y":250,"label":true,"auto":false}]}}`,
		},
		{
			name: "node keyed e-mail does not delete e-mail-deleted edge flag",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-mail":{"x":50,"y":60},"e-mail-deleted":true}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-mail":{"x":70,"y":80}}`),
			},
			want: `{"services":{"e-mail":{"x":70,"y":80},"e-mail-deleted":true}}`,
		},
		{
			name: "edge deleted flag e-mail-deleted does not delete node keyed e-mail",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-mail":{"x":50,"y":60}}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-mail-deleted":true}`),
			},
			want: `{"services":{"e-mail":{"x":50,"y":60},"e-mail-deleted":true}}`,
		},
		{
			name: "edge route e-mail does not delete node keyed e-mail-deleted",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-mail-deleted":{"x":50,"y":60}}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-mail":[{"x":10,"y":20,"auto":true}]}`),
			},
			want: `{"services":{"e-mail":[{"x":10,"y":20,"auto":true}],"e-mail-deleted":{"x":50,"y":60}}}`,
		},
		{
			name: "edge keyed foo-deleted clears e-foo-deleted-deleted flag",
			base: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-foo-deleted-deleted":true}`),
			},
			override: map[string]json.RawMessage{
				"services": json.RawMessage(`{"e-foo-deleted":[{"x":10,"y":20,"auto":true}]}`),
			},
			want: `{"services":{"e-foo-deleted":[{"x":10,"y":20,"auto":true}]}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := marshalMergedLayout(tc.base, tc.override)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, got)
		})
	}
}

// TestSaveDiagramLayoutFileLimit checks that a change never keeps arrangements
// that no merge could write, whatever the project's own file holds, and that an
// empty arrangement removes a diagram from the change.
func TestSaveDiagramLayoutFileLimit(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	// view is an arrangement of one box whose key has the given length.
	view := func(key int) string {
		return `{"` + strings.Repeat("a", key) + `":{"x":1,"y":2}}`
	}
	save := func(key, layout string) error {
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID: f.payload.ChangeID, ViewKey: key, ViewLayoutJSON: layout,
		})
		return err
	}
	saved := func() map[string]json.RawMessage {
		return loadMetadataRecord(t, f.cp, f.payload.ChangeID).diagramLayouts
	}
	small, err := marshalPrettyMergedLayout(nil, map[string]json.RawMessage{"containers": json.RawMessage(view(1))})
	require.NoError(t, err)
	largest := 1 + maxLayoutFileBytes - len(small)
	require.NoError(t, save("containers", view(largest)))
	before := saved()
	err = save("containers", view(largest+1))
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "with this change's arrangements alone, diagram/layout.json would be larger than 1 MiB")
	assert.Equal(t, before, saved(), "a refused save changed the change's arrangements")

	// The project's own file doesn't limit what a change can save. The person
	// still reads both, and an empty arrangement leaves the project's alone.
	require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
	f.write(t, "diagram/layout.json", `{"landscape":`+view(largest-100)+"}\n")
	productionBuildGit(t, f.repo, "add", "diagram/layout.json")
	productionBuildGit(t, f.repo, "commit", "-m", "Arrange the project's diagrams")
	require.NoError(t, save("containers", view(largest)))
	snapshot, err := f.cp.GetStudioSnapshot(f.ctx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &f.payload.ChangeID})
	require.NoError(t, err)
	var shown map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(snapshot.LayoutJSON), &shown))
	assert.Len(t, shown, 2)
	require.NoError(t, save("containers", `{}`))
	assert.Empty(t, saved(), "an empty arrangement stayed on the card")
}

// TestMergeChangeSynthesizesDiagramLayoutCommit verifies that per-card C4
// diagramLayouts merge key-by-key into diagram/layout.json during MergeChange
// (preserving unrelated committed views) and roll back cleanly when an
// untracked diagram/layout.json exists in the working tree.
func TestMergeChangeSynthesizesDiagramLayoutCommit(t *testing.T) {
	t.Parallel()

	t.Run("merges per-card view layout key-by-key onto existing diagram/layout.json", func(t *testing.T) {
		f := newMergeFixture(t, "evaluator", "")
		f.branch = "studio-layout-merge"
		productionBuildGit(t, f.repo, "branch", "-m", f.branch)
		f.payload.TargetBranch = f.branch

		// Commit an initial diagram/layout.json on the target branch containing "landscape".
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
		f.write(t, "diagram/layout.json", "{\n  \"landscape\": {\n    \"oncall_engineer\": {\"x\": 80, \"y\": 60}\n  }\n}\n")
		productionBuildGit(t, f.repo, "add", "diagram/layout.json")
		productionBuildGit(t, f.repo, "commit", "-m", "Add initial landscape layout")
		f.payload.ExpectedHeadCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")

		// Save a "containers" layout on the Change Card.
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID:       f.payload.ChangeID,
			ViewKey:        "containers",
			ViewLayoutJSON: `{"intake":{"x":200,"y":300},"commander":{"x":680,"y":300}}`,
		})
		require.NoError(t, err)

		res, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err)
		assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", "HEAD"), res.HeadCommit)

		mergedRaw, err := os.ReadFile(filepath.Join(f.repo, "diagram", "layout.json"))
		require.NoError(t, err)
		var merged map[string]map[string]any
		require.NoError(t, json.Unmarshal(mergedRaw, &merged))
		assert.Contains(t, merged, "landscape", "existing committed view layout must be preserved")
		assert.Contains(t, merged, "containers", "per-card view layout must be merged into diagram/layout.json")

		// Repeating MergeChange after completion is idempotent because HEAD's diagram/layout.json already matches.
		second, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err)
		assert.Equal(t, res, second)
	})

	t.Run("an agreement replaced by a newer one merges only the change's own entries", func(t *testing.T) {
		f := newUnapprovedStudioMergeFixture(t)
		f.writeReport(t, passingReport)
		save := func(layout string) {
			t.Helper()
			_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
				ChangeID: f.payload.ChangeID, ViewKey: "containers", ViewLayoutJSON: layout,
			})
			require.NoError(t, err)
		}
		// The user agreed while the project had these positions.
		const agreed = `{"deployment":{"api":{"x":10,"y":10}},"containers":{"intake":{"x":1,"y":1},"store":{"x":10,"y":10}}}`
		record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
		record.agreedLayoutJSON = agreed
		saveMetadataRecord(t, f.cp, record)

		// The change then moves a box, bends one route and deletes another.
		save(`{"intake":{"x":200,"y":300},"e-new":[{"x":5,"y":6}],"e-old-deleted":true}`)
		// The project moves other items and commits them.
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
		f.write(t, "diagram/layout.json", `{"deployment":{"api":{"x":900,"y":10}},"containers":{`+
			`"intake":{"x":1,"y":1},"store":{"x":900,"y":10},"e-new-deleted":true,"e-old":[{"x":7,"y":8}]}}`+"\n")
		productionBuildGit(t, f.repo, "add", "diagram/layout.json")
		productionBuildGit(t, f.repo, "commit", "-m", "Move the project's own items")
		f.payload.ExpectedHeadCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")

		proposed := proposeRevision(t, f.cp, f.payload.ChangeID, f.payload.RequestRevision, "Show the refund in the account history")
		adoptProposal(t, f.cp, f.payload.ChangeID, proposed.ProposedRevision)
		save(`{"intake":{"x":555,"y":555}}`) // belongs to the newer agreement

		_, err := f.cp.ApproveMerge(f.ctx, approvalFromMerge(&f.payload))
		require.NoError(t, err)
		_, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err)
		assert.JSONEq(t, `{"deployment":{"api":{"x":900,"y":10}},"containers":{"intake":{"x":200,"y":300},`+
			`"store":{"x":900,"y":10},"e-new":[{"x":5,"y":6}],"e-old-deleted":true}}`,
			productionBuildGit(t, f.repo, "show", "HEAD:diagram/layout.json"))
		earlier := loadMetadataRecord(t, f.cp, f.payload.ChangeID).designHistory[f.payload.RequestRevision]
		assert.JSONEq(t, agreed, string(earlier.AgreedLayout), "the agreed drawing keeps its complete arrangement")
	})

	// fullProject commits an arrangement file with no room left, in which every entry is used.
	fullProject := func(t *testing.T, f *mergeFixture) string {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
		frame := `{"containers":{"":{"x":1,"y":2}}}`
		full := strings.Replace(frame, `""`, `"`+strings.Repeat("a", maxLayoutFileBytes-len(frame))+`"`, 1)
		f.write(t, "diagram/layout.json", full)
		productionBuildGit(t, f.repo, "add", "diagram/layout.json")
		productionBuildGit(t, f.repo, "commit", "-m", "Arrange the project's diagrams")
		return full
	}
	// mergeWithGit follows the refused preview: it merges the commits that
	// Evidence & runs shows for the run. Highbay shows the build as merged only
	// after the last one.
	mergeWithGit := func(t *testing.T, f *mergeFixture, tests bool) {
		t.Helper()
		_, err := f.cp.PrepareMergeReview(f.ctx, &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID})
		requireMergeRefusal(t, err, "merge_conflict", "you can merge with Git yourself")
		shown, err := f.cp.ReviewVerification(f.ctx, &genhighbay.ReviewVerificationPayload{RunID: f.payload.RunID})
		require.NoError(t, err)
		commits := []string{string(shown.CandidateCommit)}
		written, ok := shown.TestSource.AsWrittenTests()
		require.Equal(t, tests, ok)
		if ok {
			commits = append(commits, string(written.Commit))
		}
		for _, commit := range commits {
			workspace, err := f.cp.GetWorkspace(f.ctx)
			require.NoError(t, err)
			assert.NotNil(t, workspace.OpenBuild)
			productionBuildGit(t, f.repo, "merge", "--no-edit", commit)
		}
		workspace, err := f.cp.GetWorkspace(f.ctx)
		require.NoError(t, err)
		assert.Nil(t, workspace.OpenBuild)
		require.Len(t, workspace.Merged, 1)
		assert.Equal(t, f.payload.RunID, workspace.Merged[0].RunID)
	}
	t.Run("an approved result with written tests merges with Git once both commits are in", func(t *testing.T) {
		f := newMergeFixture(t, "written", "")
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID: f.payload.ChangeID, ViewKey: "containers", ViewLayoutJSON: `{"intake":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)
		fullProject(t, f)
		mergeWithGit(t, f, true)
	})

	t.Run("an earlier agreement whose file would be too large can be merged with Git", func(t *testing.T) {
		f := newUnapprovedStudioMergeFixture(t)
		f.writeReport(t, passingReport)
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID: f.payload.ChangeID, ViewKey: "containers", ViewLayoutJSON: `{"intake":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)
		full := fullProject(t, f)
		proposed := proposeRevision(t, f.cp, f.payload.ChangeID, f.payload.RequestRevision, "Show the refund in the account history")
		adoptProposal(t, f.cp, f.payload.ChangeID, proposed.ProposedRevision)

		mergeWithGit(t, f, false)
		assert.Equal(t, full, productionBuildGit(t, f.repo, "show", "HEAD:diagram/layout.json"))
	})

	t.Run("a file too large to read back is refused until the project removes entries", func(t *testing.T) {
		f := newMergeFixture(t, "evaluator", "")
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID: f.payload.ChangeID, ViewKey: "containers", ViewLayoutJSON: `{"intake":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)
		// A view saved and then emptied leaves nothing for the merge to write.
		for _, layout := range []string{`{"intake":{"x":1,"y":1}}`, `{}`} {
			_, err = f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
				ChangeID: f.payload.ChangeID, ViewKey: "components", ViewLayoutJSON: layout,
			})
			require.NoError(t, err)
		}
		commit := func(content string) string {
			t.Helper()
			f.write(t, "diagram/layout.json", content)
			productionBuildGit(t, f.repo, "add", "diagram/layout.json")
			productionBuildGit(t, f.repo, "commit", "-m", "Arrange the project's diagrams")
			return productionBuildGit(t, f.repo, "rev-parse", "HEAD")
		}
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
		frame := `{"removed":{"":{"x":1,"y":2}}}`
		head := commit(strings.Replace(frame, `""`, `"`+strings.Repeat("a", maxLayoutFileBytes-len(frame))+`"`, 1))
		review := &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID}
		_, err = f.cp.PrepareMergeReview(f.ctx, review)
		requireMergeRefusal(t, err, "merge_conflict", "diagram/layout.json larger than Highbay's 1 MiB limit")
		assert.Equal(t, head, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.Empty(t, productionBuildGit(t, f.repo, "status", "--porcelain"))

		f.payload.ExpectedHeadCommit = commit("{}\n")
		_, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.NoError(t, err)
		assert.JSONEq(t, `{"containers":{"intake":{"x":200,"y":300}}}`,
			productionBuildGit(t, f.repo, "show", "HEAD:diagram/layout.json"))
	})

	t.Run("rolls back when the required design record signature fails", func(t *testing.T) {
		f := newMergeFixture(t, "evaluator", "")
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID:       f.payload.ChangeID,
			ViewKey:        "containers",
			ViewLayoutJSON: `{"intake":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)
		productionBuildGit(t, f.repo, "config", "commit.gpgsign", "true")
		productionBuildGit(t, f.repo, "config", "gpg.format", "openpgp")
		productionBuildGit(t, f.repo, "config", "gpg.program", filepath.Join(t.TempDir(), "missing-signer"))

		_, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
		require.ErrorContains(t, err, "git commit-tree failed")
		assert.ErrorContains(t, err, "missing-signer")
		assert.Equal(t, f.payload.ExpectedHeadCommit, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		assert.NoFileExists(t, filepath.Join(f.repo, "diagram", "layout.json"))
	})

	t.Run("refuses and preserves untracked diagram/layout.json without overwriting", func(t *testing.T) {
		f := newMergeFixture(t, "evaluator", "")
		f.branch = "studio-layout-untracked"
		productionBuildGit(t, f.repo, "branch", "-m", f.branch)
		f.payload.TargetBranch = f.branch
		origHead := productionBuildGit(t, f.repo, "rev-parse", "HEAD")

		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID:       f.payload.ChangeID,
			ViewKey:        "containers",
			ViewLayoutJSON: `{"intake":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)

		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
		untrackedContent := "{\"untracked\":true}\n"
		f.write(t, "diagram/layout.json", untrackedContent)

		_, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
		var svcErr *goa.ServiceError
		require.ErrorAs(t, err, &svcErr)
		assert.Equal(t, "merge_conflict", svcErr.GoaErrorName())
		assert.Equal(t, origHead, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))

		afterRaw, readErr := os.ReadFile(filepath.Join(f.repo, "diagram", "layout.json"))
		require.NoError(t, readErr)
		assert.Equal(t, untrackedContent, string(afterRaw))
	})
}

// TestStudioExportViewExcludesOptionPreviewViews verifies that preview-only
// option diagram keys never become exportable agreed-design views while real
// Architecture and Proposal scope views remain exportable.
func TestStudioExportViewExcludesOptionPreviewViews(t *testing.T) {
	t.Parallel()
	snapshot := &genhighbay.StudioSnapshot{
		ProposalViewKey: new("highbay-proposal-0123456789abcdef"),
		ServicesViews:   []*genhighbay.StudioModelView{{ViewKey: "orders-services"}},
		Decisions: []*genhighbay.RevisionDecision{{
			Key: "dec_mail", FlowKey: "notify", Prompt: "Add Mailer?",
			Options: []*genhighbay.RevisionOption{{
				Label:          "Dedicated Mailer",
				DiagramViewKey: new("highbay-option-0123456789abcdef"),
			}},
		}},
	}
	assert.False(t, studioExportView(snapshot, "highbay-option-0123456789abcdef", false))
	assert.False(t, studioExportView(snapshot, "highbay-option-0123456789abcdef", true))
	assert.True(t, studioExportView(snapshot, "orders-services", false))
	assert.True(t, studioExportView(snapshot, "highbay-proposal-0123456789abcdef", false))
}

// copyIncidentsRepo creates a committed incidents design with the pinned
// module versions so the layout test reads the live evaluated model.
func copyIncidentsRepo(t *testing.T) string {
	t.Helper()
	source := filepath.Join("..", "designeval", "testdata", "incidents_v2")
	repo := filepath.Join(t.TempDir(), "incidents")
	require.NoError(t, copyIncidentsSources(source, repo))
	manifests := testmodule.FixtureManifests(t, "../../cmd/highbay/testdata/studio-gen")
	writeWorkspaceFiles(t, repo, manifests)
	productionBuildGit(t, repo, "init", "-b", "main")
	productionBuildGit(t, repo, "add", "--", "design", "diagram", "docs", "services", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Seed incidents design")
	return repo
}

// copyIncidentsSources copies the design and docs so the layout fixture can
// resolve its own current evaluator versions.
func copyIncidentsSources(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "go.mod" || rel == "go.sum" {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}
