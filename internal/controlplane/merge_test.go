package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

type (
	// mergeLifecycleTeam observes the user operation after the Git or card
	// store effect. It does not supervise or launch any external process.
	mergeLifecycleTeam struct {
		*teamServiceFixture
		stopped []BuildIdentity
		onStop  func(context.Context) error
	}

	// mergeFixture binds real Git history to an explicitly saved approval and
	// open build. The transaction runs no build, model, or candidate program.
	mergeFixture struct {
		cp                  *ControlPlane
		team                *mergeLifecycleTeam
		ctx                 context.Context
		payload             mergeSelection
		build               buildFile
		repo, branch, suite string
		// reportDir is where the verifier keeps reports when tests come from
		// the evaluator; empty for written tests.
		reportDir string
	}

	// cachedMergeState memoizes the initial committed repository and card-store
	// files for one (source, failureShape) merge fixture shape.
	cachedMergeState struct {
		once      sync.Once
		owner     string
		ready     bool
		repoTree  []cachedFixtureTreeEntry
		cardsTree []cachedFixtureTreeEntry
		branch    string
		suite     string
		payload   mergeSelection
		err       error
	}
)

var (
	// mergeFixtureCache caches initial merge repositories by (source, failureShape).
	mergeFixtureCache sync.Map
)

// StopWorkers records every cleanup request and observes the completed action.
func (t *mergeLifecycleTeam) StopWorkers(ctx context.Context, build BuildIdentity) error {
	t.stopped = append(t.stopped, build)
	if t.onStop != nil {
		return t.onStop(ctx)
	}
	return nil
}

func TestMergeChangeAppliesApprovedCommits(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"evaluator", "written"} {
		t.Run(source, func(t *testing.T) {
			f := newMergeFixture(t, source, "")
			f.branch = "merge=approved"
			productionBuildGit(t, f.repo, "branch", "-m", f.branch)
			f.payload.TargetBranch = f.branch
			f.write(t, ".mcp.json", "user configuration\n")
			f.write(t, ".git/info/exclude", ".claude/\n")
			require.NoError(t, os.Mkdir(filepath.Join(f.repo, ".claude"), 0o700))
			f.write(t, ".claude/settings.json", "ignored user configuration\n")
			f.team.onStop = func(context.Context) error {
				// Reenter the read boundary to ensure the caller released c.mu.
				_, err := f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
				require.NoError(t, err)
				assert.Equal(t, f.payload.CandidateCommit, productionBuildGit(t, f.repo, "merge-base", "HEAD", f.payload.CandidateCommit))
				if source == "written" {
					assert.Equal(t, f.suite, productionBuildGit(t, f.repo, "merge-base", "HEAD", f.suite))
				}
				return errors.New("worker teardown failed")
			}
			result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
			require.NoError(t, err, "a teardown failure cannot undo the completed merge")
			assert.Equal(t, f.branch, result.Branch)
			assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", "HEAD"), result.HeadCommit)
			assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
			assert.FileExists(t, filepath.Join(f.repo, "candidate.txt"))
			if source == "written" {
				assert.FileExists(t, filepath.Join(f.repo, "tests.txt"))
			} else {
				assert.Equal(t, f.payload.CandidateCommit, result.HeadCommit, "the evaluator is external")
			}
			assert.Equal(t, "?? .mcp.json", productionBuildGit(t, f.repo, "status", "--porcelain"))
			ignored, err := os.ReadFile(filepath.Join(f.repo, ".claude", "settings.json"))
			require.NoError(t, err)
			assert.Equal(t, "ignored user configuration\n", string(ignored))
			f.write(t, "base.txt", "an edit after the successful merge\n")
			second, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
			require.NoError(t, err)
			assert.Equal(t, result, second)
			assert.Equal(t, []BuildIdentity{f.identity(), f.identity()}, f.team.stopped)
			assert.Contains(t, productionBuildGit(t, f.repo, "status", "--porcelain"), "M base.txt")
		})
	}
}

// secondGitFailure is one way the tests' merge fails after the candidate's
// merge succeeded: the refusal message it must report and the untracked path,
// if any, whose contents must survive the rollback.
type secondGitFailure struct {
	name, message, untracked string
}

// TestMergeChangeRollsBackSecondGitFailure restores the branch when the tests'
// merge fails. Each row changes only its own fixture repository, so the rows
// run in parallel. The row that needs this process's environment runs in
// TestMergeChangeHookGetsNoProviderSettings.
func TestMergeChangeRollsBackSecondGitFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []secondGitFailure{
		{name: "conflict", message: "base.txt"},
		{name: "untracked collision", message: "would be overwritten", untracked: "tests.txt"},
		{name: "ignored collision", message: "would be overwritten", untracked: "tests.txt"},
		{name: "ignored submodule collision", message: "would be overwritten", untracked: "library"},
		{name: "ignored ancestor collision", message: "would be overwritten", untracked: "blocked"},
		{name: "ignored directory collision", message: "would be overwritten", untracked: "tests.txt/private"},
		{name: "commit signing", message: "failed to write commit object"},
		{name: "rollback failure", message: "could not confirm restoration"},
		{name: "reset leaves a tracked edit", message: "could not confirm restoration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkSecondGitFailure(t, tc)
		})
	}
}

// TestMergeChangeHookGetsNoProviderSettings puts a model provider setting in
// this process's environment, which every Git command Highbay starts would
// inherit, and checks that the refusing commit hook does not receive it. It
// stays serial because it changes the process environment.
func TestMergeChangeHookGetsNoProviderSettings(t *testing.T) {
	checkSecondGitFailure(t, secondGitFailure{name: "commit hook", message: "fixture commit hook refused"})
}

