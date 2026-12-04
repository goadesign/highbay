// This file tests System Studio repository_head C4 layout overlays,
// WriteBaselineLayout worktree safety, per-card diagram/layout.json Git merge
// commits, and shared UI fixture conformance to generated Goa JSON decoders.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/renameat"
	"github.com/goadesign/highbay/internal/testmodule"
)

type (
	// cachedIncidentsRepo memoizes a committed incidents_v2 Git repository tree
	// so repository_head Studio tests reuse one evaluated module layout.
	cachedIncidentsRepo struct {
		// once guards one-time construction of entries and headSnap.
		once sync.Once
		// owner names the first test that initialized the seed.
		owner string
		// ready reports whether once.Do completed without aborting early.
		ready bool
		// entries holds the committed repository files copied into per-test temp dirs.
		entries []cachedFixtureTreeEntry
		// headSnap holds the evaluated GetStudioSnapshot for Day-1 incidents_v2.
		headSnap *genhighbay.StudioSnapshotResult
		// headEval holds the evaluated SystemEvaluation for Day-1 incidents_v2.
		headEval *designeval.SystemEvaluation
		// day2Eval holds the evaluated SystemEvaluation for Day-2 incidents_v2.
		day2Eval *designeval.SystemEvaluation
		// day2TraceTicks holds the evaluated TraceTicks for Day-2 incidents_v2
		// (adding Example "sev2_cursor_pagination").
		day2TraceTicks []*genhighbay.TraceTickItem
		// day2StoriesSource holds the Day-2 design/stories/incidents.go text.
		day2StoriesSource string
		// day2Services holds the services a build of the Day-2 change works
		// on (designeval.AffectedServices of the Day-1 and Day-2 designs).
		day2Services []string
		// err records any setup failure during one-time construction.
		err error
	}

	// studioFixtureEnvelope mirrors the top-level JSON structure of
	// ui/checkpoint/src/fixtures/*.json for generated Goa JSON decoder checks.
	studioFixtureEnvelope struct {
		// Name is the fixture identifier (for example "4_open_decisions_skeptic").
		Name string `json:"name"`
		// Studio holds the raw GetStudioSnapshot HTTP response JSON.
		Studio json.RawMessage `json:"studio"`
		// Change holds the raw GetChange HTTP response JSON, or JSON null.
		Change json.RawMessage `json:"change"`
		// Build holds the raw GetBuild HTTP response JSON, or JSON null.
		Build json.RawMessage `json:"build"`
		// Team holds the raw GetTeam HTTP response JSON.
		Team json.RawMessage `json:"team"`
	}
)

var (
	// sharedIncidentsRepo caches the committed incidents_v2 Git repository tree.
	sharedIncidentsRepo cachedIncidentsRepo
)

