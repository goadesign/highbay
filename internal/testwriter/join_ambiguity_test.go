// This file separates ambiguous partial checkouts from writing-path retries.
package testwriter

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJoinRefusesEarlierPartialCheckout preserves an empty incoming file
// alongside unrelated work when the checkout may have stopped during unpack.
func TestJoinRefusesEarlierPartialCheckout(t *testing.T) {
	t.Parallel()
	for _, role := range []Role{BuilderRole, TestsRole} {
		t.Run(role.Folder, func(t *testing.T) {
			const matched = "svc/received.go"
			const empty = "svc/empty.go"
			const remaining = "svc/remaining.go"
			const unrelated = "svc/notes.txt"
			const notes = "earlier local notes\n"
			repo, _ := newProject(t, map[string]string{"svc/original.go": "package svc\n"})
			head := runGit(t, repo, "rev-parse", "HEAD")
			earlier, next := role.Branch(1), role.Branch(2)
			copy, err := MakeCopy(t.Context(), repo, role, earlier, head)
			require.NoError(t, err)
			writeFiles(t, repo, map[string]string{
				matched: "package svc // received\n", empty: "package svc // full\n", remaining: "package svc // remaining\n",
			})
			runGit(t, repo, "add", "--", matched, empty, remaining)
			runGit(t, repo, "commit", "-m", "Prepare next build")
			destination := runGit(t, repo, "rev-parse", "HEAD")
			writeFiles(t, copy.Dir(), map[string]string{empty: "", unrelated: notes})

			index := filepath.Join(copy.gitDir, "index")
			before, err := os.ReadFile(index)
			require.NoError(t, err)
			outcome, facts, err := copy.Join(t.Context(), role, 2, destination, "exports")
			require.NoError(t, err)
			require.Equal(t, Refused, outcome)
			assert.True(t, facts.IncompleteSwitch)
			assert.Equal(t, []string{empty, unrelated}, facts.Uncommitted)
			assert.Equal(t, head, runGit(t, repo, "rev-parse", earlier))
			assert.Equal(t, earlier, runGit(t, copy.Dir(), "branch", "--show-current"))
			assert.Empty(t, runGit(t, repo, "branch", "--list", next))
			assert.NoFileExists(t, filepath.Join(copy.Dir(), remaining))
			retained, err := os.ReadFile(filepath.Join(copy.Dir(), empty))
			require.NoError(t, err)
			assert.Empty(t, retained)
			retained, err = os.ReadFile(filepath.Join(copy.Dir(), unrelated))
			require.NoError(t, err)
			assert.Equal(t, notes, string(retained))
			after, err := os.ReadFile(index)
			require.NoError(t, err)
			assert.True(t, bytes.Equal(before, after), "the actual checkout's index was unchanged")

			// Even with every destination file present, an index containing
			// only part of the new tree still needs an explicit choice.
			require.NoError(t, os.Rename(filepath.Join(copy.Dir(), unrelated), filepath.Join(t.TempDir(), "notes.txt")))
			writeFiles(t, copy.Dir(), map[string]string{
				matched: "package svc // received\n", empty: "package svc // full\n", remaining: "package svc // remaining\n",
			})
			runGit(t, copy.Dir(), "add", "--", matched)
			partialIndex, err := os.ReadFile(index)
			require.NoError(t, err)
			outcome, facts, err = copy.Join(t.Context(), role, 2, destination, "exports")
			require.NoError(t, err)
			assert.Equal(t, Refused, outcome)
			assert.True(t, facts.IncompleteSwitch)
			assert.Equal(t, earlier, runGit(t, copy.Dir(), "branch", "--show-current"))
			after, err = os.ReadFile(index)
			require.NoError(t, err)
			assert.True(t, bytes.Equal(partialIndex, after), "the mixed index was kept")

			runGit(t, copy.Dir(), "add", "--", empty, remaining)
			outcome, _, err = copy.Join(t.Context(), role, 2, destination, "exports")
			require.NoError(t, err)
			assert.Equal(t, Joined, outcome)
			assert.Equal(t, head, runGit(t, repo, "rev-parse", earlier))
			assert.Equal(t, destination, runGit(t, copy.Dir(), "rev-parse", "HEAD"))
		})
	}
}
