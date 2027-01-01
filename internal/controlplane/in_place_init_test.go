package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/mod/module"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitenv"
	"github.com/goadesign/highbay/internal/scaffold"
)

// TestInPlaceInitPublishesGitLastAndPreservesFiles uses real Git to confirm
// the starter history remains readable after restart and its first draft can
// prepare the test module without an adoption baseline.
func TestInPlaceInitPublishesGitLastAndPreservesFiles(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	for _, name := range []string{".codex", ".cursor", ".gemini", ".agents", ".vscode", "shop"} {
		dir := filepath.Join(opts.WorkspaceDir, name)
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "settings"), []byte(name), 0o600))
	}
	claudeSettings := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(claudeSettings, "settings"), []byte(".claude"), 0o600))
	require.NoError(t, os.Symlink(claudeSettings, filepath.Join(opts.WorkspaceDir, ".claude")))
	for _, name := range []string{".mcp.json", ".DS_Store", "prompt.txt", "SPEC.md", "README.md", ".env"} {
		require.NoError(t, os.WriteFile(filepath.Join(opts.WorkspaceDir, name), []byte(name), 0o600))
	}
	opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
		if args[0] != "git" {
			return fakeInitRunner(ctx, dir, logPath, args...)
		}
		out, err := inPlaceTestGit(ctx, dir, args[1:]...).CombinedOutput()
		if err != nil {
			return err
		}
		return os.WriteFile(logPath, out, 0o600)
	}
	cp := newControlPlane(t, opts)
	var pending workspaceFile
	var moves int
	cp.initStepHook = func(step string) {
		switch step {
		case "after_wal":
			pending = pendingInPlaceRecord(t, cp)
		case "after_in_place_move":
			moves++
			if moves < len(pending.Entries) {
				assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
			}
		}
	}
	result, err := initInPlaceForTest(cp)
	require.NoError(t, err)
	assert.Equal(t, opts.WorkspaceDir, result.Dir)
	assert.Nil(t, result.ServiceName)
	assert.Equal(t, len(pending.Entries), moves)
	require.NotEmpty(t, pending.Entries)
	assert.Equal(t, ".git", pending.Entries[len(pending.Entries)-1].Name)
	assert.NoDirExists(t, filepath.Join(pending.StageDir, pending.Staging))
	assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, inPlaceTxFile))
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	root, dev, ino := reopened.currentWorkspaceTarget()
	assert.Equal(t, result.Dir, root)
	assert.Equal(t, pending.WSDev, dev)
	assert.Equal(t, pending.WSIno, ino)
	wf, ok, err := reopened.readWorkspaceRecord()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, workspaceFile{
		Dir:      ".",
		VolumeID: reopened.initialWorkspaceVolumeID,
		Token:    pending.Token,
		InPlace:  true,
		WSDev:    dev,
		WSIno:    ino,
	}, wf)
	gitMarker, err := os.ReadFile(filepath.Join(root, ".git", workspaceGitIDFile))
	require.NoError(t, err)
	assert.Equal(t, pending.Token, string(gitMarker))
	statusOut, err := inPlaceTestGit(t.Context(), root, "status", "--porcelain").Output()
	require.NoError(t, err)
	assert.NotContains(t, string(statusOut), workspaceGitIDFile)
	assert.NotContains(t, string(statusOut), inPlaceTxFile)
	head, err := inPlaceTestGit(t.Context(), root, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	assert.Equal(t, result.Commit, strings.TrimSpace(string(head)))
	link, err := os.Readlink(filepath.Join(root, ".claude"))
	require.NoError(t, err)
	assert.Equal(t, claudeSettings, link)
	tracked, err := inPlaceTestGit(t.Context(), root, "ls-files").Output()
	require.NoError(t, err)
	assert.Contains(t, string(tracked), "go.mod\n")
	for _, name := range []string{
		".claude/settings", ".codex/settings", ".cursor/settings", ".gemini/settings", ".agents/settings",
		".vscode/settings", "shop/settings", ".mcp.json", ".DS_Store", "prompt.txt", "SPEC.md", "README.md", ".env",
	} {
		content, err := os.ReadFile(filepath.Join(root, name))
		require.NoError(t, err)
		assert.Equal(t, strings.TrimSuffix(name, "/settings"), string(content))
		assert.NotContains(t, string(tracked), name)
	}
	_, err = initInPlaceForTest(reopened)
	assert.True(t, isConflictError(err), "%v", err)
	draft, err := reopened.UpdateDraft(inPlaceTestGuide())
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(draft.DraftFolder, scaffold.SuiteDir, "go.mod"))
	assert.NoDirExists(t, filepath.Join(root, scaffold.SuiteDir))
	require.NoError(t, reopened.Close())

	// A new directory at the old path cannot inherit the stored binding.
	require.NoError(t, os.Rename(root, root+"-saved"))
	require.NoError(t, os.Mkdir(root, 0o755))
	_, err = newControlPlaneFixture(opts)
	require.ErrorIs(t, err, ErrWorkspaceReplaced)
	assert.ErrorContains(t, err, "no longer matches the directory Highbay initialized")
	assert.DirExists(t, filepath.Join(root+"-saved", ".git"))
	assert.NoDirExists(t, filepath.Join(root, ".git"))
}

