package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
)

type (
	// fakeInitGenerator is an in-memory scaffold.Generator test double that returns a minimal generated file.
	fakeInitGenerator struct {
		// pkg is the Go package name emitted in the stub generated file.
		pkg string
	}
)

const (
	// testHighbayVersion is a canonical Highbay module pseudo-version used in workspace unit tests.
	testHighbayVersion = testmodule.PublishedHighbayVersion
	// fakeInitialCommit is the synthetic initial Git commit hash returned by fakeInitRunner.
	fakeInitialCommit = "1111111111111111111111111111111111111111"
)

// TestNewValidatesHighbayVersionAndWorkspaceSeparation verifies that New rejects non-canonical
// HighbayVersion values and CardsDir paths inside WorkspaceDir.
func TestNewValidatesHighbayVersionAndWorkspaceSeparation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	wsDir := filepath.Join(root, "workspace")
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	// Invalid HighbayVersion is rejected at startup.
	_, err := newControlPlaneFixture(Options{
		Team:           testTeamBinding(),
		CardsDir:       filepath.Join(root, "cards-bad-ver"),
		WorkspaceDir:   wsDir,
		HighbayVersion: "(devel)",
	})
	require.ErrorContains(t, err, "must be a canonical semantic version")

	// CardsDir inside WorkspaceDir is rejected at startup.
	_, err = newControlPlaneFixture(Options{
		Team:           testTeamBinding(),
		CardsDir:       filepath.Join(wsDir, ".highbay", "cards"),
		WorkspaceDir:   wsDir,
		HighbayVersion: testHighbayVersion,
	})
	require.ErrorContains(t, err, "must be outside the workspace")
}