// checkSecondGitFailure runs one second Git failure against its own fixture
// and checks the refusal and the restored branch, index and files.
func checkSecondGitFailure(t *testing.T, tc secondGitFailure) {
	t.Helper()
	f := newMergeFixture(t, "written", tc.name)
	f.write(t, ".mcp.json", "keep this untracked\n")
	if tc.untracked != "" {
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, filepath.Dir(tc.untracked)), 0o700))
		f.write(t, tc.untracked, "untracked work at the suite path\n")
	}
	switch tc.name {
	case "commit signing":
		productionBuildGit(t, f.repo, "config", "commit.gpgsign", "true")
		productionBuildGit(t, f.repo, "config", "gpg.format", "openpgp")
		productionBuildGit(t, f.repo, "config", "gpg.program", filepath.Join(t.TempDir(), "missing-signer"))
	case "commit hook", "rollback failure", "reset leaves a tracked edit":
		// The candidate fast-forwards. The test commit needs a merge
		// commit, which is when Git calls this local hook.
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo, ".git", "hooks"), 0o700))
		productionBuildGit(t, f.repo, "config", "--unset", "core.hooksPath")
		script := "#!/bin/sh\n"
		if tc.name == "commit hook" {
			t.Setenv("OPENAI_API_KEY", "fixture-provider-value")
			script += "if [ -n \"${OPENAI_API_KEY:-}\" ]; then echo 'fixture hook received provider environment' >&2; fi\n"
		}
		if tc.name == "rollback failure" {
			script += "touch .git/index.lock\n"
		}
		if tc.name == "reset leaves a tracked edit" {
			script += "echo 'hook edit' > base.txt\n"
		}
		script += "echo 'fixture commit hook refused' >&2\nexit 1\n"
		require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "hooks", "commit-msg"), []byte(script), 0o700))
	}
	before := productionBuildGit(t, f.repo, "status", "--porcelain", "--ignored")
	result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
	requireMergeRefusal(t, err, "merge_conflict", tc.message)
	assert.Nil(t, result)
	assert.Empty(t, f.team.stopped)
	if tc.name == "rollback failure" {
		assert.Contains(t, err.Error(), "fixture commit hook refused")
		assert.Contains(t, err.Error(), "index.lock")
		assert.Equal(t, f.payload.CandidateCommit, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		return
	}
	if tc.name == "reset leaves a tracked edit" {
		assert.Contains(t, err.Error(), "fixture commit hook refused")
		assert.Contains(t, err.Error(), "base.txt")
		assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
		return
	}
	if tc.name == "commit hook" {
		assert.NotContains(t, err.Error(), "fixture hook received provider environment")
	}
	if tc.name != "conflict" {
		assert.Contains(t, err.Error(), "restored the branch")
	}
	assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	assert.Equal(t, before, productionBuildGit(t, f.repo, "status", "--porcelain", "--ignored"))
	assert.NoFileExists(t, filepath.Join(f.repo, ".git", "MERGE_HEAD"))
	assert.NoFileExists(t, filepath.Join(f.repo, "candidate.txt"))
	if tc.untracked != "" {
		raw, readErr := os.ReadFile(filepath.Join(f.repo, tc.untracked))
		require.NoError(t, readErr)
		assert.Equal(t, "untracked work at the suite path\n", string(raw))
	}
	raw, readErr := os.ReadFile(filepath.Join(f.repo, "base.txt"))
	require.NoError(t, readErr)
	assert.Equal(t, "base contents\n", string(raw))
}

func TestMergeChangeRefusesUnsafeOrStaleInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refusal, message string
		change                 func(*testing.T, *mergeFixture)
	}{
		{name: "unknown change", refusal: "not_found", change: func(_ *testing.T, f *mergeFixture) {
			f.payload.ChangeID = "unknown"
		}},
		{name: "revision", refusal: "not_approved", change: func(_ *testing.T, f *mergeFixture) {
			f.payload.RequestRevision = "earlier revision"
		}},
		{name: "candidate", refusal: "not_approved", change: func(_ *testing.T, f *mergeFixture) {
			f.payload.CandidateCommit = f.build.Base
		}},
		{name: "digest", refusal: "not_approved", change: func(_ *testing.T, f *mergeFixture) {
			f.payload.ReportDigest = "earlier digest"
		}},
		{name: "detached", refusal: "detached_head", change: func(t *testing.T, f *mergeFixture) {
			productionBuildGit(t, f.repo, "switch", "--detach")
		}},
		{name: "branch switched", refusal: "branch_changed", message: `The project is on branch "other"`, change: func(t *testing.T, f *mergeFixture) {
			productionBuildGit(t, f.repo, "switch", "-c", "other")
		}},
		{name: "dirty tracked", refusal: "dirty_worktree", message: "base.txt", change: func(t *testing.T, f *mergeFixture) {
			f.write(t, "base.txt", "user edit\n")
		}},
		{name: "dirty index", refusal: "dirty_worktree", message: "staged.txt", change: func(t *testing.T, f *mergeFixture) {
			f.write(t, "staged.txt", "user edit\n")
			productionBuildGit(t, f.repo, "add", "staged.txt")
		}},
		{name: "active Git operation", refusal: "working_copy_busy", change: func(t *testing.T, f *mergeFixture) {
			f.write(t, filepath.Join(".git", "MERGE_HEAD"), f.payload.CandidateCommit+"\n")
		}},
		{name: "builder copy busy", refusal: "working_copy_busy", change: func(t *testing.T, f *mergeFixture) {
			f.cp.builderCopyTurn <- struct{}{}
			t.Cleanup(func() { <-f.cp.builderCopyTurn })
		}},
		{name: "test copy busy", refusal: "working_copy_busy", change: func(t *testing.T, f *mergeFixture) {
			f.cp.workingCopyTurn <- struct{}{}
			t.Cleanup(func() { <-f.cp.workingCopyTurn })
		}},
		{name: "workspace busy", refusal: "working_copy_busy", change: func(t *testing.T, f *mergeFixture) {
			f.cp.workspaceMu.Lock()
			t.Cleanup(f.cp.workspaceMu.Unlock)
		}},
		{name: "worktree hooks", refusal: "merge_conflict", message: "tracked working tree", change: func(t *testing.T, f *mergeFixture) {
			productionBuildGit(t, f.repo, "config", "core.hooksPath", ".githooks")
		}},
		{name: "hook symlink into worktree", refusal: "merge_conflict", message: "tracked working tree", change: func(t *testing.T, f *mergeFixture) {
			hooks := t.TempDir()
			productionBuildGit(t, f.repo, "config", "core.hooksPath", hooks)
			require.NoError(t, os.Symlink(filepath.Join(f.repo, "candidate.txt"), filepath.Join(hooks, "post-merge")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t, "evaluator", "")
			tc.change(t, f)
			before := productionBuildGit(t, f.repo, "status", "--porcelain")
			result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
			requireMergeRefusal(t, err, tc.refusal, tc.message)
			assert.Nil(t, result)
			assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
			assert.Equal(t, before, productionBuildGit(t, f.repo, "status", "--porcelain"))
			assert.Empty(t, f.team.stopped)
		})
	}
}