// TestInPlaceInitConflictsBeforeWAL covers the root preflight, including a
// destination that appears during generation and a generated name that
// collides with an otherwise allowed entry.
func TestInPlaceInitConflictsBeforeWAL(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		".git", ".gitignore", "AGENTS_QUICKSTART.md", ".highbay-work", ".Highbay-draft", "go.mod",
		"go.sum", "go.work", "go.work.sum", "helper.go", "Helper.GO", "cmd", "design", "diagram",
		"docs", "eval", "gen", "internal", "services",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := inPlaceInitOptions(t)
			opts.InitRunner = func(context.Context, string, string, ...string) error {
				t.Fatal("the preflight should refuse before staging")
				return nil
			}
			cp := newControlPlane(t, opts)
			existing := filepath.Join(opts.WorkspaceDir, name)
			require.NoError(t, os.WriteFile(existing, []byte("untouched"), 0o600))
			_, err := initInPlaceForTest(cp)
			assert.True(t, isConflictError(err), "%v", err)
			require.ErrorContains(t, err, name)
			content, err := os.ReadFile(existing)
			require.NoError(t, err)
			assert.Equal(t, "untouched", string(content))
			assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
		})
	}
	t.Run("case_aliased_go_workspace", func(t *testing.T) {
		t.Parallel()
		opts := inPlaceInitOptions(t)
		if !caseInsensitive(t, opts.WorkspaceDir) {
			t.Skip("needs a case-insensitive workspace")
		}
		opts.InitRunner = func(context.Context, string, string, ...string) error {
			t.Fatal("the preflight should refuse before staging")
			return nil
		}
		require.NoError(t, os.WriteFile(filepath.Join(opts.WorkspaceDir, "GO.WORK"), []byte("untouched"), 0o600))
		_, err := initInPlaceForTest(newControlPlane(t, opts))
		assert.True(t, isConflictError(err), "%v", err)
		require.ErrorContains(t, err, "go.work")
	})
	t.Run("marker_symlink", func(t *testing.T) {
		t.Parallel()
		opts := inPlaceInitOptions(t)
		existing := filepath.Join(opts.WorkspaceDir, "go.work")
		require.NoError(t, os.Symlink("untouched", existing))
		_, err := initInPlaceForTest(newControlPlane(t, opts))
		assert.True(t, isConflictError(err), "%v", err)
		require.ErrorContains(t, err, "\"go.work\"")
		target, err := os.Readlink(existing)
		require.NoError(t, err)
		assert.Equal(t, "untouched", target)
		assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
	})
	for _, name := range []string{"go.work", ".mcp.json"} {
		t.Run("during_generation_"+name, func(t *testing.T) {
			t.Parallel()
			opts := inPlaceInitOptions(t)
			run := opts.InitRunner
			opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
				if args[0] == "git" && slices.Contains(args, "rev-parse") {
					if name == ".mcp.json" {
						userFile := filepath.Join(t.TempDir(), "settings")
						require.NoError(t, os.WriteFile(userFile, []byte("user data"), 0o600))
						require.NoError(t, os.Symlink(userFile, filepath.Join(opts.WorkspaceDir, name)))
						require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("generated"), 0o600))
					} else {
						require.NoError(t, os.WriteFile(filepath.Join(opts.WorkspaceDir, name), []byte("user data"), 0o600))
					}
				}
				return run(ctx, dir, logPath, args...)
			}
			cp := newControlPlane(t, opts)
			_, err := initInPlaceForTest(cp)
			assert.True(t, isConflictError(err), "%v", err)
			assert.ErrorContains(t, err, name)
			got, err := os.ReadFile(filepath.Join(opts.WorkspaceDir, name))
			require.NoError(t, err)
			assert.Equal(t, "user data", string(got))
			if name == ".mcp.json" {
				_, err := os.Readlink(filepath.Join(opts.WorkspaceDir, name))
				assert.NoError(t, err, "the conflicting symlink remains in place")
			}
			assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
			staging, err := os.ReadDir(opts.InitStageDir)
			require.NoError(t, err)
			assert.Empty(t, staging)
		})
	}
}

// TestInPlaceInitRecoversAfterInterruption stops publication either after the
// first rename or after staging cleanup. Restart must accept only manifest
// entries that still match their recorded identities.
func TestInPlaceInitRecoversAfterInterruption(t *testing.T) {
	t.Parallel()
	for _, point := range []string{
		"after_in_place_move",
		"after_rename",
		"after_in_place_stage_removal",
		"after_in_place_tx_unlink",
	} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			opts := inPlaceInitOptions(t)
			cp := newControlPlane(t, opts)
			cp.initStepHook = func(step string) {
				if step == point {
					panic(point)
				}
			}
			require.PanicsWithValue(t, point, func() {
				_, err := initInPlaceForTest(cp)
				assert.NoError(t, err)
			})
			wf := pendingInPlaceRecord(t, cp)
			_, err := os.Lstat(filepath.Join(opts.WorkspaceDir, wf.Entries[0].Name))
			require.NoError(t, err)
			if point == "after_in_place_move" {
				assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
			}
			if point == "after_in_place_tx_unlink" {
				assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, inPlaceTxFile))
				assert.FileExists(t, filepath.Join(opts.WorkspaceDir, ".git", workspaceGitIDFile))
			}
			require.NoError(t, cp.Close())

			reopened := newControlPlane(t, opts)
			assert.Equal(t, opts.WorkspaceDir, reopened.currentWorkspaceDir())
			assert.DirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
			assert.FileExists(t, filepath.Join(opts.WorkspaceDir, "go.mod"))
			assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, inPlaceTxFile))
			assert.NoDirExists(t, filepath.Join(wf.StageDir, wf.Staging))
			final, ok, err := reopened.readWorkspaceRecord()
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, workspaceFile{
				Dir:      ".",
				VolumeID: reopened.initialWorkspaceVolumeID,
				Token:    wf.Token,
				InPlace:  true,
				WSDev:    wf.WSDev,
				WSIno:    wf.WSIno,
			}, final)
		})
	}
}