// TestStudioRepositoryHeadAndBaselineLayoutWrite exercises GetStudioSnapshot on
// a committed 4-layer incidents_v2 repository, baseline_layout.json overlay,
// dirty_worktree refusal on tracked edits, and clean WriteBaselineLayout write.
func TestStudioRepositoryHeadAndBaselineLayoutWrite(t *testing.T) {
	t.Parallel()

	repoDir := copyIncidentsRepo(t)
	cardsDir := filepath.Join(t.TempDir(), "cards")
	cacheDir := os.Getenv("HIGHBAY_TEST_BUILD_CACHE")
	if cacheDir == "" {
		cacheDir = t.TempDir()
	}
	team := &teamServiceFixture{}
	cp, err := New(Options{
		CardsDir:      cardsDir,
		WorkspaceDir:  repoDir,
		BuildCacheDir: cacheDir,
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
	assert.False(t, snap.BaselineLayoutDirty)

	// Save a repository_head C4 layout to baseline_layout.json.
	savedSnap, err := cp.SaveDiagramLayout(userCtx, &genhighbay.SaveDiagramLayoutPayload{
		ViewKey:        "containers",
		ViewLayoutJSON: `{"intake":{"x":140,"y":280},"correlator":{"x":560,"y":280}}`,
	})
	require.NoError(t, err)
	assert.True(t, savedSnap.BaselineLayoutDirty)
	assert.Contains(t, savedSnap.LayoutJSON, `"intake"`)

	// Tracked working-tree edits refuse WriteBaselineLayout with dirty_worktree.
	readmePath := filepath.Join(repoDir, "go.mod")
	origGoMod, err := os.ReadFile(readmePath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(readmePath, append(origGoMod, []byte("\n// local edit\n")...), 0o600))

	_, err = cp.WriteBaselineLayout(userCtx)
	var dirtyErr *goa.ServiceError
	require.ErrorAs(t, err, &dirtyErr)
	assert.Equal(t, "dirty_worktree", dirtyErr.GoaErrorName())
	assert.Contains(t, dirtyErr.Error(), "before writing diagram/layout.json:")

	// Restoring the tracked file while an in-progress Git merge exists still
	// refuses WriteBaselineLayout with dirty_worktree rather than an undeclared error.
	require.NoError(t, os.WriteFile(readmePath, origGoMod, 0o600))
	mergeHeadPath := strings.TrimSpace(productionBuildGit(t, repoDir, "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD"))
	require.NoError(t, os.WriteFile(mergeHeadPath, []byte(*snap.HeadCommit+"\n"), 0o600))
	_, err = cp.WriteBaselineLayout(userCtx)
	var inProgressErr *goa.ServiceError
	require.ErrorAs(t, err, &inProgressErr)
	assert.Equal(t, "dirty_worktree", inProgressErr.GoaErrorName())
	assert.Contains(t, inProgressErr.Error(), "before writing diagram/layout.json.")
	require.NoError(t, os.Remove(mergeHeadPath))

	// With tracked files clean and no Git operation active, WriteBaselineLayout writes diagram/layout.json.
	written, err := cp.WriteBaselineLayout(userCtx)
	require.NoError(t, err)
	assert.Equal(t, "diagram/layout.json", written.Path)
	assert.False(t, written.BaselineLayoutDirty)

	diskRaw, err := os.ReadFile(filepath.Join(repoDir, "diagram", "layout.json"))
	require.NoError(t, err)
	assert.JSONEq(t, savedSnap.LayoutJSON, string(diskRaw))

	afterWrite, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.False(t, afterWrite.BaselineLayoutDirty)

	// Commit diagram/layout.json at HEAD, then write a second baseline layout
	// touching only "intake" inside "containers": verify per-elementKey merge
	// preserves "correlator" AND GetStudioSnapshot immediately reads the working
	// tree file rather than snapping back to HEAD's older coordinates.
	productionBuildGit(t, repoDir, "add", "diagram/layout.json")
	productionBuildGit(t, repoDir, "commit", "-m", "Commit baseline diagram layout")

	_, err = cp.SaveDiagramLayout(userCtx, &genhighbay.SaveDiagramLayoutPayload{
		ViewKey:        "containers",
		ViewLayoutJSON: `{"intake":{"x":310,"y":420}}`,
	})
	require.NoError(t, err)
	written2, err := cp.WriteBaselineLayout(userCtx)
	require.NoError(t, err)
	assert.False(t, written2.BaselineLayoutDirty)

	afterSecondWrite, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Contains(t, afterSecondWrite.LayoutJSON, "310", "GetStudioSnapshot must not snap back to stale HEAD diagram/layout.json")
	assert.Contains(t, afterSecondWrite.LayoutJSON, "560", "per-elementKey merge must preserve untouched elements in the same C4 view")

	productionBuildGit(t, repoDir, "add", "diagram/layout.json")
	productionBuildGit(t, repoDir, "commit", "-m", "Commit updated baseline diagram layout")
	headSHA := productionBuildGit(t, repoDir, "rev-parse", "HEAD")

	// Verify that an initial unconfirmed Day-2 Change Card against ProjectCommit=HEAD
	// reports the exact same missing_flow_or_example blocker in both GetStudioSnapshot
	// and ConfirmIntent.
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	_, err = cp.UpdateDraft(guideCtx)
	require.NoError(t, err)
	madeList, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Equal(t, headSHA, madeList.Start.ProjectCommit)

	committedAuthored, err := committedDesignAt(userCtx, repoDir, repoDir, "", headSHA)
	require.NoError(t, err)
	goModRaw, err := os.ReadFile(filepath.Join(repoDir, "go.mod"))
	require.NoError(t, err)
	goSumRaw, err := os.ReadFile(filepath.Join(repoDir, "go.sum"))
	require.NoError(t, err)
	day2Authored := make(map[string]string, len(committedAuthored))
	for k, v := range committedAuthored {
		day2Authored[k] = v
	}
	day2Authored["docs/design/commander.md"] += "\nAdditional timeout note without new Flow Example.\n"
	day2Eval, err := cp.evaluator.EvaluateSystem(userCtx, day2Authored, map[string]string{
		"go.mod": string(goModRaw),
		"go.sum": string(goSumRaw),
	})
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
			designSource:   encodedDay2,
			designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
			architecture: &savedArchitecture{
				DesignDigest:  strings.Repeat("a", 64),
				SystemName:    "incidents",
				Containers:    []*genhighbay.C4ContainerItem{},
				Edges:         []*genhighbay.C4EdgeItem{},
				AgentPolicies: []*genhighbay.AgentPolicyItem{},
				Tools:         []*genhighbay.ToolContractItem{},
			},
			systemEval: day2Eval,
			goMod:      string(goModRaw),
			listWrite:  madeList.Write,
			madeFrom: &madeFromSnapshot{
				Start:   madeList.Start,
				Entries: madeList.Entries,
			},
		},
	}
	cp.storyRefreshMu.Unlock()

	day2Card, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-initial-day2-parity",
		Prompt:           "Clarify commander timeout note",
		StoryRefreshOpID: &opDay2,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	for _, dec := range day2Eval.Decisions {
		if dec == nil || len(dec.Options) == 0 {
			continue
		}
		_, err = cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
			ChangeID:        day2Card.ChangeID,
			RequestRevision: day2Card.RequestRevision,
			DecisionKey:     dec.Key,
			SeenRevision:    day2Card.RequestRevision,
			Answer:          dec.Options[0].Label,
		})
		require.NoError(t, err)
	}

	day2Snap, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &day2Card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, day2Snap.Agreement)
	assert.Equal(t, "blocked", day2Snap.Agreement.State)
	require.NotEmpty(t, day2Snap.Agreement.Blockers)
	assert.Equal(t, "missing_flow_or_example", day2Snap.Agreement.Blockers[0].Kind)

	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        day2Card.ChangeID,
		RequestRevision: day2Card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        day2Card.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, day2Snap.Agreement.Blockers[0].Message)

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
		designSource:   encodedDay2,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		architecture: &savedArchitecture{
			DesignDigest:  strings.Repeat("b", 64),
			SystemName:    "incidents",
			Containers:    []*genhighbay.C4ContainerItem{},
			Edges:         []*genhighbay.C4EdgeItem{},
			AgentPolicies: []*genhighbay.AgentPolicyItem{},
			Tools:         []*genhighbay.ToolContractItem{},
		},
		systemEval: day2Eval,
		goMod:      string(goModRaw),
		listWrite:  brokenHeadList.Write,
		madeFrom: &madeFromSnapshot{
			Start:   brokenHeadList.Start,
			Entries: brokenHeadList.Entries,
		},
	}
	cp.storyRefreshMu.Unlock()

	repairCard, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-repair-broken-head",
		Prompt:           "Repair broken Story DSL at HEAD",
		StoryRefreshOpID: &opRepair,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	assert.Equal(t, "chg-repair-broken-head", repairCard.ChangeID)
}