func TestMergeChangeChecksLiveApprovalAndPublication(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"tests changed", "binaries changed", "promotion unavailable", "approval changed during lookup", "drop during lookup"} {
		t.Run(name, func(t *testing.T) {
			f := newMergeFixture(t, "written", "")
			target := &promotionTargetStub{artifacts: map[string]string{}}
			f.cp.resolvePromotionTarget = func(_ context.Context, workspace string) (PromotionTarget, error) {
				assert.Equal(t, f.repo, workspace)
				switch name {
				case "approval changed during lookup":
					record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
					record.card.Approval.ReportDigest = strings.Repeat("0", 64)
					saveMetadataRecord(t, f.cp, record)
				case "drop during lookup":
					_, err := f.cp.DropBuild(f.ctx, f.dropPayload())
					require.NoError(t, err)
				}
				return target, nil
			}
			switch name {
			case "tests changed":
				saveListedTestState(t, f.cp, f.payload.ChangeID, testsAccepted, f.build.Base)
			case "binaries changed":
				target.artifacts["candidate"] = "a different binary"
			case "promotion unavailable":
				target.artifactsErr = errors.New("release is unavailable")
			}
			_, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
			requireMergeRefusal(t, err, "not_approved", "current approval")
			assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
			if name == "drop during lookup" {
				assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
			} else {
				assert.Empty(t, f.team.stopped)
			}
		})
	}
}

// gitCommandSource is one place from which Git could run a project command
// during the merge, and the detail the refusal must name.
type gitCommandSource struct {
	name, detail string
}

// TestMergeChangeRefusesGitAttributeCommandsBeforeReadingTheWorktree refuses a
// merge that could run a command from the project before Git reads its working
// tree. Each row changes only its own fixture repository, so the rows run in
// parallel. The row that needs this process's environment runs in
// TestMergeChangeRefusesGlobalGitConfigFromTheWorktree.
func TestMergeChangeRefusesGitAttributeCommandsBeforeReadingTheWorktree(t *testing.T) {
	t.Parallel()
	for _, tc := range []gitCommandSource{
		{name: "info attributes", detail: "local info/attributes"},
		{name: "ignored live attributes", detail: "nested/.gitattributes"},
		{name: "modified live attributes", detail: "worktree's \"nested/.gitattributes\""},
		{name: "staged attributes", detail: "index's \"nested/.gitattributes\""},
		{name: "candidate attributes", detail: "nested/.gitattributes"},
		{name: "opaque candidate attributes", detail: "nested/.gitattributes"},
		{name: "suite attributes", detail: "nested/.gitattributes"},
		{name: "global attributes", detail: "global Git attributes file"},
		{name: "default merge driver", detail: "merge.fixture.driver"},
		{name: "command hook", detail: "hook.fixture.command"},
		{name: "worktree config include", detail: "configuration from the project working tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkGitCommandRefusal(t, tc)
		})
	}
}

// TestMergeChangeRefusesGlobalGitConfigFromTheWorktree points this process's
// XDG_CONFIG_HOME, from which every Git command Highbay starts reads its global
// configuration, into the project working tree, and checks that the merge is
// refused. It stays serial because it changes the process environment.
func TestMergeChangeRefusesGlobalGitConfigFromTheWorktree(t *testing.T) {
	checkGitCommandRefusal(t, gitCommandSource{
		name: "worktree global config", detail: "configuration from the project working tree",
	})
}