// TestInPlaceInitRejectsForeignEntry interrupts publication after one move,
// then replaces either that destination or a still-pending destination.
// Recovery refuses both, leaves the foreign entry alone, and can proceed
// once the exact owned state returns.
func TestInPlaceInitRejectsForeignEntry(t *testing.T) {
	t.Parallel()
	for _, replacePublished := range []bool{true, false} {
		name := "pending_destination"
		if replacePublished {
			name = "published_destination"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := inPlaceInitOptions(t)
			cp := newControlPlane(t, opts)
			var changed, saved string
			cp.initStepHook = func(step string) {
				if step != "after_in_place_move" || changed != "" {
					return
				}
				wf := pendingInPlaceRecord(t, cp)
				if replacePublished {
					changed = filepath.Join(opts.WorkspaceDir, wf.Entries[0].Name)
					saved = filepath.Join(opts.InitStageDir, "saved")
					require.NoError(t, os.Rename(changed, saved))
				} else {
					changed = filepath.Join(opts.WorkspaceDir, wf.Entries[1].Name)
				}
				require.NoError(t, os.Symlink("foreign", changed))
			}
			_, err := initInPlaceForTest(cp)
			require.ErrorContains(t, err, "restart Highbay")
			pending := pendingInPlaceRecord(t, cp)
			require.NoError(t, cp.Close())

			_, err = newControlPlaneFixture(opts)
			require.ErrorContains(t, err, "no longer matches its recorded identity")
			assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
			assert.DirExists(t, filepath.Join(pending.StageDir, pending.Staging))
			dest, err := os.Readlink(changed)
			require.NoError(t, err)
			assert.Equal(t, "foreign", dest)
			require.NoError(t, os.Remove(changed))
			if replacePublished {
				require.NoError(t, os.Rename(saved, changed))
			}
			reopened := newControlPlane(t, opts)
			assert.Equal(t, opts.WorkspaceDir, reopened.currentWorkspaceDir())
			assert.DirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
		})
	}
}

// TestInPlaceInitRejectsReplacedStagingDirectory verifies recovery refuses a
// symbolic link at the exact stage path even if it points to the owned tree,
// and resumes publication once the owned staging directory returns.
func TestInPlaceInitRejectsReplacedStagingDirectory(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	cp := newControlPlane(t, opts)
	cp.initStepHook = func(step string) {
		if step == "after_in_place_move" {
			panic(step)
		}
	}
	require.PanicsWithValue(t, "after_in_place_move", func() {
		_, err := initInPlaceForTest(cp)
		assert.NoError(t, err)
	})
	wf := pendingInPlaceRecord(t, cp)
	require.NoError(t, cp.Close())

	stage := filepath.Join(wf.StageDir, wf.Staging)
	saved := filepath.Join(wf.StageDir, "saved")
	require.NoError(t, os.Rename(stage, saved))
	require.NoError(t, os.Symlink(saved, stage))
	_, err := newControlPlaneFixture(opts)
	require.ErrorContains(t, err, "open in-place staging directory")
	got, err := os.Readlink(stage)
	require.NoError(t, err)
	assert.Equal(t, saved, got)
	assert.DirExists(t, filepath.Join(saved, ".git"))
	assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))

	require.NoError(t, os.Remove(stage))
	require.NoError(t, os.Rename(saved, stage))
	assert.Equal(t, opts.WorkspaceDir, newControlPlane(t, opts).currentWorkspaceDir())
	assert.DirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
}

// TestInPlaceInitAbortsUnstartedWALWithoutPublishing proves that when an
// in-place initialization crashes after writing its WAL but before moving any
// entry into the workspace, recovery cleans up our owned staging directory and
// WAL without moving files into the workspace (so even a recreated directory
// with a reused inode on Linux ext4 never receives staged files).
func TestInPlaceInitAbortsUnstartedWALWithoutPublishing(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	cp := newControlPlane(t, opts)
	cp.initStepHook = func(step string) {
		if step == "after_wal" {
			panic(step)
		}
	}
	require.PanicsWithValue(t, "after_wal", func() {
		_, err := initInPlaceForTest(cp)
		assert.NoError(t, err)
	})
	wf := pendingInPlaceRecord(t, cp)
	require.NoError(t, cp.Close())

	// A symlink at staging still fails closed without touching saved staging.
	stage := filepath.Join(wf.StageDir, wf.Staging)
	saved := filepath.Join(wf.StageDir, "saved")
	require.NoError(t, os.Rename(stage, saved))
	require.NoError(t, os.Symlink(saved, stage))
	_, err := newControlPlaneFixture(opts)
	require.ErrorContains(t, err, "open in-place staging directory")
	assert.FileExists(t, filepath.Join(saved, "go.mod"))
	assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, "go.mod"))

	// Restoring the verified staging directory aborts cleanly without writing
	// to the workspace.
	require.NoError(t, os.Remove(stage))
	require.NoError(t, os.Rename(saved, stage))
	reopened := newControlPlane(t, opts)
	assert.Equal(t, opts.WorkspaceDir, reopened.currentWorkspaceDir())
	assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
	assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, "go.mod"))
	assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, inPlaceTxFile))
	assert.NoDirExists(t, stage)
	assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
}

