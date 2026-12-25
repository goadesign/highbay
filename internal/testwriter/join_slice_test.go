// This file proves that switching a Builder's slice preserves ignored files.
package testwriter

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJoinSliceProtectsIgnoredFiles checks a new branch, an existing
// branch beyond its base, an interrupted switch, and changes outside eval/.
// Git must leave ignored data, the old branch and its index intact.
func TestJoinSliceProtectsIgnoredFiles(t *testing.T) {
	t.Parallel()

	const labels = "eval/gen/orders/assets/labels"
	const notes = "eval/gen/orders/assets/notes"
	const service = "services/orders/orders.go"
	const scratch = "scratch/private/labels"
	const neighbor = "unrelated/keep"
	const local = "local evaluator work\n"
	const leftover = "builder-notes.txt"
	const updated = "package orders // next base\n"
	for _, scenario := range []struct {
		name        string
		localPath   string
		incoming    string
		previous    string
		existing    bool
		interrupted bool
		leftovers   bool
		blocked     bool
		alias       bool
		gitlink     bool
	}{
		{name: "same path", localPath: labels, incoming: labels, blocked: true},
		{name: "ignored parent", localPath: "eval/gen", incoming: labels, blocked: true},
		{name: "ignored child", localPath: labels, incoming: "eval/gen/orders/assets", blocked: true},
		{name: "existing branch tip", localPath: labels, incoming: labels, existing: true, blocked: true},
		{name: "interrupted switch", localPath: labels, incoming: labels, interrupted: true, blocked: true},
		{name: "earlier leftovers", localPath: labels, incoming: labels, leftovers: true, blocked: true},
		{name: "disjoint path", localPath: notes, incoming: labels},
		{name: "outside eval with leftovers", localPath: scratch, incoming: scratch, leftovers: true, blocked: true},
		{name: "ignored ancestor outside eval", localPath: "scratch", incoming: scratch, blocked: true},
		{name: "directory becomes a file", localPath: scratch, incoming: "scratch/private", previous: "scratch/private/tracked", blocked: true},
		{name: "deletion keeps ignored sibling", localPath: scratch, incoming: service, previous: "scratch/private/tracked"},
		{name: "filesystem alias", localPath: "scratch/private/Labels", incoming: scratch, alias: true},
		{name: "gitlink leaves an existing directory", localPath: scratch, incoming: "scratch", gitlink: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			start := map[string]string{
				".gitignore": "/" + scenario.localPath + "\n/unrelated/\n",
				service:      "package orders\n",
			}
			if scenario.previous != "" {
				start[scenario.previous] = "earlier tracked file\n"
			}
			repo, _ := newProject(t, start)
			base := runGit(t, repo, "rev-parse", "HEAD")
			oldBranch, nextBranch := SliceBranch(1, "orders"), SliceBranch(2, "orders")
			role := BuilderSlotRole(1)
			copy, err := MakeCopy(t.Context(), repo, role, oldBranch, base)
			require.NoError(t, err)
			writeFiles(t, copy.Dir(), map[string]string{scenario.localPath: local, neighbor: local})
			require.Equal(t, scenario.localPath, runGit(t, copy.Dir(), "check-ignore", "--", scenario.localPath))
			require.Empty(t, runGit(t, copy.Dir(), "status", "--porcelain"))
			blocked := scenario.blocked
			if scenario.alias {
				_, err := os.Lstat(filepath.Join(copy.Dir(), filepath.FromSlash(scenario.incoming)))
				require.True(t, err == nil || os.IsNotExist(err), "%v", err)
				blocked = err == nil
			}

			if scenario.previous != "" {
				runGit(t, repo, "rm", "--", scenario.previous)
			}
			writeFiles(t, repo, map[string]string{service: updated})
			runGit(t, repo, "add", "--", service)
			if scenario.gitlink {
				runGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+base+","+scenario.incoming)
			} else if scenario.incoming != service {
				writeFiles(t, repo, map[string]string{scenario.incoming: "incoming assignment file\n"})
				runGit(t, repo, "add", "-f", "--", scenario.incoming)
			}
			runGit(t, repo, "commit", "-m", "Prepare next Builder base")
			next := runGit(t, repo, "rev-parse", "HEAD")
			joinBase := next
			if scenario.existing {
				runGit(t, repo, "branch", nextBranch, next)
				joinBase = base
			}
			if scenario.interrupted {
				// Git wrote one target file before moving HEAD.
				writeFiles(t, copy.Dir(), map[string]string{service: updated})
			}
			if scenario.leftovers {
				writeFiles(t, copy.Dir(), map[string]string{leftover: "ordinary leftover\n"})
			}
			index := filepath.Join(copy.gitDir, "index")
			beforeIndex, err := os.ReadFile(index)
			require.NoError(t, err)

			outcome, facts, err := copy.JoinSlice(t.Context(), role, 2, "orders", joinBase, "orders")
			require.NoError(t, err)
			kept, err := os.ReadFile(filepath.Join(copy.Dir(), scenario.localPath))
			require.NoError(t, err)
			assert.Equal(t, local, string(kept))
			kept, err = os.ReadFile(filepath.Join(copy.Dir(), neighbor))
			require.NoError(t, err)
			assert.Equal(t, local, string(kept))
			if !blocked {
				assert.Equal(t, Joined, outcome)
				assert.Equal(t, nextBranch, facts.Branch)
				assert.Equal(t, next, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
				return
			}
			assert.Equal(t, Refused, outcome)
			assert.Equal(t, []string{scenario.localPath}, facts.ConflictPaths)
			assert.NotContains(t, facts.Uncommitted, scenario.localPath)
			assert.Equal(t, oldBranch, runGit(t, copy.Dir(), "branch", "--show-current"))
			assert.Equal(t, base, runGit(t, repo, "rev-parse", oldBranch))
			afterIndex, err := os.ReadFile(index)
			require.NoError(t, err)
			assert.Equal(t, beforeIndex, afterIndex)
			if scenario.leftovers {
				assert.Equal(t, []string{leftover}, facts.Uncommitted)
				assert.False(t, facts.UncommittedBlocksSliceJoin(2))
				backup := filepath.Join(t.TempDir(), "labels")
				require.NoError(t, os.Rename(filepath.Join(copy.Dir(), scenario.localPath), backup))
				outcome, _, err := copy.JoinSlice(t.Context(), role, 2, "orders", joinBase, "orders")
				require.NoError(t, err)
				assert.Equal(t, Joined, outcome)
				assert.Equal(t, "ordinary leftover", runGit(t, repo, "show", oldBranch+":"+leftover))
				kept, err := os.ReadFile(backup)
				require.NoError(t, err)
				assert.Equal(t, local, string(kept))
			}
		})
	}
}