// checkGitCommandRefusal adds one command source to its own fixture and
// checks that the merge is refused before any project command runs and leaves
// the branch, index and files unchanged.
func checkGitCommandRefusal(t *testing.T, tc gitCommandSource) {
	t.Helper()
	f := newMergeFixture(t, "written", "conflict")
	const marker = "printf invoked > .git/fixture-command-ran"
	const attrs = "*.css linguist-generated=false\n* filter=fixture merge=fixture\n"
	switch tc.name {
	case "info attributes":
		f.write(t, ".git/info/attributes", attrs)
	case "ignored live attributes":
		f.write(t, ".git/info/exclude", "nested/\n")
		require.NoError(t, os.Mkdir(filepath.Join(f.repo, "nested"), 0o700))
		f.write(t, "nested/.gitattributes", attrs)
	case "modified live attributes", "staged attributes":
		const name = "nested/.gitattributes"
		const metadata = "*.css linguist-generated=false\n"
		staged, live := metadata, attrs
		if tc.name == "staged attributes" {
			staged, live = live, staged
		}
		require.NoError(t, os.Mkdir(filepath.Join(f.repo, "nested"), 0o700))
		f.write(t, name, staged)
		productionBuildGit(t, f.repo, "add", name)
		f.write(t, name, live)
	case "candidate attributes", "suite attributes":
		addMergeFixtureAttributes(t, f, tc.name == "suite attributes", attrs)
	case "opaque candidate attributes":
		addMergeFixtureAttributes(t, f, false, "*.css linguist-language=CSS linguist-unrecognized\n")
	case "global attributes":
		path := filepath.Join(t.TempDir(), "attributes")
		require.NoError(t, os.WriteFile(path, []byte(attrs), 0o600))
		productionBuildGit(t, f.repo, "config", "core.attributesFile", path)
	case "default merge driver":
		productionBuildGit(t, f.repo, "config", "merge.default", "fixture")
	case "command hook":
		productionBuildGit(t, f.repo, "config", "hook.fixture.command", marker)
		productionBuildGit(t, f.repo, "config", "hook.fixture.event", "post-merge")
	case "worktree config include":
		productionBuildGit(t, f.repo, "config", "include.path", "../future-worktree-config")
	case "worktree global config":
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.repo, "future-config"))
	}
	before := productionBuildGit(t, f.repo, "ls-files", "--stage")
	productionBuildGit(t, f.repo, "config", "filter.fixture.clean", marker+" && cat")
	productionBuildGit(t, f.repo, "config", "merge.fixture.driver", marker)
	// A changed timestamp makes Git status check the file's content,
	// which could invoke a clean filter even when the bytes still match.
	stamp := time.Unix(1, 0)
	require.NoError(t, os.Chtimes(filepath.Join(f.repo, "base.txt"), stamp, stamp))

	result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
	requireMergeRefusal(t, err, "merge_conflict", tc.detail)
	assert.Contains(t, err.Error(), "merge the approved commits manually")
	assert.NotContains(t, err.Error(), marker)
	assert.Nil(t, result)
	assert.Empty(t, f.team.stopped)
	assert.NoFileExists(t, filepath.Join(f.repo, ".git", "fixture-command-ran"))
	assert.NoFileExists(t, filepath.Join(f.repo, ".git", "MERGE_HEAD"))
	assert.NoFileExists(t, filepath.Join(f.repo, "candidate.txt"))
	assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	assert.Equal(t, before, productionBuildGit(t, f.repo, "ls-files", "--stage"))
	base, err := os.ReadFile(filepath.Join(f.repo, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "base contents\n", string(base))
}

func TestMergeChangeAllowsMetadataWithUnusedGitHelpers(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	const metadata = `# Describe generated assets
*.css linguist-generated=false linguist-language=CSS
vendor/** linguist-vendored -linguist-detectable
docs/** linguist-documentation
`
	addMergeFixtureAttributes(t, f, false, metadata)
	config := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(config, []byte("[filter \"lfs\"]\nprocess = printf invoked > .git/fixture-command-ran\n"), 0o600))
	productionBuildGit(t, f.repo, "config", "include.path", config)
	productionBuildGit(t, f.repo, "config", "merge.fixture.driver", "printf invoked > .git/fixture-command-ran")
	result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
	require.NoError(t, err)
	assert.Equal(t, f.branch, result.Branch)
	assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
	assert.NoFileExists(t, filepath.Join(f.repo, ".git", "fixture-command-ran"))
	data, err := os.ReadFile(filepath.Join(f.repo, "nested/.gitattributes"))
	require.NoError(t, err)
	assert.Equal(t, metadata, string(data))
}

// addMergeFixtureAttributes places rules in only one approved input tree.
func addMergeFixtureAttributes(t *testing.T, f *mergeFixture, suite bool, attributes string) {
	t.Helper()
	role := testwriter.BuilderRole
	if suite {
		role = testwriter.TestsRole
	}
	productionBuildGit(t, f.repo, "switch", role.Branch(f.build.Number))
	require.NoError(t, os.Mkdir(filepath.Join(f.repo, "nested"), 0o700))
	f.write(t, "nested/.gitattributes", attributes)
	productionBuildGit(t, f.repo, "add", "nested/.gitattributes")
	productionBuildGit(t, f.repo, "commit", "-m", "Add fixture attributes")
	commit := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	productionBuildGit(t, f.repo, "switch", f.branch)
	if suite {
		f.build.TestWriter.Commit = commit
		f.suite = commit
		f.cp.mu.Lock()
		err := f.cp.cards.saveOpenBuild(f.build)
		f.cp.mu.Unlock()
		require.NoError(t, err)
	} else {
		f.payload.CandidateCommit = commit
	}
	f.saveApprovedRun(t)
}