// TestInPlaceInitPartiallyPublishedRefusesReplacedWorkspaceEvenWhenInodesReuse
// covers interrupted partial in-place publication when the destination
// workspace is replaced on a filesystem that reuses directory inodes (such as
// Linux ext4): even if both workspace and the first moved entry keep identical
// (dev, ino), missing or mismatched `.highbay-init-tx` fails closed without
// grafting `.git` or any remaining staged entries into the replacement.
func TestInPlaceInitPartiallyPublishedRefusesReplacedWorkspaceEvenWhenInodesReuse(t *testing.T) {
	t.Parallel()
	newInterrupted := func(t *testing.T) (Options, workspaceFile) {
		t.Helper()
		opts := inPlaceInitOptions(t)
		cp := newControlPlane(t, opts)
		cp.initStepHook = func(step string) {
			if step == "after_in_place_move" {
				panic(step)
			}
		}
		require.PanicsWithValue(t, "after_in_place_move", func() {
			_, err := initInPlaceForTest(cp)
			assert.NoError(t, err)
		})
		wf := pendingInPlaceRecord(t, cp)
		require.NoError(t, cp.Close())
		return opts, wf
	}

	t.Run("missing_tx_marker_even_with_matching_workspace_and_entry_inodes", func(t *testing.T) {
		t.Parallel()
		opts, wf := newInterrupted(t)
		// Keep workspace and Entries[0] at their exact (dev, ino) while
		// removing the unguessable per-transaction marker, matching ext4 inode
		// reuse after deleting and recreating workspace + Entries[0].
		require.NoError(t, os.Remove(filepath.Join(opts.WorkspaceDir, inPlaceTxFile)))

		_, err := newControlPlaneFixture(opts)
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "pending in-place transaction marker")
		assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"), "must not graft .git into replacement")
		assert.DirExists(t, filepath.Join(wf.StageDir, wf.Staging), "staging remains intact on refusal")
		assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile), "WAL remains intact on refusal")
	})

	t.Run("forged_tx_marker_with_wrong_token", func(t *testing.T) {
		t.Parallel()
		opts, wf := newInterrupted(t)
		txPath := filepath.Join(opts.WorkspaceDir, inPlaceTxFile)
		require.NoError(t, os.Remove(txPath))
		require.NoError(t, os.WriteFile(txPath, []byte(strings.Repeat("0", len(wf.Token))), 0o600))

		_, err := newControlPlaneFixture(opts)
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
		assert.DirExists(t, filepath.Join(wf.StageDir, wf.Staging))
		assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
	})

	t.Run("missing_staged_git_marker_fails_closed_before_moving_remaining", func(t *testing.T) {
		t.Parallel()
		opts, wf := newInterrupted(t)
		require.NoError(t, os.Remove(filepath.Join(wf.StageDir, wf.Staging, ".git", workspaceGitIDFile)))

		_, err := newControlPlaneFixture(opts)
		require.ErrorContains(t, err, workspaceGitIDFile)
		assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"), "must fail closed before moving .git")
		assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, wf.Entries[1].Name), "must fail closed before moving remaining entries")
		assert.DirExists(t, filepath.Join(wf.StageDir, wf.Staging))
		assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
	})

	t.Run("missing_already_moved_entry_fails_closed_before_moving_remaining", func(t *testing.T) {
		t.Parallel()
		opts, wf := newInterrupted(t)
		require.NoError(t, os.RemoveAll(filepath.Join(opts.WorkspaceDir, wf.Entries[0].Name)))

		_, err := newControlPlaneFixture(opts)
		require.ErrorContains(t, err, "must exist in exactly one of staging and the workspace")
		assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
		assert.DirExists(t, filepath.Join(wf.StageDir, wf.Staging))
		assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
	})
}

// TestInitProjectEmptyDirStillUsesChild covers an explicit empty parameter.
// The existing workspace WAL tests verify the legacy on-disk record.
func TestInitProjectEmptyDirStillUsesChild(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	cp := newControlPlane(t, opts)
	empty := ""
	shopModule := "example.com/shop"
	result, err := cp.InitProject(inPlaceTestGuide(), &genhighbay.InitProjectPayload{
		ModulePath: &shopModule, Dir: &empty,
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(opts.WorkspaceDir, "shop"), result.Dir)
	assert.NoDirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
	require.NoError(t, cp.Close())
	assert.Equal(t, result.Dir, newControlPlane(t, opts).currentWorkspaceDir())
}

// TestInitProjectCreatesABlankProjectUnlessAskedForTheWorkedExample verifies
// that init_project passes worked_example on to the scaffold, which owns what
// each project holds: by default the published design declares no method, and
// with worked_example it is the price-answering example's.
func TestInitProjectCreatesABlankProjectUnlessAskedForTheWorkedExample(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		example bool
	}{
		{name: "default"},
		{name: "worked example", example: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp := newControlPlane(t, inPlaceInitOptions(t))
			shopModule := "example.com/shop"
			result, err := cp.InitProject(inPlaceTestGuide(), &genhighbay.InitProjectPayload{
				ModulePath: &shopModule, WorkedExample: tc.example,
			})
			require.NoError(t, err)
			if !tc.example {
				assert.Nil(t, result.ServiceName)
				assert.NoDirExists(t, filepath.Join(result.Dir, "services"))
				assert.NoDirExists(t, filepath.Join(result.Dir, "eval"))
				assert.FileExists(t, filepath.Join(result.Dir, "design", "design.go"))
				return
			}
			require.NotNil(t, result.ServiceName)
			assert.Equal(t, "shop", *result.ServiceName)
			design, err := os.ReadFile(filepath.Join(result.Dir, "services", "shop", "design", "design.go"))
			require.NoError(t, err)
			assert.Equal(t, tc.example, strings.Contains(string(design), `Method("ask"`), "the example's ask method")
		})
	}
}