// TestWriteBaselineLayoutConcurrentAndUntrackedSafety verifies that
// WriteBaselineLayout never overwrites untracked files, files created after the
// Git clean check, or tracked files modified in-place or replaced via rename
// after the Git clean check (including edits to the same C4 view).
func TestWriteBaselineLayoutConcurrentAndUntrackedSafety(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/layoutcheck\n\ngo 1.24\n"), 0o600))
	productionBuildGit(t, repoDir, "init", "-b", "main")
	productionBuildGit(t, repoDir, "add", "go.mod")
	productionBuildGit(t, repoDir, "commit", "-m", "Initial module")

	cp, err := New(Options{
		CardsDir:     filepath.Join(t.TempDir(), "cards"),
		WorkspaceDir: repoDir,
		Team:         &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		testBeforePublishBaselineLayout = nil
		testBeforeExchangeBaselineLayout = nil
		testBeforeRollbackExchange = nil
		require.NoError(t, cp.Close())
	})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	_, err = cp.SaveDiagramLayout(userCtx, &genhighbay.SaveDiagramLayoutPayload{
		ViewKey:        "containers",
		ViewLayoutJSON: `{"intake":{"x":120,"y":240}}`,
	})
	require.NoError(t, err)

	layoutFile := filepath.Join(repoDir, "diagram", "layout.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(layoutFile), 0o700))

	// 1. Untracked diagram/layout.json is refused at preflight without overwriting.
	untracked := "{\n  \"containers\": {\n    \"intake\": {\"x\": 999, \"y\": 999}\n  }\n}\n"
	require.NoError(t, os.WriteFile(layoutFile, []byte(untracked), 0o600))
	_, err = cp.WriteBaselineLayout(userCtx)
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	raw, err := os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, untracked, string(raw))

	// 2. File created after preflight check is caught atomically by renameat.NoReplace.
	require.NoError(t, os.Remove(layoutFile))
	raceCreated := "{\n  \"containers\": {\n    \"intake\": {\"x\": 777, \"y\": 777}\n  }\n}\n"
	testBeforePublishBaselineLayout = func() {
		assert.NoError(t, os.WriteFile(layoutFile, []byte(raceCreated), 0o600))
	}
	_, err = cp.WriteBaselineLayout(userCtx)
	testBeforePublishBaselineLayout = nil
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	raw, err = os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, raceCreated, string(raw))

	// Commit a clean tracked diagram/layout.json for cases 3 and 4.
	trackedClean := "{\n  \"containers\": {\n    \"intake\": {\"x\": 10, \"y\": 20}\n  }\n}\n"
	require.NoError(t, os.WriteFile(layoutFile, []byte(trackedClean), 0o600))
	productionBuildGit(t, repoDir, "add", "diagram/layout.json")
	productionBuildGit(t, repoDir, "commit", "-m", "Track initial diagram layout")

	// 3. Second editor modifies the same "containers" view in place after Git check.
	inPlaceEdit := "{\n  \"containers\": {\n    \"intake\": {\"x\": 555, \"y\": 555}\n  }\n}\n"
	testBeforePublishBaselineLayout = func() {
		assert.NoError(t, os.WriteFile(layoutFile, []byte(inPlaceEdit), 0o600))
	}
	_, err = cp.WriteBaselineLayout(userCtx)
	testBeforePublishBaselineLayout = nil
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	raw, err = os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, inPlaceEdit, string(raw))

	// 4. Restore clean tracked bytes, then replace via atomic temp+rename after Git check.
	require.NoError(t, os.WriteFile(layoutFile, []byte(trackedClean), 0o600))
	replacedEdit := "{\n  \"containers\": {\n    \"intake\": {\"x\": 444, \"y\": 444}\n  }\n}\n"
	testBeforePublishBaselineLayout = func() {
		tmp := layoutFile + ".editor-tmp"
		if assert.NoError(t, os.WriteFile(tmp, []byte(replacedEdit), 0o600)) {
			assert.NoError(t, os.Rename(tmp, layoutFile))
		}
	}
	_, err = cp.WriteBaselineLayout(userCtx)
	testBeforePublishBaselineLayout = nil
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	raw, err = os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, replacedEdit, string(raw))

	// 5. Concurrent modification (both in-place and atomic rename) AFTER the
	// directory-FD pre-check and immediately before swap is caught via
	// renameat.Exchange without losing the concurrent edit or leaving temp files.
	require.NoError(t, os.WriteFile(layoutFile, []byte(trackedClean), 0o600))
	postCheckInPlace := "{\n  \"containers\": {\n    \"intake\": {\"x\": 666, \"y\": 666}\n  }\n}\n"
	testBeforeExchangeBaselineLayout = func() {
		assert.NoError(t, os.WriteFile(layoutFile, []byte(postCheckInPlace), 0o600))
	}
	_, err = cp.WriteBaselineLayout(userCtx)
	testBeforeExchangeBaselineLayout = nil
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	raw, err = os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, postCheckInPlace, string(raw))

	require.NoError(t, os.WriteFile(layoutFile, []byte(trackedClean), 0o600))
	postCheckReplaced := "{\n  \"containers\": {\n    \"intake\": {\"x\": 888, \"y\": 888}\n  }\n}\n"
	testBeforeExchangeBaselineLayout = func() {
		tmp := layoutFile + ".postcheck-tmp"
		if assert.NoError(t, os.WriteFile(tmp, []byte(postCheckReplaced), 0o600)) {
			assert.NoError(t, os.Rename(tmp, layoutFile))
		}
	}
	_, err = cp.WriteBaselineLayout(userCtx)
	testBeforeExchangeBaselineLayout = nil
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	raw, err = os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, postCheckReplaced, string(raw))
	dirEntries, err := os.ReadDir(filepath.Dir(layoutFile))
	require.NoError(t, err)
	assert.Len(t, dirEntries, 1)

	// 6. Multi-write race across initial swap and rollback swap: U1 lands before
	// initial Exchange and U2 lands immediately before rollback Exchange. Single
	// restoration places U1 at diagram/layout.json, preserves U2 at a named
	// diagram/layout.json.conflict-* path without unlinking any editor bytes,
	// and surfaces that preserved path in dirty_worktree.
	require.NoError(t, os.WriteFile(layoutFile, []byte(trackedClean), 0o600))
	raceU1 := "{\n  \"containers\": {\n    \"intake\": {\"x\": 601, \"y\": 601}\n  }\n}\n"
	raceU2 := "{\n  \"containers\": {\n    \"intake\": {\"x\": 602, \"y\": 602}\n  }\n}\n"
	testBeforeExchangeBaselineLayout = func() {
		assert.NoError(t, os.WriteFile(layoutFile, []byte(raceU1), 0o600))
	}
	testBeforeRollbackExchange = func() {
		tmp := layoutFile + ".u2-tmp"
		if assert.NoError(t, os.WriteFile(tmp, []byte(raceU2), 0o600)) {
			assert.NoError(t, os.Rename(tmp, layoutFile))
		}
	}
	_, err = cp.WriteBaselineLayout(userCtx)
	testBeforeExchangeBaselineLayout = nil
	testBeforeRollbackExchange = nil
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "dirty_worktree", svcErr.GoaErrorName())
	assert.Contains(t, svcErr.Error(), "diagram/layout.json.conflict-")
	raw, err = os.ReadFile(layoutFile)
	require.NoError(t, err)
	assert.Equal(t, raceU1, string(raw))
	dirEntries, err = os.ReadDir(filepath.Dir(layoutFile))
	require.NoError(t, err)
	var preservedName string
	for _, entry := range dirEntries {
		if strings.HasPrefix(entry.Name(), "layout.json.conflict-") {
			preservedName = entry.Name()
		}
	}
	require.NotEmpty(t, preservedName)
	assert.Contains(t, svcErr.Error(), "diagram/"+preservedName)
	preservedRaw, err := os.ReadFile(filepath.Join(filepath.Dir(layoutFile), preservedName))
	require.NoError(t, err)
	assert.Equal(t, raceU2, string(preservedRaw))
	require.NoError(t, os.Remove(filepath.Join(filepath.Dir(layoutFile), preservedName)))

	// 7. Restoring clean committed content allows WriteBaselineLayout to publish cleanly.
	require.NoError(t, os.WriteFile(layoutFile, []byte(trackedClean), 0o600))
	written, err := cp.WriteBaselineLayout(userCtx)
	require.NoError(t, err)
	assert.False(t, written.BaselineLayoutDirty)
}