func TestDropBuildStopsWorkersOnlyAfterSave(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	f.team.onStop = func(context.Context) error {
		build, err := f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
		require.NoError(t, err)
		started, ok := build.Build.AsStarted()
		require.True(t, ok)
		assert.Equal(t, genhighbay.BuildDispositionKindDropped, started.Taking.Kind())
		return errors.New("worker teardown failed")
	}
	_, err := f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
	require.NoError(t, err)
	assert.Empty(t, f.team.stopped)
	provenance, found, err := f.cp.cards.loadMadeFrom()
	require.NoError(t, err)
	if !found {
		provenance = madeFromRecord{Write: 1, Start: madeFromStart{Write: 1}}
	}
	provenance.Request = &pendingDraftRequest{ChangeID: f.payload.ChangeID, UpdateID: "pending-request", Revision: strings.Repeat("a", 64)}
	require.NoError(t, f.cp.cards.saveMadeFrom(provenance))
	beforeDrop := provenance.Start.Write
	staging := filepath.Join(f.cp.cards.dir, madeFromStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	_, err = f.cp.DropBuild(f.ctx, f.dropPayload())
	assert.ErrorContains(t, err, "save dropped build")
	assert.Empty(t, f.team.stopped)
	provenance, _, err = f.cp.cards.loadMadeFrom()
	require.NoError(t, err)
	require.NotNil(t, provenance.Request)
	require.NoError(t, os.Remove(staging))
	_, err = f.cp.DropBuild(f.ctx, f.dropPayload())
	require.NoError(t, err, "a teardown failure cannot undo the durable drop")
	assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
	provenance, _, err = f.cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Greater(t, provenance.Start.Write, beforeDrop)
	assert.Nil(t, provenance.Request)
	_, err = f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
	require.NoError(t, err)
	_, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
	requireMergeRefusal(t, err, "not_approved", "open build")
	assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
	assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
}

// dropPayload names the open start the user saw.
func (f *mergeFixture) dropPayload() *genhighbay.DropBuildPayload {
	return &genhighbay.DropBuildPayload{
		ChangeID: f.payload.ChangeID, StartedAt: f.build.StartedAt.Format(time.RFC3339Nano),
	}
}

// newMergeFixture creates the project's divergent approved commits and saves
// the exact build and approval that a consumer of Approve would send back.
func newMergeFixture(t *testing.T, source, failure string) *mergeFixture {
	t.Helper()
	shape := ""
	switch {
	case failure == "conflict":
		shape = "conflict"
	case failure == "ignored ancestor collision" || failure == "ignored submodule collision":
		shape = failure
	case strings.HasPrefix(failure, "ignored "):
		shape = "ignored"
	}
	cacheKey := source + ":" + shape
	raw, _ := mergeFixtureCache.LoadOrStore(cacheKey, &cachedMergeState{})
	cached := raw.(*cachedMergeState)
	cached.once.Do(func() {
		cached.owner = t.Name()
		tmpRoot, err := os.MkdirTemp("", "highbay-merge-fixture-*")
		if err != nil {
			cached.err = err
			return
		}
		defer os.RemoveAll(tmpRoot)
		repoDir := filepath.Join(tmpRoot, "repo")
		cardsDir := filepath.Join(tmpRoot, "cards")
		if err := os.MkdirAll(repoDir, 0o755); err != nil {
			cached.err = err
			return
		}
		seedTeam := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
		seedOpts := Options{
			Team:          &TeamBinding{Owner: "alice@example.com", Service: seedTeam},
			BuildCacheDir: filepath.Join(tmpRoot, "build-cache"),
			WorkspaceDir:  repoDir,
			CardsDir:      cardsDir,
		}
		roles := buildRolesBuilderOnly
		if source == "written" {
			roles = buildRolesBuilderAndTestWriter
			seedOpts.RunsDir = filepath.Join(tmpRoot, "runs")
			seedOpts.WrittenTestRuns = &WrittenTestRuns{ReportDir: filepath.Join(tmpRoot, "reports"), Timeout: time.Minute}
		} else {
			seedOpts.Verification = &VerificationConfig{
				RunsDir: filepath.Join(tmpRoot, "runs"),
				Plan: verify.Plan{
					CandidateRepo: "/repos/candidate", CandidateModule: ".", Binaries: map[string]string{"orders": "./cmd/orders"},
					SuiteRepo: "/repos/suite", SuiteCommit: strings.Repeat("b", 40), SuiteModule: "eval",
					SuiteCommand: "./cmd/fixture-evals", ReportDir: filepath.Join(tmpRoot, "reports"),
				},
				Command: []string{"/bin/sh", "-c", "exit 0", "sh"},
				Timeout: time.Hour,
			}
		}
		seedOpts = buildFixtureOptions(t, seedOpts)
		seedCP, err := newControlPlaneFixture(seedOpts)
		if err != nil {
			cached.err = err
			return
		}
		defer func() {
			if seedCP != nil {
				cached.err = errors.Join(cached.err, seedCP.Close())
			}
		}()
		ws := seedCP.activeWorkspaceDir
		cached.branch = productionBuildGit(t, ws, "branch", "--show-current")
		require.NoError(t, os.WriteFile(filepath.Join(ws, "base.txt"), []byte("base contents\n"), 0o600))
		if strings.HasPrefix(shape, "ignored") {
			require.NoError(t, os.WriteFile(filepath.Join(ws, ".gitignore"), []byte("tests.txt\nblocked\nlibrary\n"), 0o600))
			productionBuildGit(t, ws, "add", ".gitignore")
		}
		if shape == "ignored submodule collision" {
			writeTree(t, ws, map[string]string{".gitmodules": "[submodule \"library\"]\n path = library\n ignore = all\n"})
			productionBuildGit(t, ws, "add", ".gitmodules")
		}
		writeTree(t, ws, map[string]string{importguard.InventoryPath: shopInventoryFixture})
		productionBuildGit(t, ws, "add", "base.txt", importguard.InventoryPath)
		productionBuildGit(t, ws, "commit", "-m", "Record merge base with the Build inventory")
		saveCard(t, seedCP, nil)
		card := attachBuildSnapshot(t, seedCP, "chg")
		seedBuild := fixtureOpenBuild(t, seedCP, card, roles)
		productionBuildGit(t, ws, "switch", "-c", testwriter.BuilderRole.Branch(seedBuild.Number))
		require.NoError(t, os.WriteFile(filepath.Join(ws, "candidate.txt"), []byte("approved change\n"), 0o600))
		if shape == "conflict" {
			require.NoError(t, os.WriteFile(filepath.Join(ws, "base.txt"), []byte("builder content\n"), 0o600))
		}
		productionBuildGit(t, ws, "add", "candidate.txt", "base.txt")
		productionBuildGit(t, ws, "commit", "-m", "Build candidate")
		cached.payload = mergeSelection{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			CandidateCommit: productionBuildGit(t, ws, "rev-parse", "HEAD"), ReportDigest: strings.Repeat("a", 64),
			TargetBranch: cached.branch,
		}
		if source == "written" {
			productionBuildGit(t, ws, "switch", "-c", testwriter.TestsRole.Branch(seedBuild.Number), seedBuild.Base)
			testsPath := "tests.txt"
			if shape == "ignored ancestor collision" {
				require.NoError(t, os.Mkdir(filepath.Join(ws, "blocked"), 0o700))
				testsPath = "blocked/tests.txt"
			}
			require.NoError(t, os.WriteFile(filepath.Join(ws, testsPath), []byte("accepted tests\n"), 0o600))
			if shape == "conflict" {
				require.NoError(t, os.WriteFile(filepath.Join(ws, "base.txt"), []byte("test writer content\n"), 0o600))
			}
			productionBuildGit(t, ws, "add", "-f", testsPath, "base.txt")
			if shape == "ignored submodule collision" {
				productionBuildGit(t, ws, "update-index", "--add", "--cacheinfo", "160000,"+seedBuild.Base+",library")
			}
			productionBuildGit(t, ws, "commit", "-m", "Accept written tests")
			cached.suite = productionBuildGit(t, ws, "rev-parse", "HEAD")
			seedBuild.TestWriter = testWriterAssignment{State: testsAccepted, Commit: cached.suite, CheckedAt: time.Now().UTC()}
		} else {
			cached.suite = seedOpts.Verification.Plan.SuiteCommit
		}
		productionBuildGit(t, ws, "switch", cached.branch)
		seedCP.mu.Lock()
		saveErr := seedCP.cards.saveOpenBuild(seedBuild)
		seedCP.mu.Unlock()
		if saveErr != nil {
			cached.err = saveErr
			return
		}
		if err := seedCP.Close(); err != nil {
			cached.err = err
			return
		}
		seedCP = nil
		cached.repoTree, cached.err = snapshotFixtureTree(ws)
		if cached.err == nil {
			cached.cardsTree, cached.err = snapshotFixtureTree(cardsDir)
		}
		cached.ready = cached.err == nil
	})
	require.NoError(t, cached.err)
	require.Truef(t, cached.ready, "merge fixture setup failed in %s", cached.owner)
	repoDir := filepath.Join(realTempDir(t), "repo")
	cardsDir := filepath.Join(realTempDir(t), "cards")
	require.NoError(t, materializeFixtureTree(repoDir, cached.repoTree))
	require.NoError(t, materializeFixtureTree(cardsDir, cached.cardsTree))
	if err := os.Remove(filepath.Join(cardsDir, "lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}

	team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
	opts := Options{
		Team:           &TeamBinding{Owner: "alice@example.com", Service: team},
		WorkspaceDir:   repoDir,
		CardsDir:       cardsDir,
		HighbayVersion: testHighbayVersion,
	}
	var reportDir string
	if source == "written" {
		opts.RunsDir = t.TempDir()
		reportDir = t.TempDir()
		opts.WrittenTestRuns = &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute}
	} else {
		cfg := verificationConfig(t)
		cfg.Plan.SuiteCommit = cached.suite
		opts.Verification = cfg
		reportDir = cfg.Plan.ReportDir
	}
	cp := newControlPlane(t, opts)
	cp.mu.Lock()
	loadedBuild, hasBuild, loadErr := cp.cards.loadOpenBuild()
	cp.mu.Unlock()
	require.NoError(t, loadErr)
	require.True(t, hasBuild)
	fixture := &mergeFixture{
		cp:        cp,
		team:      team,
		ctx:       asCaller("alice@example.com", CallerUser),
		payload:   cached.payload,
		build:     loadedBuild,
		repo:      cp.activeWorkspaceDir,
		branch:    cached.branch,
		suite:     cached.suite,
		reportDir: reportDir,
	}
	fixture.payload.ExpectedHeadCommit = productionBuildGit(t, fixture.repo, "rev-parse", "HEAD")
	fixture.saveApprovedRun(t)
	return fixture
}

// saveApprovedRun records the passing result of the fixture after its inputs change.
func (f *mergeFixture) saveApprovedRun(t *testing.T) {
	t.Helper()
	saveAssembledCandidateFixture(t, f.cp, f.payload.CandidateCommit)
	f.build = mustOpenBuildFile(t, f.cp)
	report := f.writeReport(t, passingReport)
	record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
	stored, _, err := verifyrun.Read(f.cp.runsDir, f.payload.RunID)
	require.NoError(t, err)
	record.card.Approval = &genhighbay.PromotionApproval{
		ApprovedBy: f.cp.team.Owner, CandidateCommit: f.payload.CandidateCommit, ReportDigest: report.Digest,
		TargetID: f.payload.TargetID, RunID: f.payload.RunID, Agreements: runAgreementSummaries(stored.StoryContext.Agreements),
		SuiteCommit: f.suite, SuiteID: report.Binding.SuiteID, Environment: report.Binding.Environment,
		ScenarioCount: report.Counts.Required, Artifacts: map[string]string{}, TestSource: approvalTestSource(stored.Plan.Tests, f.suite),
	}
	saveMetadataRecord(t, f.cp, record)
}

// write creates a plain fixture file under its temporary project.
func (f *mergeFixture) write(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, path), []byte(content), 0o600))
}