// TestInitProjectDerivesDefaultModulePath verifies omitted module_path
// derivation across in-place and child directories, reserved/version folder
// names, and the 48-character length threshold.
func TestInitProjectDerivesDefaultModulePath(t *testing.T) {
	t.Parallel()
	dot := "."
	child := "billing-api"
	a47 := strings.Repeat("a", 47)
	a48 := strings.Repeat("a", 48)
	a49 := strings.Repeat("a", 49)
	v48 := "v" + strings.Repeat("9", 47)
	v48Want := "v" + strings.Repeat("9", 44) + "svc"
	cases := []struct {
		name        string
		wsName      string
		dir         *string
		wantService string
		wantModule  string
		wantInPlace bool
	}{
		{name: "both_omitted_in_place", wsName: "House-Market", dir: nil, wantService: "housemarket", wantModule: "example.com/housemarket", wantInPlace: true},
		{name: "dot_leading_digits", wsName: "2026-refunds", dir: &dot, wantService: "refunds", wantModule: "example.com/refunds", wantInPlace: true},
		{name: "dot_digits_only_fallback", wsName: "12345", dir: &dot, wantService: "app", wantModule: "example.com/app", wantInPlace: true},
		{name: "dot_go_keyword_suffix", wsName: "default", dir: &dot, wantService: "defaultsvc", wantModule: "example.com/defaultsvc", wantInPlace: true},
		{name: "dot_main_suffix", wsName: "main", dir: &dot, wantService: "mainsvc", wantModule: "example.com/mainsvc", wantInPlace: true},
		{name: "dot_v1_invalid_version_suffix", wsName: "v1", dir: &dot, wantService: "v1svc", wantModule: "example.com/v1svc", wantInPlace: true},
		{name: "dot_v2_major_version_suffix", wsName: "v2", dir: &dot, wantService: "v2svc", wantModule: "example.com/v2svc", wantInPlace: true},
		{name: "dot_windows_reserved_name", wsName: "aux", dir: &dot, wantService: "auxsvc", wantModule: "example.com/auxsvc", wantInPlace: true},
		{name: "len_47_below_limit", wsName: a47, dir: &dot, wantService: a47, wantModule: "example.com/" + a47, wantInPlace: true},
		{name: "len_48_at_limit", wsName: a48, dir: &dot, wantService: a48, wantModule: "example.com/" + a48, wantInPlace: true},
		{name: "len_49_clamped_to_48", wsName: a49, dir: &dot, wantService: a48, wantModule: "example.com/" + a48, wantInPlace: true},
		{name: "len_48_version_clamped_with_svc", wsName: v48, dir: &dot, wantService: v48Want, wantModule: "example.com/" + v48Want, wantInPlace: true},
		{name: "child_dir_derived", wsName: "workspace", dir: &child, wantService: "billingapi", wantModule: "example.com/billingapi", wantInPlace: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := realTempDir(t)
			ws := filepath.Join(root, tc.wsName)
			require.NoError(t, os.Mkdir(ws, 0o755))
			opts := inPlaceInitOptions(t)
			opts.WorkspaceDir = ws
			opts.NewGenerator = func() scaffold.Generator { return &fakeInitGenerator{pkg: tc.wantService} }
			cp := newControlPlane(t, opts)
			res, err := cp.InitProject(inPlaceTestGuide(), &genhighbay.InitProjectPayload{Dir: tc.dir})
			require.NoError(t, err)
			assert.Nil(t, res.ServiceName)
			assert.Equal(t, tc.wantModule, res.ModulePath)
			_, pathMajor, splitOK := module.SplitPathVersion(res.ModulePath)
			assert.True(t, splitOK)
			assert.Empty(t, pathMajor)
			wantDir := ws
			if !tc.wantInPlace {
				wantDir = filepath.Join(ws, *tc.dir)
			}
			assert.Equal(t, wantDir, res.Dir)
		})
	}
}

// TestInitProjectWithoutAVersionNamesTheRestart checks the refusal of a server
// started from a highbay build without a module version. The server keeps that
// version until it stops, and a new highbay refuses to attach to an older server,
// so the step must stop the server and restart the coding agent before the
// retry; the guide cannot pass highbay init's -highbay-version flag.
func TestInitProjectWithoutAVersionNamesTheRestart(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	opts.HighbayVersion = ""
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	root := "."
	_, err = cp.InitProject(inPlaceTestGuide(), &genhighbay.InitProjectPayload{Dir: &root})
	var refusal *goa.ServiceError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "not_implemented", refusal.Name)
	for _, step := range []string{
		"go install -ldflags '-X github.com/goadesign/highbay/internal/buildversion.generationVersion=<published-version>' ./cmd/highbay",
		"go install github.com/goadesign/highbay/cmd/highbay@<commit>",
		"Stop this project's server with highbay stop in the project folder",
		"restart your coding agent so its Highbay connection starts the new binary",
		"then call init_project again",
	} {
		assert.Contains(t, refusal.Message, step)
	}
	assert.NotContains(t, refusal.Message, "-highbay-version")
	entries, err := os.ReadDir(opts.WorkspaceDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "a refused init writes nothing")
}