// TestWorkspaceWALReconciliationStates verifies startup reconciliation of workspace.json
// across unstarted-WAL abort, ambiguous-WAL preservation, published-inode
// finalization, and volume/inode/marker mismatch refusal states.
func TestWorkspaceWALReconciliationStates(t *testing.T) {
	t.Parallel()

	const testToken = "0123456789abcdef0123456789abcdef"
	writeGitMarker := func(t *testing.T, dir, token string) {
		t.Helper()
		gitDir := filepath.Join(dir, ".git")
		require.NoError(t, os.MkdirAll(gitDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(gitDir, workspaceGitIDFile), []byte(token), 0o600))
	}

	t.Run("unstarted_child_wal_aborts_without_publishing_into_workspace", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))

		_, _, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		evalStageParent, err := abspath.Eval(stageParent)
		require.NoError(t, err)
		stagedDir := filepath.Join(evalStageParent, ".highbay-init-123")
		require.NoError(t, os.MkdirAll(stagedDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(stagedDir, "go.mod"), []byte("module example.com/shop\n"), 0o600))
		writeGitMarker(t, stagedDir, testToken)
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(stagedDir, &st))

		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: evalStageParent,
			Staging:  ".highbay-init-123",
			VolumeID: volID,
			Token:    testToken,
			Dev:      uint64(st.Dev),
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		assert.Equal(t, filepath.Base(wsDir), filepath.Base(cp.activeWorkspaceDir))
		assert.NoDirExists(t, filepath.Join(wsDir, "shop"), "unstarted child WAL must never rename staging into workspace on restart")
		_, err = os.Stat(stagedDir)
		assert.ErrorIs(t, err, os.ErrNotExist, "owned unpublished staging dir is cleaned up")
		_, err = os.Stat(filepath.Join(cardsDir, workspaceRecordFile))
		assert.ErrorIs(t, err, os.ErrNotExist, "uncommitted WAL is removed")
	})

	t.Run("moved_published_child_fails_closed_preserving_wal_and_restores_original_binding", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))
		keepFile := filepath.Join(targetDir, "go.mod")
		require.NoError(t, os.WriteFile(keepFile, []byte("module example.com/shop\n"), 0o600))
		writeGitMarker(t, targetDir, testToken)

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(targetDir, &st))
		// Pending child WAL after atomic rename succeeded (staging already
		// gone) before finalization.
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: stageParent,
			Staging:  ".highbay-init-moved",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		// Owner moves the published child aside before restarting Highbay.
		movedAside := filepath.Join(root, "shop-moved-aside")
		require.NoError(t, os.Rename(targetDir, movedAside))

		opts := Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		}
		_, err = newControlPlaneFixture(opts)
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile), "WAL binding must be preserved while child is moved aside")

		// Restoring the original child restores and finalizes the exact binding.
		require.NoError(t, os.Rename(movedAside, targetDir))
		cp, err := newControlPlaneFixture(opts)
		require.NoError(t, err)
		defer cp.Close()

		gotDir, gotDev, gotIno := cp.currentWorkspaceTarget()
		assert.Equal(t, "shop", filepath.Base(gotDir))
		assert.Equal(t, liveDev, gotDev)
		assert.Equal(t, st.Ino, gotIno)
		var finalized workspaceFile
		rawFinal, err := os.ReadFile(filepath.Join(cardsDir, workspaceRecordFile))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(rawFinal, &finalized))
		assert.Equal(t, workspaceFile{Dir: "shop", VolumeID: volID, Token: testToken, Dev: liveDev, Ino: st.Ino}, finalized)
	})

	t.Run("ambiguous_wal_with_missing_target_and_missing_stage_fails_closed_preserving_wal", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))

		_, liveDev, wsIno, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		evalStageParent, err := abspath.Eval(stageParent)
		require.NoError(t, err)
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: evalStageParent,
			Staging:  ".highbay-init-missing",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      wsIno + 1,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile), "ambiguous WAL must be preserved rather than dropping a moved project binding")
	})

	t.Run("unstarted_child_wal_with_foreign_target_and_owned_staging_preserves_target_and_cleans_staging", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))

		targetKeep := filepath.Join(targetDir, "keep-target.txt")
		require.NoError(t, os.WriteFile(targetKeep, []byte("user-target"), 0o644))

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		evalStageParent, err := abspath.Eval(stageParent)
		require.NoError(t, err)
		ownedStageDir := filepath.Join(evalStageParent, ".highbay-init-owned")
		require.NoError(t, os.MkdirAll(ownedStageDir, 0o700))
		writeGitMarker(t, ownedStageDir, testToken)
		var stageStat unix.Stat_t
		require.NoError(t, unix.Lstat(ownedStageDir, &stageStat))

		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: evalStageParent,
			Staging:  ".highbay-init-owned",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      stageStat.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		assert.Equal(t, filepath.Base(wsDir), filepath.Base(cp.activeWorkspaceDir))
		_, err = os.Stat(filepath.Join(cardsDir, workspaceRecordFile))
		assert.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(ownedStageDir)
		assert.ErrorIs(t, err, os.ErrNotExist)
		gotTarget, err := os.ReadFile(targetKeep)
		require.NoError(t, err)
		assert.Equal(t, "user-target", string(gotTarget))
	})

	t.Run("published_target_matches_wal_inode_finalizes_record", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))
		writeGitMarker(t, targetDir, testToken)

		_, _, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(targetDir, &st))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: stageParent,
			Staging:  ".highbay-init-456",
			VolumeID: volID,
			Token:    testToken,
			Dev:      uint64(st.Dev),
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		assert.Equal(t, "shop", filepath.Base(cp.activeWorkspaceDir))
		var wf workspaceFile
		rawWAL, err := os.ReadFile(filepath.Join(cardsDir, workspaceRecordFile))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(rawWAL, &wf))
		assert.Equal(t, workspaceFile{Dir: "shop", VolumeID: volID, Token: testToken, Dev: uint64(st.Dev), Ino: st.Ino}, wf)
	})

	t.Run("published_target_finalizes_across_device_id_shift_with_matching_volume_id", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))
		writeGitMarker(t, targetDir, testToken)

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		if volID == "" {
			t.Skip("filesystem reports no durable volume ID")
		}
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(targetDir, &st))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: stageParent,
			Staging:  ".highbay-init-reboot",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev ^ 0x4,
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		gotDir, gotDev, gotIno := cp.currentWorkspaceTarget()
		assert.Equal(t, "shop", filepath.Base(gotDir))
		assert.Equal(t, liveDev, gotDev)
		assert.Equal(t, st.Ino, gotIno)
		var wf workspaceFile
		rawWAL, err := os.ReadFile(filepath.Join(cardsDir, workspaceRecordFile))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(rawWAL, &wf))
		assert.Equal(t, workspaceFile{Dir: "shop", VolumeID: volID, Token: testToken, Dev: liveDev, Ino: st.Ino}, wf)
	})

	t.Run("ambiguous_wal_with_foreign_target_and_foreign_staging_fails_closed_preserving_all", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))

		evalStageParent, err := abspath.Eval(stageParent)
		require.NoError(t, err)
		foreignStageDir := filepath.Join(evalStageParent, ".highbay-init-foreign")
		require.NoError(t, os.MkdirAll(foreignStageDir, 0o700))
		targetKeep := filepath.Join(targetDir, "keep-target.txt")
		stageKeep := filepath.Join(foreignStageDir, "keep-stage.txt")
		require.NoError(t, os.WriteFile(targetKeep, []byte("user-target"), 0o644))
		require.NoError(t, os.WriteFile(stageKeep, []byte("foreign-stage"), 0o644))

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		otherDir := filepath.Join(root, "unrelated-inode")
		require.NoError(t, os.MkdirAll(otherDir, 0o700))
		var otherStat unix.Stat_t
		require.NoError(t, unix.Lstat(otherDir, &otherStat))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: evalStageParent,
			Staging:  ".highbay-init-foreign",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      otherStat.Ino, // matches neither targetDir nor foreignStageDir
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile))
		gotTarget, err := os.ReadFile(targetKeep)
		require.NoError(t, err)
		assert.Equal(t, "user-target", string(gotTarget))
		gotStage, err := os.ReadFile(stageKeep)
		require.NoError(t, err)
		assert.Equal(t, "foreign-stage", string(gotStage))
	})

	t.Run("committed_wal_with_replaced_target_inode_fails_closed_without_deleting_target", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		targetKeep := filepath.Join(targetDir, "keep.txt")
		require.NoError(t, os.WriteFile(targetKeep, []byte("important"), 0o644))

		_, liveDev, wsIno, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      wsIno, // different inode from targetDir
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "no longer matches the directory Highbay initialized")
		gotTarget, readErr := os.ReadFile(targetKeep)
		require.NoError(t, readErr)
		assert.Equal(t, "important", string(gotTarget))
	})

	t.Run("committed_child_refuses_same_inode_replacement_missing_or_forged_git_marker", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"missing_git_marker", "wrong_git_marker"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				wsDir := filepath.Join(root, "workspace")
				cardsDir := filepath.Join(root, "cards")
				targetDir := filepath.Join(wsDir, "shop")
				require.NoError(t, os.MkdirAll(targetDir, 0o755))
				require.NoError(t, os.MkdirAll(cardsDir, 0o700))
				if mode == "wrong_git_marker" {
					writeGitMarker(t, targetDir, strings.Repeat("f", len(testToken)))
				}

				_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
				require.NoError(t, err)
				var st unix.Stat_t
				require.NoError(t, unix.Lstat(targetDir, &st))
				walBytes, err := json.Marshal(workspaceFile{
					Dir:      "shop",
					VolumeID: volID,
					Token:    testToken,
					Dev:      liveDev,
					Ino:      st.Ino,
				})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

				_, err = newControlPlaneFixture(Options{
					Team:           testTeamBinding(),
					CardsDir:       cardsDir,
					WorkspaceDir:   wsDir,
					HighbayVersion: testHighbayVersion,
				})
				require.ErrorIs(t, err, ErrWorkspaceReplaced)
				assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile))
			})
		}
	})

	t.Run("committed_wal_with_missing_target_fails_closed", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))

		_, liveDev, wsIno, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      wsIno,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "does not exist")
	})

	t.Run("committed_child_record_survives_device_id_shift_with_matching_volume_id", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		writeGitMarker(t, targetDir, testToken)

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		if volID == "" {
			t.Skip("filesystem reports no durable volume ID")
		}
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(targetDir, &st))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev ^ 0x4,
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		gotDir, gotDev, gotIno := cp.currentWorkspaceTarget()
		assert.Equal(t, "shop", filepath.Base(gotDir))
		assert.Equal(t, liveDev, gotDev)
		assert.Equal(t, st.Ino, gotIno)
		_, opened, err := openModuleRootWithIdentity(gotDir, gotDev, gotIno)
		require.NoError(t, err)
		require.NoError(t, opened.Close())
	})

	t.Run("committed_child_record_rejects_different_volume_id", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		writeGitMarker(t, targetDir, testToken)

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		otherVol := "apfs:ffffffffffffffffffffffffffffffff"
		if volID == otherVol {
			otherVol = "apfs:11111111111111111111111111111111"
		}
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(targetDir, &st))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			VolumeID: otherVol,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "different filesystem volume")
	})

	t.Run("committed_child_record_without_volume_id_rejects_shifted_device_id", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		targetDir := filepath.Join(wsDir, "shop")
		require.NoError(t, os.MkdirAll(targetDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		writeGitMarker(t, targetDir, testToken)

		var st unix.Stat_t
		require.NoError(t, unix.Lstat(targetDir, &st))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:   "shop",
			Token: testToken,
			Dev:   uint64(st.Dev) ^ 0x4,
			Ino:   st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "different filesystem volume")
	})

	t.Run("unstarted_child_wal_with_different_volume_id_fails_closed_and_preserves_staging", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		otherVol := "apfs:ffffffffffffffffffffffffffffffff"
		if volID == otherVol {
			otherVol = "apfs:11111111111111111111111111111111"
		}
		evalStageParent, err := abspath.Eval(stageParent)
		require.NoError(t, err)
		stagedDir := filepath.Join(evalStageParent, ".highbay-init-diff-vol")
		require.NoError(t, os.MkdirAll(stagedDir, 0o700))
		writeGitMarker(t, stagedDir, testToken)
		var st unix.Stat_t
		require.NoError(t, unix.Lstat(stagedDir, &st))

		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: evalStageParent,
			Staging:  ".highbay-init-diff-vol",
			VolumeID: otherVol,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      st.Ino,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "different filesystem volume")
		assert.NoDirExists(t, filepath.Join(wsDir, "shop"))
		assert.DirExists(t, stagedDir)
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile))
	})

	t.Run("ambiguous_wal_with_missing_target_and_foreign_staging_fails_closed_preserving_all", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "workspace")
		cardsDir := filepath.Join(root, "cards")
		stageParent := filepath.Join(root, "init-stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		require.NoError(t, os.MkdirAll(cardsDir, 0o700))
		require.NoError(t, os.MkdirAll(stageParent, 0o700))

		evalStageParent, err := abspath.Eval(stageParent)
		require.NoError(t, err)
		foreignStage := filepath.Join(evalStageParent, ".highbay-init-replaced")
		require.NoError(t, os.MkdirAll(foreignStage, 0o700))
		foreignFile := filepath.Join(foreignStage, "foreign.txt")
		require.NoError(t, os.WriteFile(foreignFile, []byte("keep-foreign"), 0o644))

		_, liveDev, _, volID, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		otherDir := filepath.Join(root, "unrelated-inode")
		require.NoError(t, os.MkdirAll(otherDir, 0o700))
		var otherStat unix.Stat_t
		require.NoError(t, unix.Lstat(otherDir, &otherStat))
		walBytes, err := json.Marshal(workspaceFile{
			Dir:      "shop",
			StageDir: evalStageParent,
			Staging:  ".highbay-init-replaced",
			VolumeID: volID,
			Token:    testToken,
			Dev:      liveDev,
			Ino:      otherStat.Ino, // does not match foreignStage
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, workspaceRecordFile), walBytes, 0o600))

		_, err = newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageParent,
			HighbayVersion: testHighbayVersion,
		})
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile))
		gotForeign, err := os.ReadFile(foreignFile)
		require.NoError(t, err)
		assert.Equal(t, "keep-foreign", string(gotForeign))
	})
}