// identity names the exact start to which worker teardown must apply.
func (f *mergeFixture) identity() BuildIdentity {
	return BuildIdentity{ChangeID: f.build.ChangeID, StartedAt: f.build.StartedAt}
}

// requireMergeRefusal checks the user-facing service error and any expected detail.
func requireMergeRefusal(t *testing.T, err error, name, detail string) {
	t.Helper()
	var refusal *goa.ServiceError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, name, refusal.Name)
	assert.Contains(t, refusal.Message, detail)
}

// TestMergeChangeKeepsAnotherOperationsWorkBetweenWrites changes the project
// between the candidate's and the tests' merges, the window a check at the
// start of the merge cannot see. Highbay must not write the tests' merge, and
// must not roll back over the other operation's work.
func TestMergeChangeKeepsAnotherOperationsWorkBetweenWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hook, cause string
		// check inspects the project the other operation left.
		check func(t *testing.T, f *mergeFixture)
	}{
		{
			name: "branch switched", hook: "git switch --quiet -c other\n", cause: "switched from branch",
			check: func(t *testing.T, f *mergeFixture) {
				assert.Equal(t, "other", productionBuildGit(t, f.repo, "branch", "--show-current"))
				assert.Equal(t, f.payload.CandidateCommit, productionBuildGit(t, f.repo, "rev-parse", f.branch),
					"the candidate's merge is kept, not reset")
			},
		},
		{
			name: "tip moved", hook: "git commit --quiet --allow-empty -m 'Another operation'\n", cause: "no longer holds only Highbay's merge",
			check: func(t *testing.T, f *mergeFixture) {
				assert.Equal(t, f.branch, productionBuildGit(t, f.repo, "branch", "--show-current"))
				assert.Equal(t, "Another operation", productionBuildGit(t, f.repo, "log", "-1", "--format=%s"),
					"the other operation's commit is kept")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t, "written", "")
			require.NoError(t, os.MkdirAll(filepath.Join(f.repo, ".git", "hooks"), 0o700))
			productionBuildGit(t, f.repo, "config", "--unset", "core.hooksPath")
			// Git runs post-merge after the candidate's fast-forward, before
			// the tests' merge starts.
			require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "hooks", "post-merge"), []byte("#!/bin/sh\n"+tc.hook), 0o700))

			result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
			requireMergeRefusal(t, err, "merge_conflict", "merged nothing more and undid nothing")
			assert.Contains(t, err.Error(), tc.cause)
			assert.Nil(t, result)
			assert.Empty(t, f.team.stopped)
			holders := strings.Fields(productionBuildGit(t, f.repo, "branch", "--contains", f.suite, "--format=%(refname:short)"))
			assert.NotContains(t, holders, "other", "the tests' merge never ran on another branch")
			assert.NotContains(t, holders, f.branch, "the tests' merge never ran on the original branch")
			tc.check(t, f)
		})
	}
}

