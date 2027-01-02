// This file checks how highbay reset moves the Architect's draft folder aside
// and what it refuses to move.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDraftMoveKeepsTheDraftUnderTheFirstFreeName checks that the draft gets
// a name nothing else uses, so drafts kept by earlier resets stay too.
func TestDraftMoveKeepsTheDraftUnderTheFirstFreeName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  DraftMove
	}{
		{name: "no draft folder", files: map[string]string{".highbay-draft-old/notes.txt": "kept"}},
		{name: "a draft", files: map[string]string{".highbay-draft/.gitignore": "# highbay draft 1\n*\n"},
			want: DraftMove{From: ".highbay-draft", To: ".highbay-draft-old"}},
		{name: "a draft after two other resets", files: map[string]string{
			".highbay-draft/.gitignore":    "# highbay draft 4\n*\n",
			".highbay-draft-old/notes.txt": "kept",
			".highbay-draft-old-2":         "a file",
		}, want: DraftMove{From: ".highbay-draft", To: ".highbay-draft-old-3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			writeWorkspaceFiles(t, project, tc.files)
			move, err := InspectDraftMove(project)
			require.NoError(t, err)
			assert.Equal(t, tc.want, move)
			require.NoError(t, move.Apply(project))
			for name, want := range tc.files {
				if filepath.Dir(name) == move.From {
					assert.NoFileExists(t, filepath.Join(project, name))
					name = filepath.Join(move.To, filepath.Base(name))
				}
				got, err := os.ReadFile(filepath.Join(project, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(got))
			}
		})
	}
}

// TestDraftMoveNeverReplacesSavedFiles saves something at the new name after
// the move was chosen. An ordinary rename would put one file in place of
// another.
func TestDraftMoveNeverReplacesSavedFiles(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"a folder at the new name": {".highbay-draft/.gitignore": "# highbay draft 1\n*\n", ".highbay-draft-old/notes.txt": "kept"},
		"a file at both names":     {".highbay-draft": "first", ".highbay-draft-old": "second"},
	} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			writeWorkspaceFiles(t, project, files)
			move := DraftMove{From: ".highbay-draft", To: ".highbay-draft-old"}
			require.ErrorContains(t, move.Apply(project), "move the Architect's draft folder")
			for path, want := range files {
				got, err := os.ReadFile(filepath.Join(project, path))
				require.NoError(t, err)
				assert.Equal(t, want, string(got))
			}
		})
	}
}

// TestDraftMoveRefusesWhatHighbayDidNotMake checks each thing a person can
// have at the draft's path. Every refusal names the path and the next step.
func TestDraftMoveRefusesWhatHighbayDidNotMake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// make puts something at the draft's path.
		make func(t *testing.T, path string)
	}{
		{name: "a file", make: func(t *testing.T, path string) {
			require.NoError(t, os.WriteFile(path, []byte("notes"), 0o600))
		}},
		{name: "a link to a draft", make: func(t *testing.T, path string) {
			elsewhere := t.TempDir()
			writeWorkspaceFiles(t, elsewhere, map[string]string{".gitignore": "# highbay draft 1\n*\n"})
			require.NoError(t, os.Symlink(elsewhere, path))
		}},
		{name: "a folder without a marker", make: func(t *testing.T, path string) {
			writeWorkspaceFiles(t, path, map[string]string{"notes.txt": "kept"})
		}},
		{name: "a folder with another .gitignore", make: func(t *testing.T, path string) {
			writeWorkspaceFiles(t, path, map[string]string{".gitignore": "*.log\n"})
		}},
		{name: "a folder whose .gitignore is a folder", make: func(t *testing.T, path string) {
			writeWorkspaceFiles(t, path, map[string]string{".gitignore/notes.txt": "kept"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			path := filepath.Join(project, ".highbay-draft")
			tc.make(t, path)
			_, err := InspectDraftMove(project)
			require.EqualError(t, err, "reset can't confirm that Highbay made "+path+", so nothing was removed. "+
				"Move it out of the project folder, then run highbay reset again")
		})
	}
}