// TestInitProjectErrorAndSpanClassificationAndEndToEndTransition verifies InitProject's
// error contracts, OpenTelemetry span status codes, and in-place workspace transition.
func TestInitProjectErrorAndSpanClassificationAndEndToEndTransition(t *testing.T) {
	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	withTrackedSpans := func(t *testing.T) *tracetest.InMemoryExporter {
		t.Helper()
		exp := tracetest.NewInMemoryExporter()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
		prev := otel.GetTracerProvider()
		otel.SetTracerProvider(tp)
		t.Cleanup(func() {
			otel.SetTracerProvider(prev)
			require.NoError(t, tp.Shutdown(context.Background()))
		})
		return exp
	}

	t.Run("worked_example_unavailable_when_version_unset", func(t *testing.T) {
		exp := withTrackedSpans(t)
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))

		cp, err := newControlPlaneFixture(Options{
			Team:         testTeamBinding(),
			CardsDir:     filepath.Join(root, "cards"),
			WorkspaceDir: wsDir,
		})
		require.NoError(t, err)
		defer cp.Close()

		shopModule := "example.com/shop"
		_, err = cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
			ModulePath:    &shopModule,
			WorkedExample: true,
		})
		var svcErr *goa.ServiceError
		require.ErrorAs(t, err, &svcErr)
		assert.Equal(t, "not_implemented", svcErr.Name)
		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Unset, spans[0].Status.Code)
		entries, err := os.ReadDir(wsDir)
		require.NoError(t, err)
		assert.Empty(t, entries, "refusing the worked example leaves the workspace empty")
	})

	t.Run("invalid_input_returns_unprocessable_with_unset_span_status", func(t *testing.T) {
		exp := withTrackedSpans(t)
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       filepath.Join(root, "cards"),
			WorkspaceDir:   wsDir,
			InitStageDir:   filepath.Join(root, "stage"),
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		badDir := "../escape"
		strPtr := func(s string) *string { return &s }
		cases := []struct {
			name       string
			modulePath *string
			dir        *string
			wantErr    string
		}{
			{"explicit_module_bad_dir", strPtr("example.com/shop"), &badDir, "direct child directory"},
			{"omitted_module_bad_dir", nil, &badDir, "single child directory name"},
			{"blank_module_path", strPtr("   "), nil, "module_path must not be blank"},
			{"not_a_path", strPtr("not a path"), nil, "module_path"},
			{"hyphenated_service", strPtr("example.com/my-shop"), nil, "must end in a service name"},
			{"uppercase_service", strPtr("example.com/Shop"), nil, "must end in a service name"},
			{"digit_prefix_service", strPtr("example.com/1shop"), nil, "must end in a service name"},
			{"keyword_service", strPtr("example.com/func"), nil, "must end in a service name"},
			{"main_service", strPtr("example.com/main"), nil, "must end in a service name"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
					ModulePath: tc.modulePath,
					Dir:        tc.dir,
				})
				var svcErr *goa.ServiceError
				require.ErrorAs(t, err, &svcErr)
				assert.Equal(t, "unprocessable", svcErr.Name)
				assert.ErrorContains(t, err, tc.wantErr)
			})
		}
		spans := exp.GetSpans()
		require.Len(t, spans, len(cases))
		for _, span := range spans {
			assert.Equal(t, codes.Unset, span.Status.Code)
		}
	})

	t.Run("corrupt_card_in_precondition_scan_fails_with_internal_fault", func(t *testing.T) {
		exp := withTrackedSpans(t)
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		cardsDir := filepath.Join(root, "cards")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   filepath.Join(root, "stage"),
			HighbayVersion: testHighbayVersion,
		})
		require.NoError(t, err)
		defer cp.Close()

		corruptCardName := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.json"
		require.NoError(t, os.WriteFile(filepath.Join(cardsDir, corruptCardName), []byte(`{"card":{}}trailing`), 0o600))

		shopModule := "example.com/shop"
		_, err = cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
			ModulePath: &shopModule,
		})
		var svcErr *goa.ServiceError
		require.ErrorAs(t, err, &svcErr)
		assert.True(t, svcErr.Fault, "corrupt card must return a Goa Fault ServiceError")
		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Error, spans[0].Status.Code)
	})

	t.Run("init_fault_returns_http_500_and_mcp_internal_error_without_leaking_log_path_or_tail", func(t *testing.T) {
		exp := withTrackedSpans(t)
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		cardsDir := filepath.Join(root, "cards")
		stageDir := filepath.Join(root, "stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))

		const (
			secretLogPath = "/private/operator/init-stage/secret-tidy.log"
			secretTail    = "SECRET_COMPILER_TAIL_TOKEN_98765"
		)
		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageDir,
			HighbayVersion: testHighbayVersion,
			InitRunner: func(_ context.Context, _, _ string, args ...string) error {
				return &scaffold.StepError{
					Args:   args,
					Module: ".",
					Log:    secretLogPath,
					Tail:   secretTail,
					Err:    errors.New("exit status 1"),
				}
			},
			NewGenerator: func() scaffold.Generator {
				return &fakeInitGenerator{pkg: "shop"}
			},
		})
		require.NoError(t, err)
		defer cp.Close()

		handler := NewHTTPHandler(cp, func(_ *http.Request) (Principal, error) {
			return Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide}, nil
		})

		// 1. Verify HTTP POST /workspace/init returns 500 Fault without leaking Log or Tail.
		httpReq := httptest.NewRequest(http.MethodPost, "/workspace/init", strings.NewReader(`{"module_path":"example.com/shop"}`))
		httpReq.Header.Set("Content-Type", "application/json")
		httpRec := httptest.NewRecorder()
		handler.ServeHTTP(httpRec, httpReq)
		assert.Equal(t, http.StatusInternalServerError, httpRec.Code)
		rawHTTPBody, err := io.ReadAll(httpRec.Body)
		require.NoError(t, err)
		assert.NotContains(t, string(rawHTTPBody), secretLogPath)
		assert.NotContains(t, string(rawHTTPBody), secretTail)
		var errResp goahttp.ErrorResponse
		require.NoError(t, json.Unmarshal(rawHTTPBody, &errResp))
		assert.True(t, errResp.Fault)
		assert.Contains(t, errResp.Message, "go mod tidy")

		// Short/empty explicit module_path is rejected structurally with HTTP 400 (MinLength(3)).
		shortReq := httptest.NewRequest(http.MethodPost, "/workspace/init", strings.NewReader(`{"module_path":""}`))
		shortReq.Header.Set("Content-Type", "application/json")
		shortRec := httptest.NewRecorder()
		handler.ServeHTTP(shortRec, shortReq)
		assert.Equal(t, http.StatusBadRequest, shortRec.Code)

		// 2. Verify MCP tools/call init_project returns JSON-RPC -32603 internal error without leaking Log or Tail.
		mcpBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"init_project","arguments":{"module_path":"example.com/shop"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
		mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpBody))
		mcpReq.Header.Set("Content-Type", "application/json")
		mcpReq.Header.Set("Accept", "application/json, text/event-stream")
		mcpReq.Header.Set("MCP-Protocol-Version", "2026-07-28")
		mcpReq.Header.Set("Mcp-Method", "tools/call")
		mcpReq.Header.Set("Mcp-Name", "init_project")
		mcpRec := httptest.NewRecorder()
		handler.ServeHTTP(mcpRec, mcpReq)
		assert.Equal(t, http.StatusInternalServerError, mcpRec.Code)
		rawMCPBody, err := io.ReadAll(mcpRec.Body)
		require.NoError(t, err)
		assert.NotContains(t, string(rawMCPBody), secretLogPath)
		assert.NotContains(t, string(rawMCPBody), secretTail)
		var rpcResp struct {
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rawMCPBody, &rpcResp))
		require.NotNil(t, rpcResp.Error, "MCP response must contain a JSON-RPC error object: %s", string(rawMCPBody))
		assert.Equal(t, -32603, rpcResp.Error.Code)

		// 3. Verify the raw diagnostic error is recorded on the server trace spans.
		var initSpans []tracetest.SpanStub
		for _, sp := range exp.GetSpans() {
			if sp.Name == "highbay.controlplane.init_project" {
				initSpans = append(initSpans, sp)
			}
		}
		require.Len(t, initSpans, 2)
		for _, sp := range initSpans {
			assert.Equal(t, codes.Error, sp.Status.Code)
			require.NotEmpty(t, sp.Events)
		}
	})

	t.Run("after_rename_concurrent_target_replacement_fails_closed_and_preserves_replacement_tree", func(t *testing.T) {
		exp := withTrackedSpans(t)
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		cardsDir := filepath.Join(root, "cards")
		stageDir := filepath.Join(root, "stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageDir,
			HighbayVersion: testHighbayVersion,
			InitRunner:     fakeInitRunner,
			NewGenerator: func() scaffold.Generator {
				return &fakeInitGenerator{pkg: "shop"}
			},
		})
		require.NoError(t, err)
		defer cp.Close()

		replacementFile := filepath.Join(wsDir, "shop", "builder.txt")
		cp.initStepHook = func(step string) {
			if step == "after_rename" {
				published := filepath.Join(wsDir, "shop")
				movedAside := filepath.Join(wsDir, "shop-moved-aside")
				require.NoError(t, os.Rename(published, movedAside))
				require.NoError(t, os.MkdirAll(published, 0o755))
				require.NoError(t, os.WriteFile(replacementFile, []byte("builder-owned"), 0o644))
			}
		}

		shopModule := "example.com/shop"
		_, err = cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
			ModulePath: &shopModule,
		})
		var svcErr *goa.ServiceError
		require.ErrorAs(t, err, &svcErr)
		assert.True(t, svcErr.Fault)
		gotReplacement, readErr := os.ReadFile(replacementFile)
		require.NoError(t, readErr)
		assert.Equal(t, "builder-owned", string(gotReplacement))
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile), "WAL binding is preserved when target is replaced after atomic rename")
		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Error, spans[0].Status.Code)

		// Closing and restarting with the replacement in place fails closed
		// without deleting either the replacement or the WAL; restoring the
		// originally published child recovers and finalizes its binding.
		require.NoError(t, cp.Close())
		reopenOpts := Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageDir,
			HighbayVersion: testHighbayVersion,
		}
		_, err = newControlPlaneFixture(reopenOpts)
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.FileExists(t, replacementFile)
		assert.FileExists(t, filepath.Join(cardsDir, workspaceRecordFile))

		require.NoError(t, os.RemoveAll(filepath.Join(wsDir, "shop")))
		require.NoError(t, os.Rename(filepath.Join(wsDir, "shop-moved-aside"), filepath.Join(wsDir, "shop")))
		recovered, err := newControlPlaneFixture(reopenOpts)
		require.NoError(t, err)
		defer recovered.Close()
		assert.Equal(t, "shop", filepath.Base(recovered.currentWorkspaceDir()))
		var finalized workspaceFile
		rawFinal, err := os.ReadFile(filepath.Join(cardsDir, workspaceRecordFile))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(rawFinal, &finalized))
		assert.Equal(t, "shop", finalized.Dir)
		assert.Empty(t, finalized.Staging)
	})

	t.Run("happy_path_publishes_starter_and_updates_active_workspace_in_place", func(t *testing.T) {
		exp := withTrackedSpans(t)
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		cardsDir := filepath.Join(root, "cards")
		stageDir := filepath.Join(root, "stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageDir,
			HighbayVersion: testHighbayVersion,
			InitRunner:     fakeInitRunner,
			NewGenerator: func() scaffold.Generator {
				return &fakeInitGenerator{pkg: "shop"}
			},
		})
		require.NoError(t, err)
		defer cp.Close()

		paddedModule := " \t example.com/shop \n"
		res, err := cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
			ModulePath: &paddedModule,
		})
		require.NoError(t, err)
		assert.Nil(t, res.ServiceName)
		assert.Equal(t, "example.com/shop", res.ModulePath)
		assert.Equal(t, "shop", filepath.Base(res.Dir))
		assert.Equal(t, fakeInitialCommit, res.Commit)
		assert.Equal(t, res.Dir, cp.activeWorkspaceDir)

		var wf workspaceFile
		rawWAL, err := os.ReadFile(filepath.Join(cardsDir, workspaceRecordFile))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(rawWAL, &wf))
		assert.Equal(t, "shop", wf.Dir)
		assert.Empty(t, wf.Staging)

		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Unset, spans[0].Status.Code)
	})
}

