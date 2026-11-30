// This file tests System Studio repository_head C4 layout overlays,
// WriteBaselineLayout worktree safety, per-card diagram/layout.json Git merge
// commits, and shared UI fixture conformance to generated Goa JSON decoders.
package controlplane

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testmodule"
)

type (
	// cachedIncidentsRepo memoizes a committed incidents_v2 Git repository tree
	// so repository_head Studio tests reuse one evaluated module layout.
	cachedIncidentsRepo struct {
		// once guards one-time construction of entries.
		once sync.Once
		// entries holds the committed repository files copied into per-test temp dirs.
		entries []cachedFixtureTreeEntry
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

	// Restoring the tracked file permits WriteBaselineLayout to write diagram/layout.json.
	require.NoError(t, os.WriteFile(readmePath, origGoMod, 0o600))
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
// Goa's generated JSON decoders.
func TestStudioFixturesConformToGeneratedHTTPDecoders(t *testing.T) {
	t.Parallel()

	fixturesDir := filepath.Join("..", "..", "ui", "checkpoint", "src", "fixtures")
	entries, err := os.ReadDir(fixturesDir)
	require.NoError(t, err)
	var jsonNames []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".json" {
			jsonNames = append(jsonNames, entry.Name())
		}
	}
	require.Len(t, jsonNames, 8)

	for _, name := range jsonNames {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(fixturesDir, name))
			require.NoError(t, err)
			var env studioFixtureEnvelope
			require.NoError(t, json.Unmarshal(raw, &env))
			assert.NotEmpty(t, env.Name)

			studio, err := genhighbay.DecodeStudioSnapshotResult(env.Studio)
			require.NoError(t, err, "studio snapshot decoder")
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
	})
	require.NoError(t, sharedIncidentsRepo.err)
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