// TestMergeChangeRollbackKeepsAnotherOperationsWork fails the tests' merge
// after another operation moved the branch during it. Rolling back to the
// original tip would discard that operation's commit, so nothing is undone.
func TestMergeChangeRollbackKeepsAnotherOperationsWork(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	require.NoError(t, os.MkdirAll(filepath.Join(f.repo, ".git", "hooks"), 0o700))
	productionBuildGit(t, f.repo, "config", "--unset", "core.hooksPath")
	// The candidate fast-forwards; Git calls commit-msg only for the tests'
	// merge commit, which this hook refuses after moving the branch.
	hook := "#!/bin/sh\n" +
		"ref=$(git symbolic-ref HEAD)\n" +
		"other=$(git commit-tree \"$(git rev-parse 'HEAD^{tree}')\" -p HEAD -m 'Another operation')\n" +
		"git update-ref \"$ref\" \"$other\"\n" +
		"echo 'fixture commit hook refused' >&2\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "hooks", "commit-msg"), []byte(hook), 0o700))

	result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
	requireMergeRefusal(t, err, "merge_conflict", "Highbay undid nothing")
	assert.Contains(t, err.Error(), "fixture commit hook refused")
	assert.Nil(t, result)
	assert.Empty(t, f.team.stopped)
	assert.Equal(t, f.branch, productionBuildGit(t, f.repo, "branch", "--show-current"))
	assert.Equal(t, "Another operation", productionBuildGit(t, f.repo, "log", "-1", "--format=%s"), "the other operation's commit is kept")
	assert.Equal(t, f.payload.CandidateCommit, productionBuildGit(t, f.repo, "rev-parse", "HEAD^"), "the candidate's merge is not undone")
}

// TestMergeChangeReceiptNamesTheTargetBranch runs a hook after the only
// merge write. The receipt must report the target branch's own tip, and only
// when that tip holds the approved commit; otherwise nothing is undone and
// the outcome is reported as unconfirmed.
func TestMergeChangeReceiptNamesTheTargetBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hook string
		landed     bool
	}{
		{"switched away", "git switch --quiet -c other ORIG_HEAD\n", true},
		{"target reset", "git reset --quiet --hard ORIG_HEAD\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t, "evaluator", "")
			require.NoError(t, os.MkdirAll(filepath.Join(f.repo, ".git", "hooks"), 0o700))
			productionBuildGit(t, f.repo, "config", "--unset", "core.hooksPath")
			require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "hooks", "post-merge"), []byte("#!/bin/sh\n"+tc.hook), 0o700))

			result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
			if tc.landed {
				require.NoError(t, err)
				assert.Equal(t, f.branch, result.Branch)
				assert.Equal(t, f.payload.CandidateCommit, result.HeadCommit, "the receipt names the target branch's tip, not HEAD")
				assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", f.branch), result.HeadCommit)
				assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped)
				return
			}
			requireMergeRefusal(t, err, "merge_conflict", "could not confirm that branch")
			assert.Contains(t, err.Error(), "differs from the prepared result")
			assert.Nil(t, result)
			assert.Empty(t, f.team.stopped, "workers stay while the outcome is unconfirmed")
			assert.Equal(t, f.build.Base, productionBuildGit(t, f.repo, "rev-parse", f.branch), "Highbay undid nothing more")
		})
	}
}