// TestInitProjectUsesSavedSourceToProtectAnExistingProject exercises the real
// admission boundary after design files disappear, and permits a pre-init card.
func TestInitProjectUsesSavedSourceToProtectAnExistingProject(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	for _, withSource := range []bool{false, true} {
		name := "empty pre-init card"
		if withSource {
			name = "saved design source"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "workspace")
			require.NoError(t, os.MkdirAll(workspace, 0o755))
			if withSource {
				require.NoError(t, os.Mkdir(filepath.Join(workspace, "design"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(workspace, "design", "design.go"), []byte("package design\n"), 0o644))
			}
			cp := newControlPlane(t, Options{
				CardsDir: filepath.Join(root, "cards"), WorkspaceDir: workspace,
				InitStageDir: filepath.Join(root, "stage"), HighbayVersion: testHighbayVersion,
				InitRunner:   fakeInitRunner,
				NewGenerator: func() scaffold.Generator { return &fakeInitGenerator{pkg: "shop"} },
			})
			if withSource {
				// A legacy card can retain source captured by an older producer.
				// Initialization must still protect that saved input.
				saveDraftSourceCardFixture(t, cp, "chg", map[string]string{"design/design.go": "package design\n"})
			} else {
				_, err := proposeWithBriefFixture(t, cp, alice, "Create a shop.", &genhighbay.ProposeChangePayload{
					ChangeID: "chg", Analysis: refundAnalysis("Create a shop."),
				})
				require.NoError(t, err)
			}
			if withSource {
				// The saved card is now the only evidence of prior design files.
				require.NoError(t, os.Remove(filepath.Join(workspace, "design", "design.go")))
				require.NoError(t, os.Remove(filepath.Join(workspace, "design")))
			}
			shopModule := "example.com/shop"
			result, err := cp.InitProject(alice, &genhighbay.InitProjectPayload{ModulePath: &shopModule})
			if withSource {
				assertServiceError(t, err, "conflict")
				assert.ErrorContains(t, err, "Change Cards that captured existing design files")
				assert.NoDirExists(t, filepath.Join(workspace, "shop"))
			} else {
				require.NoError(t, err)
				physicalProject, err := filepath.EvalSymlinks(filepath.Join(workspace, "shop"))
				require.NoError(t, err)
				assert.Equal(t, physicalProject, result.Dir)
			}
		})
	}
}