// TestRollbackExchangedLayoutFileInterleavings verifies post-swap rollback
// behavior when an external writer overwrites diagram/layout.json in-place,
// replaces it via atomic rename, or unlinks it after the initial Exchange.
func TestRollbackExchangedLayoutFileInterleavings(t *testing.T) {
	t.Parallel()

	stagePostSwap := func(t *testing.T) (dir string, dirFD int, tmpName string, staged expectedDiagramLayoutTarget) {
		t.Helper()
		dir = t.TempDir()
		diagDir := filepath.Join(dir, "diagram")
		require.NoError(t, os.MkdirAll(diagDir, 0o700))
		u1 := `{"containers":{"intake":{"x":111,"y":111}}}` + "\n"
		stagedRaw := []byte(`{"containers":{"intake":{"x":120,"y":240}}}` + "\n")
		require.NoError(t, os.WriteFile(filepath.Join(diagDir, "layout.json"), []byte(u1), 0o600))
		tmpName = ".highbay-layout-test.tmp"
		require.NoError(t, os.WriteFile(filepath.Join(diagDir, tmpName), stagedRaw, 0o600))

		project, err := os.OpenRoot(dir)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, project.Close()) })
		var closeDir func() error
		dirFD, closeDir, err = openDiagramDirFD(project)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, closeDir()) })

		var st unix.Stat_t
		require.NoError(t, unix.Fstatat(dirFD, tmpName, &st, unix.AT_SYMLINK_NOFOLLOW))
		staged = expectedDiagramLayoutTarget{
			exists: true,
			dev:    uint64(st.Dev),
			ino:    st.Ino,
			raw:    stagedRaw,
		}
		require.NoError(t, renameat.Exchange(dirFD, tmpName, dirFD, "layout.json"))
		return dir, dirFD, tmpName, staged
	}

	t.Run("post-swap in-place os.WriteFile preserves newer edit U2", func(t *testing.T) {
		t.Parallel()
		dir, dirFD, tmpName, staged := stagePostSwap(t)
		layoutPath := filepath.Join(dir, "diagram", "layout.json")
		u2 := `{"containers":{"intake":{"x":222,"y":222}}}` + "\n"
		require.NoError(t, os.WriteFile(layoutPath, []byte(u2), 0o600))

		preserved, err := rollbackExchangedLayoutFile(dirFD, tmpName, staged)
		require.NoError(t, err)
		assert.Empty(t, preserved)
		got, err := os.ReadFile(layoutPath)
		require.NoError(t, err)
		assert.Equal(t, u2, string(got))
		entries, err := os.ReadDir(filepath.Join(dir, "diagram"))
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})

	t.Run("post-swap atomic rename preserves newer edit U2", func(t *testing.T) {
		t.Parallel()
		dir, dirFD, tmpName, staged := stagePostSwap(t)
		layoutPath := filepath.Join(dir, "diagram", "layout.json")
		u2 := `{"containers":{"intake":{"x":333,"y":333}}}` + "\n"
		editorTmp := layoutPath + ".editor"
		require.NoError(t, os.WriteFile(editorTmp, []byte(u2), 0o600))
		require.NoError(t, os.Rename(editorTmp, layoutPath))

		preserved, err := rollbackExchangedLayoutFile(dirFD, tmpName, staged)
		require.NoError(t, err)
		assert.Empty(t, preserved)
		got, err := os.ReadFile(layoutPath)
		require.NoError(t, err)
		assert.Equal(t, u2, string(got))
		entries, err := os.ReadDir(filepath.Join(dir, "diagram"))
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})

	t.Run("post-swap unlink leaves layout.json deleted without resurrecting U1", func(t *testing.T) {
		t.Parallel()
		dir, dirFD, tmpName, staged := stagePostSwap(t)
		layoutPath := filepath.Join(dir, "diagram", "layout.json")
		require.NoError(t, os.Remove(layoutPath))

		preserved, err := rollbackExchangedLayoutFile(dirFD, tmpName, staged)
		require.NoError(t, err)
		assert.Empty(t, preserved)
		_, err = os.Stat(layoutPath)
		assert.ErrorIs(t, err, fs.ErrNotExist)
		entries, err := os.ReadDir(filepath.Join(dir, "diagram"))
		require.NoError(t, err)
		assert.Empty(t, entries)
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

// TestSaveDiagramLayoutPreservesAutoRoutePoints verifies end-to-end persistence
// of ModelViewer route points carrying optional auto/label flags through
// SaveDiagramLayout and WriteBaselineLayout, and verifies invalid layout
// payloads still fail with unprocessable.
func TestSaveDiagramLayoutPreservesAutoRoutePoints(t *testing.T) {
	t.Parallel()

	repoDir := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/layoutauto\n\ngo 1.24\n"), 0o600))
	productionBuildGit(t, repoDir, "init", "-b", "main")
	productionBuildGit(t, repoDir, "add", "go.mod")
	productionBuildGit(t, repoDir, "commit", "-m", "Initial module")

	cp, err := New(Options{
		CardsDir:     filepath.Join(t.TempDir(), "cards"),
		WorkspaceDir: repoDir,
		Team:         &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, cp.Close())
	})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	viewLayout := `{"concierge":{"x":100,"y":200},"e-concierge_home":[{"x":120,"y":240,"auto":true},{"x":180,"y":260,"label":true,"auto":false}]}`
	saved, err := cp.SaveDiagramLayout(userCtx, &genhighbay.SaveDiagramLayoutPayload{
		ViewKey:        "services",
		ViewLayoutJSON: viewLayout,
	})
	require.NoError(t, err)
	assert.True(t, saved.BaselineLayoutDirty)
	assert.JSONEq(t, `{"services":`+viewLayout+`}`, saved.LayoutJSON)

	written, err := cp.WriteBaselineLayout(userCtx)
	require.NoError(t, err)
	assert.Equal(t, diagramLayoutPath, written.Path)
	assert.False(t, written.BaselineLayoutDirty)

	diskRaw, err := os.ReadFile(filepath.Join(repoDir, "diagram", "layout.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"services":`+viewLayout+`}`, string(diskRaw))

	// Invalid route fields remain rejected at the SaveDiagramLayout boundary.
	_, err = cp.SaveDiagramLayout(userCtx, &genhighbay.SaveDiagramLayoutPayload{
		ViewKey:        "services",
		ViewLayoutJSON: `{"e-concierge_home":[{"x":120,"y":240,"unknown":true}]}`,
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
	assert.Contains(t, svcErr.Error(), `invalid view_layout_json for view "services"`)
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

		// Save a "containers" layout on the Change Card.
		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID:       &f.payload.ChangeID,
			ViewKey:        "containers",
			ViewLayoutJSON: `{"intake":{"x":200,"y":300},"commander":{"x":680,"y":300}}`,
		})
		require.NoError(t, err)

		res, err := f.cp.MergeChange(f.ctx, &f.payload)
		require.NoError(t, err)
		assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", "HEAD"), res.HeadCommit)

		mergedRaw, err := os.ReadFile(filepath.Join(f.repo, "diagram", "layout.json"))
		require.NoError(t, err)
		var merged map[string]map[string]any
		require.NoError(t, json.Unmarshal(mergedRaw, &merged))
		assert.Contains(t, merged, "landscape", "existing committed view layout must be preserved")
		assert.Contains(t, merged, "containers", "per-card view layout must be merged into diagram/layout.json")

		// Repeating MergeChange after completion is idempotent because HEAD's diagram/layout.json already matches.
		second, err := f.cp.MergeChange(f.ctx, &f.payload)
		require.NoError(t, err)
		assert.Equal(t, res, second)
	})

	t.Run("refuses and preserves untracked diagram/layout.json without overwriting", func(t *testing.T) {
		f := newMergeFixture(t, "evaluator", "")
		f.branch = "studio-layout-untracked"
		productionBuildGit(t, f.repo, "branch", "-m", f.branch)
		f.payload.TargetBranch = f.branch
		origHead := productionBuildGit(t, f.repo, "rev-parse", "HEAD")

		_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
			ChangeID:       &f.payload.ChangeID,
			ViewKey:        "containers",
			ViewLayoutJSON: `{"intake":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)

		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
		untrackedContent := "{\"untracked\":true}\n"
		f.write(t, "diagram/layout.json", untrackedContent)

		_, err = f.cp.MergeChange(f.ctx, &f.payload)
		var svcErr *goa.ServiceError
		require.ErrorAs(t, err, &svcErr)
		assert.Equal(t, "merge_conflict", svcErr.GoaErrorName())
		assert.Equal(t, origHead, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))

		afterRaw, readErr := os.ReadFile(filepath.Join(f.repo, "diagram", "layout.json"))
		require.NoError(t, readErr)
		assert.Equal(t, untrackedContent, string(afterRaw))
	})
}

// TestStudioFixturesConformToGeneratedHTTPDecoders verifies that all 8 shared
// Studio fixtures in ui/checkpoint/src/fixtures/*.json decode cleanly through
// Goa's generated JSON decoders and match live EvaluateSystem(incidents_v2)
// model_json, trace_ticks, skeptic_status, and Agreement readiness.
func TestStudioFixturesConformToGeneratedHTTPDecoders(t *testing.T) {
	t.Parallel()

	copyIncidentsRepo(t)
	liveSnap := sharedIncidentsRepo.headSnap
	require.NotNil(t, liveSnap)

	fixturesDir := filepath.Join("..", "..", "ui", "checkpoint", "src", "fixtures")
	entries, err := os.ReadDir(fixturesDir)
	require.NoError(t, err)
	var jsonNames []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".json" && !strings.HasSuffix(entry.Name(), ".workspace.json") {
			jsonNames = append(jsonNames, entry.Name())
		}
	}
	require.Len(t, jsonNames, 8)

	for _, name := range jsonNames {
		t.Run(name, func(t *testing.T) {
			fixturePath := filepath.Join(fixturesDir, name)
			raw, err := os.ReadFile(fixturePath)
			require.NoError(t, err)

			var env studioFixtureEnvelope
			require.NoError(t, json.Unmarshal(raw, &env))
			assert.NotEmpty(t, env.Name)

			studio, err := genhighbay.DecodeStudioSnapshotResult(env.Studio)
			require.NoError(t, err, "studio snapshot decoder")
			if name == "1_empty_welcome.json" {
				assert.Equal(t, "did_not_run", studio.SkepticStatus, "repository_head welcome fixture must use did_not_run")
			}
			if name == "8_verified_day2_diff.json" {
				assert.Equal(t, liveSnap.ModelJSON, studio.ModelJSON, "day2 fixture model_json must match live EvaluateSystem(incidents_v2)")
				assert.Equal(t, sharedIncidentsRepo.day2TraceTicks, studio.TraceTicks, "day2 fixture trace_ticks must match live Day-2 EvaluateSystem(incidents_v2)")
				require.NotNil(t, studio.DesignDocs)
				assert.Equal(t, sharedIncidentsRepo.day2StoriesSource, studio.DesignDocs.SourceFiles["design/stories/incidents.go"])
				assert.Equal(t, "base_commit", studio.ComparedWith)
				require.NotNil(t, studio.BaseCommit)
				assert.Equal(t, computeStudioChanges(sharedIncidentsRepo.headEval, sharedIncidentsRepo.day2Eval, nil, nil), studio.Changes)
				// The build's slices are the services a build of this change
				// works on, so the fixture's build cannot drift from its changes.
				var build struct {
					Build struct {
						Slices []struct {
							ServiceKey string `json:"service_key"`
						} `json:"slices"`
					} `json:"build"`
				}
				require.NoError(t, json.Unmarshal(env.Build, &build))
				sliced := make([]string, 0, len(build.Build.Slices))
				for _, slice := range build.Build.Slices {
					sliced = append(sliced, slice.ServiceKey)
				}
				require.NotEmpty(t, sharedIncidentsRepo.day2Services, "the Day-2 change affects no service")
				assert.ElementsMatch(t, sharedIncidentsRepo.day2Services, sliced, "day2 fixture build slices must be the services the change affects")
			} else {
				assert.Equal(t, "none", studio.ComparedWith)
				assert.Empty(t, studio.Changes)
				if name != "1_empty_welcome.json" && name != "2_first_frame_story.json" {
					assert.Equal(t, liveSnap.ModelJSON, studio.ModelJSON, "fixture model_json must match live EvaluateSystem(incidents_v2)")
					assert.Equal(t, liveSnap.TraceTicks, studio.TraceTicks, "fixture trace_ticks must match live EvaluateSystem(incidents_v2)")
				}
			}
			if studio.DesignDocs != nil && len(studio.DesignDocs.MarkdownFiles) > 0 {
				reparsed := studioDesignDocsFromAuthored(studio.DesignDocs.MarkdownFiles)
				assert.Equal(t, reparsed.Refs, studio.DesignDocs.Refs, "fixture %s design_docs.refs must match designdoc.Parse", name)
			}
			if !studio.Stale {
				tickExampleKeys := make(map[string]bool)
				for _, tick := range studio.TraceTicks {
					if tick != nil && tick.ExampleKey != nil {
						tickExampleKeys[*tick.ExampleKey] = true
					}
				}
				for _, flow := range studio.Flows {
					if flow == nil || !flow.Complete {
						continue
					}
					for _, ex := range flow.Examples {
						if ex != nil {
							assert.Truef(t, tickExampleKeys[ex.Key], "fixture %s flow %q example %q must have matching trace_ticks", name, flow.Key, ex.Key)
						}
					}
				}
			}
			topDecisionKeys := make(map[string]bool, len(studio.Decisions))
			for _, d := range studio.Decisions {
				if d != nil {
					topDecisionKeys[d.Key] = true
				}
			}
			confirmedDecisionKeys := make(map[string]bool, len(studio.DecisionAnswers))
			for _, ans := range studio.DecisionAnswers {
				if ans != nil && ans.Status == "confirmed" {
					confirmedDecisionKeys[ans.DecisionKey] = true
				}
			}
			for _, flow := range studio.Flows {
				if flow == nil {
					continue
				}
				for _, d := range flow.Decisions {
					if d == nil {
						continue
					}
					assert.Truef(t, topDecisionKeys[d.Key], "fixture %s flow decision %q must also appear in top-level studio.decisions", name, d.Key)
					if studio.SubjectKind == "confirmed" {
						assert.Truef(t, confirmedDecisionKeys[d.Key], "confirmed fixture %s decision %q must have a confirmed answer in studio.decision_answers", name, d.Key)
					}
				}
			}
			if studio.SubjectKind == "proposal" {
				require.NotNil(t, studio.Agreement, "proposal fixtures must include server Agreement readiness")
				expected := computeStudioAgreementReadiness(
					storedRevision{
						systemEval: &designeval.SystemEvaluation{
							Outcome:          studio.RefreshState,
							Areas:            studio.Areas,
							Flows:            studio.Flows,
							Decisions:        studio.Decisions,
							ServiceContracts: studio.ServiceContracts,
							Diagnostics:      studio.Diagnostics,
						},
						skepticStatus:   studio.SkepticStatus,
						skepticFindings: studio.SkepticFindings,
						decisionAnswers: studio.DecisionAnswers,
					},
					nil,
					nil,
					studio.RefreshState,
					studio.Diagnostics,
					studio.SkepticStatus,
				)
				assert.Equal(t, expected, studio.Agreement, "fixture agreement readiness must match server computation")
			} else {
				assert.Nil(t, studio.Agreement, "non-proposal fixtures must omit agreement readiness")
			}
			if string(bytes.TrimSpace(env.Change)) != "null" {
				_, err = genhighbay.DecodeChangeCardResult(env.Change)
				require.NoError(t, err, "get_change decoder")
			}
			if string(bytes.TrimSpace(env.Build)) != "null" {
				_, err = genhighbay.DecodeChangeBuild(env.Build)
				require.NoError(t, err, "get_build decoder")
			}
			_, err = genhighbay.DecodeTeamSnapshot(env.Team)
			require.NoError(t, err, "get_team decoder")
		})
	}
}

// copyIncidentsRepo materializes a clean Git repository initialized from
// internal/designeval/testdata/incidents_v2 using neutral commit identity.
func copyIncidentsRepo(t *testing.T) string {
	t.Helper()
	sharedIncidentsRepo.once.Do(func() {
		sharedIncidentsRepo.owner = t.Name()
		srcDir := filepath.Join("..", "designeval", "testdata", "incidents_v2")
		tmpRepo, err := os.MkdirTemp("", "highbay-incidents-seed-*")
		if err != nil {
			sharedIncidentsRepo.err = err
			return
		}
		defer func() {
			if rmErr := os.RemoveAll(tmpRepo); rmErr != nil && sharedIncidentsRepo.err == nil {
				sharedIncidentsRepo.err = rmErr
			}
		}()
		if err := copyDirContents(srcDir, tmpRepo); err != nil {
			sharedIncidentsRepo.err = err
			return
		}
		files := map[string]string{
			"go.mod": "module example.com/incidents\n\ngo 1.24\n\nrequire (\n" +
				"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
				"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
				"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
				"\tgoa.design/model " + testmodule.HighbayVersion(t, "goa.design/model") + "\n" +
				")\n",
		}
		if walkErr := filepath.WalkDir(tmpRepo, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, relErr := filepath.Rel(tmpRepo, path)
			if relErr != nil {
				return relErr
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			files[filepath.ToSlash(rel)] = string(data)
			return nil
		}); walkErr != nil {
			sharedIncidentsRepo.err = walkErr
			return
		}
		tidied := testmodule.Tidy(t, files)
		for _, manifest := range []string{"go.mod", "go.sum"} {
			if err := os.WriteFile(filepath.Join(tmpRepo, manifest), []byte(tidied[manifest]), 0o600); err != nil {
				sharedIncidentsRepo.err = err
				return
			}
		}
		productionBuildGit(t, tmpRepo, "init", "-b", "main")
		productionBuildGit(t, tmpRepo, "add", ".")
		productionBuildGit(t, tmpRepo, "commit", "-m", "Seed incidents_v2")
		sharedIncidentsRepo.entries, sharedIncidentsRepo.err = snapshotFixtureTree(tmpRepo)
		if sharedIncidentsRepo.err != nil {
			return
		}
		tmpCards, cardsErr := os.MkdirTemp("", "highbay-incidents-cards-*")
		if cardsErr != nil {
			sharedIncidentsRepo.err = cardsErr
			return
		}
		defer func() {
			if rmErr := os.RemoveAll(tmpCards); rmErr != nil && sharedIncidentsRepo.err == nil {
				sharedIncidentsRepo.err = rmErr
			}
		}()
		cacheDir := os.Getenv("HIGHBAY_TEST_BUILD_CACHE")
		if cacheDir == "" {
			cacheDir = filepath.Join(tmpCards, "cache")
		}
		seedCP, cpErr := New(Options{
			CardsDir:      filepath.Join(tmpCards, "cards"),
			WorkspaceDir:  tmpRepo,
			BuildCacheDir: cacheDir,
			Team:          &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
		})
		if cpErr != nil {
			sharedIncidentsRepo.err = cpErr
			return
		}
		defer func() {
			if closeErr := seedCP.Close(); closeErr != nil && sharedIncidentsRepo.err == nil {
				sharedIncidentsRepo.err = closeErr
			}
		}()
		snapCtx := WithPrincipal(context.Background(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
		sharedIncidentsRepo.headSnap, sharedIncidentsRepo.err = seedCP.GetStudioSnapshot(snapCtx, &genhighbay.GetStudioSnapshotPayload{})
		if sharedIncidentsRepo.err != nil {
			return
		}
		const day2ExampleBlock = "\n\t\tExample(\"sev2_cursor_pagination\", \"Day-2: Paginate >50 error spans via next_cursor without dropping release tags\", func() {\n" +
			"\t\t\tInput(`POST /webhooks/alerts {\"service_slug\":\"checkout\",\"severity\":\"sev2\",\"symptom\":\"75 anomalous error spans\"}`)\n" +
			"\t\t\tStepValue(\"agent_triages\", `read_error_spans(cursor=\"page_2\") -> 25 remaining spans inspected cleanly`)\n" +
			"\t\t\tExpect(`All 75 spans paginated across 2 bounded windows before proposing rollback`)\n" +
			"\t\t\tKind(\"deterministic\")\n" +
			"\t\t})"
		day2Authored := make(map[string]string, len(files))
		for k, v := range files {
			if k != "go.mod" && k != "go.sum" {
				day2Authored[k] = v
			}
		}
		headEval, headEvalErr := seedCP.evaluator.EvaluateSystem(context.Background(), day2Authored, map[string]string{
			"go.mod": tidied["go.mod"],
			"go.sum": tidied["go.sum"],
		})
		if headEvalErr != nil {
			sharedIncidentsRepo.err = headEvalErr
			return
		}
		sharedIncidentsRepo.headEval = headEval
		headAuthored := maps.Clone(day2Authored)
		origStories := day2Authored["design/stories/incidents.go"]
		day2Stories := strings.TrimSuffix(origStories, "\t\t})\n\t})\n})\n") + "\t\t})" + day2ExampleBlock + "\n\t})\n})\n"
		day2Authored["design/stories/incidents.go"] = day2Stories
		sharedIncidentsRepo.day2StoriesSource = day2Stories

		origIntakeDesign := day2Authored["services/intake/design/design.go"]
		day2IntakeDesign := strings.Replace(
			origIntakeDesign,
			"Attribute(\"cursor\", String, \"Opaque pagination cursor.\")",
			"Attribute(\"cursor\", String, \"Opaque pagination cursor.\")\n\t\t\tAttribute(\"release_tag\", String, \"Optional release tag filter.\")",
			1,
		)
		day2IntakeDesign = strings.Replace(
			day2IntakeDesign,
			"Attribute(\"cursor\", String, \"Pagination cursor.\")",
			"Attribute(\"cursor\", String, \"Pagination cursor.\")\n\t\t\tAttribute(\"release_tag\", String, \"Optional release tag filter.\")",
			1,
		)
		day2Authored["services/intake/design/design.go"] = day2IntakeDesign

		day2Authored["docs/design/intake.md"] = strings.Replace(
			day2Authored["docs/design/intake.md"],
			"paginates spans with `BoundedResult`",
			"filters spans by optional `release_tag` and paginates windows with `BoundedResult`",
			1,
		)

		day2Eval, day2Err := seedCP.evaluator.EvaluateSystem(context.Background(), day2Authored, map[string]string{
			"go.mod": tidied["go.mod"],
			"go.sum": tidied["go.sum"],
		})
		if day2Err != nil {
			sharedIncidentsRepo.err = day2Err
			return
		}
		sharedIncidentsRepo.day2Eval = day2Eval
		sharedIncidentsRepo.day2TraceTicks = day2Eval.TraceTicks
		sharedIncidentsRepo.day2Services = designeval.AffectedServices(headEval, day2Eval, headAuthored, day2Authored)
		sharedIncidentsRepo.ready = true
	})
	require.NoError(t, sharedIncidentsRepo.err)
	require.Truef(t, sharedIncidentsRepo.ready, "shared incidents repo setup failed in %s", sharedIncidentsRepo.owner)
	dst := filepath.Join(t.TempDir(), "incidents")
	require.NoError(t, materializeFixtureTree(dst, sharedIncidentsRepo.entries))
	return dst
}

// copyDirContents recursively copies regular files from src to dst.
func copyDirContents(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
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