// inPlaceInitOptions reuses the scaffold's fake command and generator, and
// creates an empty Git-directory snapshot for replay tests.
func inPlaceInitOptions(t *testing.T) Options {
	t.Helper()
	root := realTempDir(t)
	ws := filepath.Join(root, "workspace")
	require.NoError(t, os.Mkdir(ws, 0o755))
	return Options{
		Team:           testTeamBinding(),
		CardsDir:       filepath.Join(root, "cards"),
		WorkspaceDir:   ws,
		InitStageDir:   filepath.Join(root, "staging"),
		HighbayVersion: testHighbayVersion,
		NewGenerator:   func() scaffold.Generator { return &fakeInitGenerator{pkg: "shop"} },
		InitRunner: func(ctx context.Context, dir, logPath string, args ...string) error {
			if args[0] == "git" && slices.Contains(args, "init") {
				if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
					return err
				}
			}
			return fakeInitRunner(ctx, dir, logPath, args...)
		},
	}
}

// inPlaceTestGit isolates fixture commands from local Git identity and signing
// settings while using the same Git flags as the scaffold in its runner.
func inPlaceTestGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	args = append([]string{"-C", dir, "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(gitenv.WithoutRedirects(os.Environ(),
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
		"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
	), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Highbay Test", "GIT_AUTHOR_EMAIL=author@example.com",
		"GIT_COMMITTER_NAME=Highbay Test", "GIT_COMMITTER_EMAIL=author@example.com")
	return cmd
}

// inPlaceTestGuide supplies the principal that owns workspace initialization.
func inPlaceTestGuide() context.Context {
	return WithPrincipal(context.Background(), Principal{ID: "alice", CallerID: "guide", Kind: CallerGuide})
}

// initInPlaceForTest calls the service entry point with a root destination.
func initInPlaceForTest(cp *ControlPlane) (*genhighbay.InitProjectResult, error) {
	root := "."
	shopModule := "example.com/shop"
	return cp.InitProject(inPlaceTestGuide(), &genhighbay.InitProjectPayload{
		ModulePath: &shopModule, Dir: &root,
	})
}

// pendingInPlaceRecord inspects the actual durable record at a fault seam.
func pendingInPlaceRecord(t *testing.T, cp *ControlPlane) workspaceFile {
	t.Helper()
	wf, present, err := cp.readWorkspaceRecord()
	require.NoError(t, err)
	require.True(t, present)
	require.True(t, wf.InPlace)
	require.NotEmpty(t, wf.Staging)
	require.Greater(t, len(wf.Entries), 2)
	return wf
}

// TestInitProjectReportsItsPhaseOnTheChangeList follows the change list while
// init_project runs: each command the starter preparation runs happens under
// a phase the list names, the list's version changes with the phase so an
// open page learns of it, and the phase is gone when the initialization ends,
// whether it succeeded or failed.
func TestInitProjectReportsItsPhaseOnTheChangeList(t *testing.T) {
	t.Parallel()
	user := WithPrincipal(context.Background(), Principal{ID: "alice", CallerID: "session", Kind: CallerUser})
	for _, outcome := range []string{"succeeds", "fails"} {
		t.Run(outcome, func(t *testing.T) {
			opts := inPlaceInitOptions(t)
			var cp *ControlPlane
			var phases, versions []string
			run := opts.InitRunner
			opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
				list, err := cp.ListChanges(user)
				if err != nil {
					return err
				}
				if list.InitializingPhase == nil {
					return errors.New("a preparation command ran without a phase on the change list")
				}
				if len(phases) == 0 || phases[len(phases)-1] != *list.InitializingPhase {
					phases = append(phases, *list.InitializingPhase)
					versions = append(versions, list.Version)
				}
				if outcome == "fails" && len(phases) == 2 {
					return errors.New("the generator's toolchain is missing")
				}
				return run(ctx, dir, logPath, args...)
			}
			cp = newControlPlane(t, opts)
			before, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Nil(t, before.InitializingPhase)

			_, err = initInPlaceForTest(cp)
			if outcome == "fails" {
				require.Error(t, err)
				assert.Equal(t, []string{"Resolving the project's Go modules", "Building and testing the project"}, phases)
			} else {
				require.NoError(t, err)
				assert.Equal(t, []string{
					"Resolving the project's Go modules", "Building and testing the project",
					"Committing the starter project",
				}, phases, "generation runs through the generator, not a command")
			}
			seen := map[string]bool{before.Version: true}
			for _, version := range versions {
				assert.False(t, seen[version], "each phase gives the list a new version")
				seen[version] = true
			}
			after, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Nil(t, after.InitializingPhase)
			if outcome == "fails" {
				assert.Nil(t, after.DraftState, "a failed initialization does not claim starter completion")
			} else {
				require.NotNil(t, after.DraftState)
				assert.Equal(t, "initialized", *after.DraftState)
				assert.False(t, seen[after.Version], "completing initialization gives the list a distinct version")
			}
		})
	}
}