// TestCloseDrainsAndCancelsInFlightInitProjectBeforeReleasingLocks verifies that Close cancels
// and waits for an in-flight InitProject before releasing the card store's lock.
func TestCloseDrainsAndCancelsInFlightInitProjectBeforeReleasingLocks(t *testing.T) {
	t.Parallel()
	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	t.Run("close_during_prepare_cancels_context_and_waits_for_init_cleanup", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		cardsDir := filepath.Join(root, "cards")
		stageDir := filepath.Join(root, "stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))

		runnerStarted := make(chan struct{})
		var runnerDone atomic.Bool

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageDir,
			HighbayVersion: testHighbayVersion,
			InitRunner: func(ctx context.Context, dir, logPath string, args ...string) error {
				select {
				case <-runnerStarted:
				default:
					close(runnerStarted)
				}
				<-ctx.Done()
				unexpectedStore, lockErr := openCardStore(cardsDir)
				if unexpectedStore != nil {
					assert.NoError(t, unexpectedStore.files.Close())
				}
				assert.ErrorContains(t, lockErr, "in use by another process")
				runnerDone.Store(true)
				return ctx.Err()
			},
			NewGenerator: func() scaffold.Generator {
				return &fakeInitGenerator{pkg: "shop"}
			},
		})
		require.NoError(t, err)

		initDone := make(chan error, 1)
		go func() {
			shopModule := "example.com/shop"
			_, initErr := cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
				ModulePath: &shopModule,
			})
			initDone <- initErr
		}()

		select {
		case <-runnerStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for InitRunner to start")
		}
		require.NoError(t, cp.Close())
		var initErr error
		select {
		case initErr = <-initDone:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for InitProject to finish")
		}
		require.Error(t, initErr)
		assert.True(t, runnerDone.Load(), "Close must wait for InitProject to finish before returning")
	})

	t.Run("close_at_after_wal_waits_for_publication_and_wal_finalization", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		wsDir := filepath.Join(root, "ws")
		cardsDir := filepath.Join(root, "cards")
		stageDir := filepath.Join(root, "stage")
		require.NoError(t, os.MkdirAll(wsDir, 0o755))

		atAfterWAL := make(chan struct{})
		releaseHook := make(chan struct{})
		var releaseClosed atomic.Bool
		releaseBarrier := func() {
			if releaseClosed.CompareAndSwap(false, true) {
				close(releaseHook)
			}
		}
		t.Cleanup(releaseBarrier)

		cp, err := newControlPlaneFixture(Options{
			Team:           testTeamBinding(),
			CardsDir:       cardsDir,
			WorkspaceDir:   wsDir,
			InitStageDir:   stageDir,
			HighbayVersion: testHighbayVersion,
			InitRunner:     fakeInitRunner,
			NewGenerator: func() scaffold.Generator {
				return &fakeInitGenerator{pkg: "shop"}
			},
		})
		require.NoError(t, err)
		cp.initStepHook = func(step string) {
			switch step {
			case "after_wal":
				close(atAfterWAL)
				<-releaseHook
			case "after_rename":
				// Shutdown has begun, but publication's WAL is not finalized yet.
				unexpected, lockErr := openCardStore(cardsDir)
				if unexpected != nil {
					assert.NoError(t, unexpected.files.Close())
				}
				assert.ErrorContains(t, lockErr, "in use by another process")
			}
		}

		initDone := make(chan error, 1)
		go func() {
			shopModule := "example.com/shop"
			_, initErr := cp.InitProject(aliceCtx, &genhighbay.InitProjectPayload{
				ModulePath: &shopModule,
			})
			initDone <- initErr
		}()

		select {
		case <-atAfterWAL:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for after_wal hook")
		}
		closeDone := make(chan error, 1)
		go func() {
			closeDone <- cp.Close()
		}()

		select {
		case <-cp.serverCtx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not begin cancellation")
		}
		// Release the after_wal barrier so InitProject finishes rename + WAL finalization
		// while Close waits to acquire workspaceMu before releasing the card lock.
		releaseBarrier()
		select {
		case err := <-initDone:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for InitProject to complete")
		}
		select {
		case err := <-closeDone:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Close to complete")
		}

		// The actual card lock is available only after publication and cleanup.
		reopened, err := newControlPlaneFixture(Options{Team: testTeamBinding(), CardsDir: cardsDir, WorkspaceDir: wsDir})
		require.NoError(t, err)
		defer reopened.Close()
		physicalProject, err := filepath.EvalSymlinks(filepath.Join(wsDir, "shop"))
		require.NoError(t, err)
		assert.Equal(t, physicalProject, reopened.activeWorkspaceDir)
		raw, err := os.ReadFile(filepath.Join(cardsDir, workspaceRecordFile))
		require.NoError(t, err)
		var saved workspaceFile
		require.NoError(t, json.Unmarshal(raw, &saved))
		assert.Empty(t, saved.Staging)
	})
}