// TestJoinSliceClassifiesSwitchRefusal covers a late ignored file and a
// checkout failure with no actionable file. Only the first supplies a path
// the owner can use to recover.
func TestJoinSliceClassifiesSwitchRefusal(t *testing.T) {
	const name = "scratch/private-label"
	const local = "keep local data\n"
	for _, scenario := range []struct {
		name string
		late bool
	}{
		{name: "late ignored file", late: true},
		{name: "unclassified refusal"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{".gitignore": "/" + name + "\n"})
			head := runGit(t, repo, "rev-parse", "HEAD")
			role := BuilderSlotRole(1)
			earlier, assigned := SliceBranch(1, "orders"), SliceBranch(2, "orders")
			copy, err := MakeCopy(t.Context(), repo, role, earlier, head)
			require.NoError(t, err)
			writeFiles(t, repo, map[string]string{name: "assigned data\n"})
			runGit(t, repo, "add", "-f", "--", name)
			runGit(t, repo, "commit", "-m", "Track assignment data")
			destination := runGit(t, repo, "rev-parse", "HEAD")
			index := filepath.Join(copy.gitDir, "index")
			before, err := os.ReadFile(index)
			require.NoError(t, err)

			realGit, err := exec.LookPath("git")
			require.NoError(t, err)
			bin := t.TempDir()
			const script = `#!/bin/sh
for arg do
    if [ "$arg" = switch ]; then
        if [ "$HIGHBAY_JOIN_CREATE" = yes ]; then
            printf '%s' "$HIGHBAY_JOIN_LOCAL" > "$HIGHBAY_JOIN_PATH" || exit 2
        else
            printf '%s\n' "checkout diagnostic: $HIGHBAY_JOIN_PATH" >&2
            exit 1
        fi
        break
    fi
done
exec "$HIGHBAY_JOIN_GIT" "$@"
`
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
			path := filepath.Join(copy.Dir(), name)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
			t.Setenv("HIGHBAY_JOIN_PATH", path)
			t.Setenv("HIGHBAY_JOIN_LOCAL", local)
			t.Setenv("HIGHBAY_JOIN_GIT", realGit)
			if scenario.late {
				t.Setenv("HIGHBAY_JOIN_CREATE", "yes")
			} else {
				t.Setenv("HIGHBAY_JOIN_CREATE", "no")
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			outcome, facts, err := copy.JoinSlice(t.Context(), role, 2, "orders", destination, "orders")
			if scenario.late {
				require.NoError(t, err)
				assert.Equal(t, Refused, outcome)
				assert.Equal(t, []string{name}, facts.ConflictPaths)
				kept, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, local, string(kept))
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "Git could not switch")
				assert.NotContains(t, err.Error(), name)
				assert.Equal(t, 1, exitCode(err))
				assert.Zero(t, outcome)
				assert.Empty(t, facts.ConflictPaths)
			}
			assert.Equal(t, head, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
			assert.Equal(t, earlier, runGit(t, copy.Dir(), "branch", "--show-current"))
			assert.Empty(t, runGit(t, repo, "branch", "--list", assigned))
			after, err := os.ReadFile(index)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}

// TestAssignmentLeavesPopulatedSubmoduleUntouched proves an assignment
// changes the parent branch alone, then waits for the owner to reconcile
// the nested checkout. Moving a gitlink in the index cannot hide a mismatch
// or prevent delivery once the actual nested commit matches the branch.
func TestAssignmentLeavesPopulatedSubmoduleUntouched(t *testing.T) {
	t.Parallel()

	const local = "local"
	const parentFile = "parent.txt"
	const original = "keep this ignored data\n"
	module, _ := newProject(t, map[string]string{".gitignore": "/" + local + "\n"})
	moduleBefore := runGit(t, module, "rev-parse", "HEAD")
	repo, _ := newProject(t, map[string]string{parentFile: "old\n"})
	runGit(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "--quiet", "--", module, "module")
	runGit(t, repo, "commit", "-m", "Register the module")
	head := runGit(t, repo, "rev-parse", "HEAD")
	role := BuilderSlotRole(1)
	copy, err := MakeCopy(t.Context(), repo, role, SliceBranch(1, "orders"), head)
	require.NoError(t, err)
	runGit(t, copy.Dir(), "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--", "module")
	nested := filepath.Join(copy.Dir(), "module")
	require.Equal(t, moduleBefore, runGit(t, nested, "rev-parse", "HEAD"))

	writeFiles(t, module, map[string]string{local: "assigned data\n"})
	runGit(t, module, "add", "-f", "--", local)
	runGit(t, module, "commit", "-m", "Track the assignment file")
	moduleAfter := runGit(t, module, "rev-parse", "HEAD")
	runGit(t, nested, "fetch", "--no-tags", "origin")
	runGit(t, repo, "update-index", "--cacheinfo", "160000,"+moduleAfter+",module")
	writeFiles(t, repo, map[string]string{parentFile: "new\n"})
	runGit(t, repo, "add", "--", parentFile)
	runGit(t, repo, "commit", "-m", "Assign the new module revision")
	destination := runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "config", "submodule.recurse", "true")
	runGit(t, repo, "config", "diff.ignoreSubmodules", "all")
	writeFiles(t, nested, map[string]string{local: original})
	indexPath := runGit(t, nested, "rev-parse", "--path-format=absolute", "--git-path", "index")
	indexBefore, err := os.ReadFile(indexPath)
	require.NoError(t, err)

	outcome, facts, err := copy.JoinSlice(t.Context(), role, 2, "orders", destination, "orders")
	require.NoError(t, err)
	assert.Equal(t, Refused, outcome)
	assert.Contains(t, facts.Step, "check out the submodule commits recorded by the parent branch")
	assert.Empty(t, facts.ConflictPaths)
	assert.Equal(t, destination, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assert.Equal(t, SliceBranch(2, "orders"), runGit(t, copy.Dir(), "branch", "--show-current"))
	assert.Equal(t, moduleAfter, runGit(t, copy.Dir(), "rev-parse", ":module"))
	assert.Equal(t, moduleBefore, runGit(t, nested, "rev-parse", "HEAD"))
	indexAfter, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	assert.Equal(t, indexBefore, indexAfter)
	got, err := os.ReadFile(filepath.Join(copy.Dir(), parentFile))
	require.NoError(t, err)
	assert.Equal(t, "new\n", string(got))
	saved, err := os.ReadFile(filepath.Join(nested, local))
	require.NoError(t, err)
	assert.Equal(t, original, string(saved))
	assert.Equal(t, "true", runGit(t, copy.Dir(), "config", "submodule.recurse"))

	runGit(t, copy.Dir(), "update-index", "--cacheinfo", "160000,"+moduleBefore+",module")
	outcome, retryFacts, err := copy.JoinSlice(t.Context(), role, 2, "orders", destination, "orders")
	require.NoError(t, err)
	assert.Equal(t, Refused, outcome)
	assert.Equal(t, facts.Step, retryFacts.Step)
	assert.Equal(t, moduleBefore, runGit(t, copy.Dir(), "rev-parse", ":module"))

	backup := filepath.Join(t.TempDir(), "preserved")
	require.NoError(t, os.Rename(filepath.Join(nested, local), backup))
	runGit(t, nested, "switch", "--quiet", "--no-overwrite-ignore", "--detach", moduleAfter)
	outcome, _, err = copy.JoinSlice(t.Context(), role, 2, "orders", destination, "orders")
	require.NoError(t, err)
	assert.Equal(t, AlreadyJoined, outcome)
	assert.Equal(t, moduleBefore, runGit(t, copy.Dir(), "rev-parse", ":module"))
	saved, err = os.ReadFile(backup)
	require.NoError(t, err)
	assert.Equal(t, original, string(saved))
}

// TestUnconfirmedSliceFilesWithholdsIncomingFilesOutsideEval proves the
// owner cannot open a file whose index entry could come from a stopped
// switch. It keeps earlier tracked files and independent staged work visible.
func TestUnconfirmedSliceFilesWithholdsIncomingFilesOutsideEval(t *testing.T) {
	t.Parallel()

	const earlier = "service/earlier"
	const installed = "service/installed"
	const ordinary = "service/ordinary"
	const ignored = "scratch/private"
	const incoming = "assigned\n"
	const local = "local\n"
	repo, _ := newProject(t, map[string]string{
		".gitignore": "/" + ignored + "\n",
		earlier:      "earlier\n",
	})
	head := runGit(t, repo, "rev-parse", "HEAD")
	role := BuilderSlotRole(1)
	copy, err := MakeCopy(t.Context(), repo, role, SliceBranch(1, "orders"), head)
	require.NoError(t, err)
	writeFiles(t, repo, map[string]string{
		earlier: incoming, installed: incoming, ordinary: incoming, ignored: incoming,
	})
	runGit(t, repo, "add", "-f", "--", earlier, installed, ordinary, ignored)
	runGit(t, repo, "commit", "-m", "Record assigned files")
	destination := runGit(t, repo, "rev-parse", "HEAD")
	writeFiles(t, copy.Dir(), map[string]string{
		earlier: incoming, installed: incoming, ordinary: local, ignored: local,
	})
	runGit(t, copy.Dir(), "add", "-f", "--", earlier, installed, ordinary, ignored)

	paths, err := copy.UnconfirmedSliceFiles(t.Context(), head, SliceBranch(2, "orders"), destination)
	require.NoError(t, err)
	assert.Equal(t, []string{ignored, installed}, paths)
}

// TestIncompleteSliceSwitchPreservesIgnoredAndWorkingFiles proves that the
// earlier checkout remains unchanged when an ignored file blocks the switch
// and when one incoming file matches the destination alongside earlier edits.
func TestIncompleteSliceSwitchPreservesIgnoredAndWorkingFiles(t *testing.T) {
	t.Parallel()

	const labels = "eval/gen/orders/labels"
	const service = "services/orders/orders.go"
	const note = "builder-notes.txt"
	const earlierNotes = "earlier Builder work\n"
	const local = "keep local labels\n"
	const updated = "package orders // unpacked\n"
	repo, _ := newProject(t, map[string]string{
		".gitignore": "/" + labels + "\n",
		service:      "package orders\n",
	})
	head := runGit(t, repo, "rev-parse", "HEAD")
	role := BuilderSlotRole(1)
	copy, err := MakeCopy(t.Context(), repo, role, SliceBranch(1, "orders"), head)
	require.NoError(t, err)
	writeFiles(t, repo, map[string]string{service: updated, labels: "incoming labels\n"})
	runGit(t, repo, "add", "-f", "--", service, labels)
	runGit(t, repo, "commit", "-m", "Prepare next Builder base")
	destination := runGit(t, repo, "rev-parse", "HEAD")
	writeFiles(t, copy.Dir(), map[string]string{service: updated, labels: local, note: earlierNotes})
	index := filepath.Join(copy.gitDir, "index")
	beforeIndex, err := os.ReadFile(index)
	require.NoError(t, err)

	outcome, facts, err := copy.JoinSlice(t.Context(), role, 2, "orders", destination, "orders")
	require.NoError(t, err)
	assert.Equal(t, Refused, outcome)
	assert.Equal(t, []string{labels}, facts.ConflictPaths)
	assert.False(t, facts.IncompleteSwitch, "the ignored collision is located without probing its contents")
	assert.Equal(t, head, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
	afterIndex, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, beforeIndex, afterIndex)
	kept, err := os.ReadFile(filepath.Join(copy.Dir(), labels))
	require.NoError(t, err)
	assert.Equal(t, local, string(kept))

	backup := filepath.Join(t.TempDir(), "labels")
	require.NoError(t, os.Rename(filepath.Join(copy.Dir(), labels), backup))
	outcome, facts, err = copy.JoinSlice(t.Context(), role, 2, "orders", destination, "orders")
	require.NoError(t, err)
	assert.Equal(t, Refused, outcome)
	assert.True(t, facts.IncompleteSwitch)
	assert.Empty(t, facts.ConflictPaths)
	assert.Equal(t, head, runGit(t, repo, "rev-parse", SliceBranch(1, "orders")))
	assert.Equal(t, SliceBranch(1, "orders"), runGit(t, copy.Dir(), "branch", "--show-current"))
	assert.Empty(t, runGit(t, repo, "branch", "--list", SliceBranch(2, "orders")))
	afterIndex, err = os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, beforeIndex, afterIndex)
	kept, err = os.ReadFile(filepath.Join(copy.Dir(), service))
	require.NoError(t, err)
	assert.Equal(t, updated, string(kept))
	kept, err = os.ReadFile(filepath.Join(copy.Dir(), note))
	require.NoError(t, err)
	assert.Equal(t, earlierNotes, string(kept))
}