// TestChangesWaitOpenBeforeInitSeesItsPhases keeps the page's waiting read
// open from before init_project starts: the wait returns with a new version
// while the initialization still runs, instead of waiting for the workspace
// until it ends.
func TestChangesWaitOpenBeforeInitSeesItsPhases(t *testing.T) {
	t.Parallel()
	user := WithPrincipal(context.Background(), Principal{ID: "alice", CallerID: "session", Kind: CallerUser})
	opts := inPlaceInitOptions(t)
	var cp *ControlPlane
	woke := make(chan string, 1)
	var once sync.Once
	run := opts.InitRunner
	opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
		var err error
		once.Do(func() {
			select {
			case version := <-woke:
				if version == "" {
					err = errors.New("the open wait failed")
				}
			case <-time.After(10 * time.Second):
				err = errors.New("the wait opened before init_project did not return while it ran")
			}
		})
		if err != nil {
			return err
		}
		return run(ctx, dir, logPath, args...)
	}
	cp = newControlPlane(t, opts)
	cp.changesWait, cp.changesPoll = time.Minute, 5*time.Millisecond
	before, err := cp.ListChanges(user)
	require.NoError(t, err)
	opened := make(chan struct{})
	go func() {
		close(opened)
		got, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: before.Version})
		if err != nil {
			woke <- ""
			return
		}
		woke <- got.Version
	}()
	<-opened
	// Give the wait time to be inside its polling before the init starts.
	time.Sleep(50 * time.Millisecond)
	_, err = initInPlaceForTest(cp)
	require.NoError(t, err)
}

// TestOnlyTheAdmittedInitPublishesAPhase starts a second init_project while
// the first still prepares its starter: the list keeps showing the first
// one's phase, the second publishes nothing until it is admitted, and the
// phase is gone once both have ended.
func TestOnlyTheAdmittedInitPublishesAPhase(t *testing.T) {
	t.Parallel()
	user := WithPrincipal(context.Background(), Principal{ID: "alice", CallerID: "session", Kind: CallerUser})
	opts := inPlaceInitOptions(t)
	var cp *ControlPlane
	second := make(chan error, 1)
	var once sync.Once
	var during []string
	run := opts.InitRunner
	opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
		var failure error
		once.Do(func() {
			go func() {
				_, err := initInPlaceForTest(cp)
				second <- err
			}()
			// The second call has time to reach admission and wait there.
			for range 20 {
				time.Sleep(5 * time.Millisecond)
				list, err := cp.ListChanges(user)
				if err != nil {
					failure = err
					return
				}
				if list.InitializingPhase == nil {
					failure = errors.New("the running initialization's phase disappeared")
					return
				}
				during = append(during, *list.InitializingPhase)
			}
		})
		if failure != nil {
			return failure
		}
		return run(ctx, dir, logPath, args...)
	}
	cp = newControlPlane(t, opts)
	_, err := initInPlaceForTest(cp)
	require.NoError(t, err)
	for _, phase := range during {
		assert.Equal(t, "Resolving the project's Go modules", phase, "the waiting call must not replace the running one's phase")
	}
	select {
	case err := <-second:
		require.Error(t, err, "the folder is initialized by then")
	case <-time.After(10 * time.Second):
		t.Fatal("the second init_project never ended")
	}
	after, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Nil(t, after.InitializingPhase)
}

// TestInitWaitsForAListReadAlreadyAtTheWorkspace holds the gate a change
// list read holds while it reads the workspace, as a read that found no
// initialization running does: init_project then publishes no phase and
// leaves the workspace free until that read ends, so the read is never
// caught waiting for the workspace for the length of an initialization.
func TestInitWaitsForAListReadAlreadyAtTheWorkspace(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, inPlaceInitOptions(t))
	cp.initGate.RLock()
	done := make(chan error, 1)
	go func() {
		_, err := initInPlaceForTest(cp)
		done <- err
	}()
	// The initialization is admitted and waits at the gate.
	require.Eventually(t, func() bool {
		if cp.initTurn.TryLock() {
			cp.initTurn.Unlock()
			return false
		}
		return true
	}, 5*time.Second, time.Millisecond)
	for range 20 {
		time.Sleep(2 * time.Millisecond)
		assert.Nil(t, cp.initPhase.Load(), "no phase is published while a list read is at the workspace")
		if assert.True(t, cp.workspaceMu.TryRLock(), "the workspace stays free for that read") {
			cp.workspaceMu.RUnlock()
		}
	}
	cp.initGate.RUnlock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("init_project did not continue after the list read ended")
	}
	assert.Nil(t, cp.initPhase.Load())
}