// TestCP1WorkspaceDesignSourceProvenanceAcrossProposeReviseAndReopen verifies that
// a workspace-derived Change Card records the bound workspace's design/*.go
// and records the updated files again on ReviseChange after the control plane
// is reopened. The design source is saved and hashed into
// request_revision; nothing interprets it. The authored evaluated snapshot
// isolates this persistence contract from the compiler's extraction contract.
func TestCP1WorkspaceDesignSourceProvenanceAcrossProposeReviseAndReopen(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	opts := Options{WorkspaceDir: project, CardsDir: t.TempDir()}
	guide, user := asCaller("alice@example.com", CallerGuide), asCaller("alice@example.com", CallerUser)
	designV1 := "// v1 workspace design\n" + architectureTestDesign
	designV2 := "// v2 workspace design\n" + strings.ReplaceAll(architectureTestDesign, `"orders"`, `"shipping"`)
	files := goaGoaAIDSLFixture(t, designV1)
	writeWorkspaceFiles(t, project, files)
	first := newControlPlane(t, opts)
	refreshed := seedArchitectureRefreshForTest(t, first, guide, "orders")
	card, err := proposeWithBriefFixture(t, first, guide, "Route refunds under $50 automatically.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-workspace-origin",
		Analysis: refundAnalysis("Route refunds under $50 automatically."), StoryRefreshOpID: refreshed.OpID,
	})
	require.NoError(t, err)
	unconfirmed, err := first.PreviewArchitecture(user, &genhighbay.PreviewArchitecturePayload{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	require.NoError(t, err, "the user reads the architecture before confirming")
	assert.Equal(t, "orders", unconfirmed.SystemName)
	makeAgreeable(t, first, card.ChangeID, "refund")
	card = mustGetChange(t, first, user, card.ChangeID)
	card, err = first.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Answers: map[string]string{}, Examples: card.Examples,
	})
	require.NoError(t, err)
	original := loadMetadataRecord(t, first, card.ChangeID)
	assert.Contains(t, authoredDesignFixture(t, first, original.designCommit)["design/design.go"], "v1 workspace design")
	require.NotNil(t, original.architecture)
	assert.Empty(t, original.stories, "a Goa-only design has zero Stories")
	require.NoError(t, first.Close())

	// Neither later project edits nor an unreadable draft can change the saved
	// source, module, topology or history of a revision that omits a new op.
	writeWorkspaceFiles(t, project, map[string]string{"go.mod": "broken module", "design/design.go": designV2})
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), map[string]string{"design/design.go": "not Go"})
	second := newControlPlane(t, opts)
	kept, err := testchange.OpenedDesignCard(second.ReviseChange(guide, revisionPayload(card.ChangeID, card.RequestRevision, "Route refunds with review", card.Examples[0].ID)))
	require.NoError(t, err)
	require.NotNil(t, kept.ProposedRevision)
	saved := loadMetadataRecord(t, second, card.ChangeID).latest()
	assert.Equal(t, original.designCommit, saved.designCommit)
	assert.Equal(t, original.stories, saved.stories)
	assert.Equal(t, original.architecture, saved.architecture)
	assert.Equal(t, original.madeFrom, saved.madeFrom)
	preview, err := second.PreviewArchitecture(guide, &genhighbay.PreviewArchitecturePayload{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, "orders", preview.SystemName, "the confirmed revision stays previewable beside its proposal")
	assert.Equal(t, card.RequestRevision, preview.RequestRevision)
	assert.NotEmpty(t, preview.Containers)

	// An explicit new refresh replaces the whole group. Project files remain
	// broken, and edits after that refresh still cannot alter its adoption.
	nextFiles := maps.Clone(files)
	nextFiles["design/design.go"] = designV2
	nextFiles["go.mod"] += "\n// evaluated second snapshot\n"
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), nextFiles)
	refreshed = seedArchitectureRefreshForTest(t, second, guide, "shipping")
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), map[string]string{"design/design.go": "not Go"})
	next := revisionPayload(card.ChangeID, kept.ProposedRevision.RequestRevision, "Route shipping refunds with review", kept.ProposedRevision.Examples[0].ID)
	next.Analysis.PreservedBehaviors = card.PreservedBehaviors
	next.StoryRefreshOpID = refreshed.OpID
	revised, err := testchange.OpenedDesignCard(second.ReviseChange(guide, next))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	replaced := loadMetadataRecord(t, second, card.ChangeID).latest()
	assert.Contains(t, authoredDesignFixture(t, second, replaced.designCommit)["design/design.go"], "v2 workspace design")
	assert.Equal(t, "shipping", replaced.architecture.SystemName)
	assert.Equal(t, *refreshed.SnapshotDigest, replaced.architecture.DesignDigest)
	assert.Equal(t, nextFiles["go.mod"], readDesignFixture(t, second, replaced.designCommit)["go.mod"])
	assert.NotEqual(t, original.designCommit, replaced.designCommit)
	assert.NotEqual(t, original.madeFrom, replaced.madeFrom)
	proposalPreview, err := second.PreviewArchitecture(user, &genhighbay.PreviewArchitecturePayload{
		ChangeID: card.ChangeID, RequestRevision: revised.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err, "the waiting proposal's architecture is readable before adopting it")
	assert.Equal(t, "shipping", proposalPreview.SystemName)
	inForce, err := second.PreviewArchitecture(user, &genhighbay.PreviewArchitecturePayload{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, "orders", inForce.SystemName, "the confirmed revision keeps its own architecture while a proposal waits")
	replacedPreview, err := second.PreviewArchitecture(user, &genhighbay.PreviewArchitecturePayload{
		ChangeID: card.ChangeID, RequestRevision: kept.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, "orders", replacedPreview.SystemName, "a replaced proposal shows its own architecture")
	makeAgreeable(t, second, card.ChangeID, "shipping-refund")
	revised = mustGetChange(t, second, user, card.ChangeID)
	adopted, err := second.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: revised.ProposedRevision.RequestRevision,
		Answers: map[string]string{}, Examples: revised.ProposedRevision.Examples,
	})
	require.NoError(t, err)
	finalPreview, err := second.PreviewArchitecture(guide, &genhighbay.PreviewArchitecturePayload{ChangeID: card.ChangeID, RequestRevision: adopted.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, "shipping", finalPreview.SystemName)
	earlier, err := second.PreviewArchitecture(asCaller("alice@example.com", CallerBuilder), &genhighbay.PreviewArchitecturePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err, "a Builder whose build is from the earlier version can still read it")
	assert.Equal(t, card.RequestRevision, earlier.RequestRevision)
	assert.Equal(t, "orders", earlier.SystemName)
	require.NoError(t, second.Close())
	third := newControlPlane(t, opts)
	reopened, err := third.PreviewArchitecture(guide, &genhighbay.PreviewArchitecturePayload{ChangeID: card.ChangeID, RequestRevision: adopted.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, finalPreview, reopened, "saved architecture survives restart with both folders still changed")
}

// Generate returns stub API sources and, for a Studio system, its implementation package.
func (g *fakeInitGenerator) Generate(_ context.Context, snapshot designeval.ModuleSnapshot) (map[string][]byte, error) {
	sources := map[string][]byte{"gen/goa.json": []byte("{}")}
	if _, example := snapshot.Files["services/"+g.pkg+"/design/design.go"]; example {
		sources["gen/"+g.pkg+"/service.go"] = []byte("package " + g.pkg + "\n")
		sources["services/"+g.pkg+"/dependencies_gen.go"] = []byte("package " + g.pkg + "\n\ntype Dependencies struct{}\n")
	}
	return sources, nil
}

// GenerateSystemSuite returns a stub file for the adjacent evaluator module.
func (g *fakeInitGenerator) GenerateSystemSuite(
	ctx context.Context, _, _ *os.Root, files map[string]string, _ string,
) (map[string][]byte, error) {
	return g.Generate(ctx, designeval.ModuleSnapshot{Files: files})
}

// Close satisfies scaffold.Generator.
func (g *fakeInitGenerator) Close() error {
	return nil
}

// fakeInitRunner writes a synthetic command log, creates `.git` on "git init",
// creates go.sum on "go mod tidy" invocations, and writes fakeInitialCommit on
// "git rev-parse".
func fakeInitRunner(_ context.Context, dir, logPath string, args ...string) error {
	if slices.Contains(args, "rev-parse") {
		return os.WriteFile(logPath, []byte(fakeInitialCommit+"\n"), 0o600)
	}
	if err := os.WriteFile(logPath, []byte("ok\n"), 0o600); err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "git" && slices.Contains(args, "init") {
		return os.MkdirAll(filepath.Join(dir, ".git"), 0o700)
	}
	if len(args) > 2 && args[2] == "tidy" {
		return os.WriteFile(filepath.Join(dir, "go.sum"), []byte("sum\n"), 0o644)
	}
	return nil
}