// TestMergeChangeRefusesLaterHookCommit verifies that ancestry alone cannot
// certify a later change after Git applied the generated review document.
func TestMergeChangeRefusesLaterHookCommit(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "docs", "design"), 0o700))
	f.write(t, "docs/design/index.md", "# Design\n")
	productionBuildGit(t, f.repo, "add", "--", "docs/design/index.md")
	productionBuildGit(t, f.repo, "commit", "-m", "Create the project design")
	f.payload.ExpectedHeadCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	hooks := t.TempDir()
	productionBuildGit(t, f.repo, "config", "core.hooksPath", hooks)
	hook := "#!/bin/sh\n" +
		"grep -q 'Review and verification' docs/design/index.md || exit 0\n" +
		"printf 'work recorded by the local hook\\n' > follow-up.txt\n" +
		"git add -- follow-up.txt && git commit --quiet -m 'Follow-up from the hook'\n"
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "post-merge"), []byte(hook), 0o700))

	result, err := testApplyMerge(t, f.cp, f.ctx, &f.payload)
	requireMergeRefusal(t, err, "merge_conflict", "differs from the prepared result")
	assert.Nil(t, result)
	assert.Empty(t, f.team.stopped)
	assert.Equal(t, "Follow-up from the hook", productionBuildGit(t, f.repo, "log", "-1", "--format=%s", f.branch))
	assert.Equal(t, "Record build review and verification",
		productionBuildGit(t, f.repo, "log", "-1", "--format=%s", f.branch+"^"))
	assert.FileExists(t, filepath.Join(f.repo, "follow-up.txt"))

	workspace, err := f.cp.GetWorkspace(f.ctx)
	require.NoError(t, err)
	assert.NotNil(t, workspace.OpenBuild)
	assert.Empty(t, workspace.Merged, "the workspace cannot infer a matching merge from ancestry")
	detail, err := f.cp.GetBuild(f.ctx, &genhighbay.GetBuildPayload{ChangeID: f.payload.ChangeID})
	require.NoError(t, err)
	open, ok := detail.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindPassed, open.Taking.Kind())
	status, err := f.cp.ProjectStatus(f.ctx)
	require.NoError(t, err)
	assert.NotEqual(t, "merged", status.Stage)
	build, found, err := f.cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, build.MergeAttempt)
	assert.True(t, build.MergeAttempt.Unconfirmed)

	// The owner can preserve the extra commit, remove the hook, and review the
	// current destination. Existing candidate work must not apply again.
	require.NoError(t, os.Remove(filepath.Join(hooks, "post-merge")))
	f.payload.ExpectedHeadCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	result, err = testApplyMerge(t, f.cp, f.ctx, &f.payload)
	require.NoError(t, err)
	assert.Equal(t, f.branch, result.Branch)
	assert.FileExists(t, filepath.Join(f.repo, "follow-up.txt"))
}

// TestMergeChangeReopensAnExactLanding covers the gap between the Git write
// and closing the build record, then progresses the branch independently.
func TestMergeChangeReopensAnExactLanding(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	f.write(t, "owner.txt", "Work on the reviewed destination.\n")
	productionBuildGit(t, f.repo, "add", "--", "owner.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Advance the reviewed destination")
	f.payload.ExpectedHeadCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	hooks := t.TempDir()
	productionBuildGit(t, f.repo, "config", "core.hooksPath", hooks)
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "post-merge"),
		[]byte("#!/bin/sh\nprintf 'ran\\n' >> hook-runs.txt\n"), 0o700))
	review, err := f.cp.PrepareMergeReview(f.ctx, &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID})
	require.NoError(t, err)
	action := &genhighbay.MergeChangePayload{ChangeID: f.payload.ChangeID, RunID: f.payload.RunID, ReviewID: review.ID}
	evidence := comparisonFixtureEvidence(t, f)
	f.cp.mu.Lock()
	landed, err := f.cp.mergeIntoCurrentBranch(f.ctx, f.repo, "", f.branch,
		f.payload.ExpectedHeadCommit, evidence, nil, func(comparison mergeComparison) error {
			build := f.build
			build.MergeAttempt = &mergeAttempt{
				TargetID: string(f.payload.TargetID), RunID: f.payload.RunID, Branch: f.branch, ReviewID: review.ID,
				BaseCommit: f.payload.ExpectedHeadCommit, Tree: comparison.tree,
			}
			return f.cp.cards.saveOpenBuild(build)
		})
	f.cp.mu.Unlock()
	require.NoError(t, err)
	require.NotNil(t, landed)

	// The same tree and accepted candidate do not prove a landing without
	// the reviewed base in their history. Retain the actual landing for retry.
	tree := productionBuildGit(t, f.repo, "rev-parse", landed.HeadCommit+"^{tree}")
	replacement := productionBuildGit(t, f.repo, "commit-tree", tree,
		"-p", f.payload.CandidateCommit, "-m", "Record the same content independently")
	ref := "refs/heads/" + f.branch
	productionBuildGit(t, f.repo, "update-ref", ref, replacement, landed.HeadCommit)
	_, err = f.cp.MergeChange(f.ctx, action)
	requireMergeRefusal(t, err, "branch_changed", replacement)
	productionBuildGit(t, f.repo, "update-ref", ref, landed.HeadCommit, replacement)

	result, err := f.cp.MergeChange(f.ctx, action)
	require.NoError(t, err)
	assert.Equal(t, landed.HeadCommit, result.HeadCommit)
	runs, err := os.ReadFile(filepath.Join(f.repo, "hook-runs.txt"))
	require.NoError(t, err)
	assert.Equal(t, "ran\n", string(runs), "recovering the receipt never runs a hook again")

	f.write(t, "next.txt", "later work\n")
	productionBuildGit(t, f.repo, "add", "--", "next.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Continue in the project")
	workspace, err := f.cp.GetWorkspace(f.ctx)
	require.NoError(t, err)
	require.Len(t, workspace.Merged, 1)
	require.NotNil(t, workspace.Merged[0].Landing)
	assert.Equal(t, landed.HeadCommit, workspace.Merged[0].Landing.HeadCommit)
	status, err := f.cp.ProjectStatus(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, "merged", status.Stage)
}