// TestInPlaceInitVolumeIdentityAndRebootRecovery verifies durable volume ID
// behavior for in-place workspace records: matching APFS volume IDs survive OS
// st_dev shifts across reboots (finalized and pending WAL), distinct volume IDs
// fail closed even when inodes match, and mismatched device/volume identity
// fails closed.
func TestInPlaceInitVolumeIdentityAndRebootRecovery(t *testing.T) {
	t.Parallel()

	differentVolID := func(live string) string {
		const alt = "apfs:ffffffffffffffffffffffffffffffff"
		if live == alt {
			return "apfs:11111111111111111111111111111111"
		}
		return alt
	}

	t.Run("finalized_record_with_matching_volume_id_survives_dev_shift", func(t *testing.T) {
		t.Parallel()
		opts := inPlaceInitOptions(t)
		cp := newControlPlane(t, opts)
		volID := cp.initialWorkspaceVolumeID
		if volID == "" {
			t.Skip("filesystem reports no durable volume ID")
		}
		res, err := initInPlaceForTest(cp)
		require.NoError(t, err)
		wsDir, liveDev, liveIno := cp.currentWorkspaceTarget()
		assert.Equal(t, opts.WorkspaceDir, res.Dir)
		saved, ok, err := cp.readWorkspaceRecord()
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, cp.Close())

		shifted, err := json.Marshal(workspaceFile{
			Dir: ".", VolumeID: volID, Token: saved.Token, InPlace: true, WSDev: liveDev ^ 0x4, WSIno: liveIno,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(opts.CardsDir, workspaceRecordFile), shifted, 0o600))

		reopened := newControlPlane(t, opts)
		gotDir, gotDev, gotIno := reopened.currentWorkspaceTarget()
		assert.Equal(t, wsDir, gotDir)
		assert.Equal(t, liveDev, gotDev)
		assert.Equal(t, liveIno, gotIno)
		_, opened, err := openModuleRootWithIdentity(gotDir, gotDev, gotIno)
		require.NoError(t, err)
		require.NoError(t, opened.Close())
	})

	t.Run("pending_wal_with_matching_volume_id_recovers_across_dev_shift", func(t *testing.T) {
		t.Parallel()
		opts := inPlaceInitOptions(t)
		cp := newControlPlane(t, opts)
		volID := cp.initialWorkspaceVolumeID
		if volID == "" {
			t.Skip("filesystem reports no durable volume ID")
		}
		cp.initStepHook = func(step string) {
			if step == "after_in_place_move" {
				panic(step)
			}
		}
		require.PanicsWithValue(t, "after_in_place_move", func() {
			_, err := initInPlaceForTest(cp)
			assert.NoError(t, err)
		})
		wf := pendingInPlaceRecord(t, cp)
		liveDev := wf.WSDev
		require.NoError(t, cp.Close())

		wf.VolumeID = volID
		wf.WSDev = liveDev ^ 0x4
		wf.StageDev = liveDev ^ 0x4
		raw, err := json.Marshal(wf)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(opts.CardsDir, workspaceRecordFile), raw, 0o600))

		reopened := newControlPlane(t, opts)
		assert.Equal(t, opts.WorkspaceDir, reopened.currentWorkspaceDir())
		assert.DirExists(t, filepath.Join(opts.WorkspaceDir, ".git"))
		assert.NoFileExists(t, filepath.Join(opts.WorkspaceDir, inPlaceTxFile))
		assert.NoDirExists(t, filepath.Join(wf.StageDir, wf.Staging))
		final, ok, err := reopened.readWorkspaceRecord()
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, workspaceFile{
			Dir: ".", VolumeID: volID, Token: wf.Token, InPlace: true, WSDev: liveDev, WSIno: wf.WSIno,
		}, final)
	})

	t.Run("finalized_record_with_different_volume_id_fails_closed", func(t *testing.T) {
		t.Parallel()
		opts := inPlaceInitOptions(t)
		cp := newControlPlane(t, opts)
		volID := cp.initialWorkspaceVolumeID
		_, err := initInPlaceForTest(cp)
		require.NoError(t, err)
		_, liveDev, liveIno := cp.currentWorkspaceTarget()
		saved, ok, err := cp.readWorkspaceRecord()
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, cp.Close())

		otherVol, err := json.Marshal(workspaceFile{
			Dir: ".", VolumeID: differentVolID(volID), Token: saved.Token, InPlace: true, WSDev: liveDev, WSIno: liveIno,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(opts.CardsDir, workspaceRecordFile), otherVol, 0o600))

		_, err = newControlPlaneFixture(opts)
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "different filesystem volume")
	})

	t.Run("record_without_volume_id_fails_closed_when_dev_changes", func(t *testing.T) {
		t.Parallel()
		opts := inPlaceInitOptions(t)
		cp := newControlPlane(t, opts)
		_, err := initInPlaceForTest(cp)
		require.NoError(t, err)
		_, liveDev, liveIno := cp.currentWorkspaceTarget()
		saved, ok, err := cp.readWorkspaceRecord()
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, cp.Close())

		shifted, err := json.Marshal(workspaceFile{
			Dir: ".", Token: saved.Token, InPlace: true, WSDev: liveDev ^ 0x4, WSIno: liveIno,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(opts.CardsDir, workspaceRecordFile), shifted, 0o600))

		_, err = newControlPlaneFixture(opts)
		require.ErrorIs(t, err, ErrWorkspaceReplaced)
		assert.ErrorContains(t, err, "different filesystem volume")
	})

	t.Run("finalized_record_refuses_same_inode_replacement_missing_or_forged_git_marker", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"missing_git_marker", "wrong_git_marker"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				opts := inPlaceInitOptions(t)
				cp := newControlPlane(t, opts)
				_, err := initInPlaceForTest(cp)
				require.NoError(t, err)
				require.NoError(t, cp.Close())

				// Keep the workspace directory at the exact same (volume_id, dev, ino),
				// matching Linux ext4 inode reuse after rm -rf + mkdir, while removing
				// or altering `.git/highbay-workspace-id`.
				markerPath := filepath.Join(opts.WorkspaceDir, ".git", workspaceGitIDFile)
				if mode == "missing_git_marker" {
					require.NoError(t, os.Remove(markerPath))
				} else {
					require.NoError(t, os.WriteFile(markerPath, []byte(strings.Repeat("0", 32)), 0o600))
				}

				_, err = newControlPlaneFixture(opts)
				require.ErrorIs(t, err, ErrWorkspaceReplaced)
				assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
			})
		}
	})
}
