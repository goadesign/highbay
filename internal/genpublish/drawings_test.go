// These tests cover the drawings a Build may refresh without regenerating code.
package genpublish

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/gomod"
)

// committedFiles stands in for the starting commit's module source.
type committedFiles fstest.MapFS

// ReadDir lists the committed children of one directory.
func (c committedFiles) ReadDir(name string) ([]gomod.Entry, error) {
	children, err := fstest.MapFS(c).ReadDir(name)
	entries := make([]gomod.Entry, 0, len(children))
	for _, child := range children {
		entries = append(entries, gomod.Entry{Name: child.Name(), Type: child.Type()})
	}
	return entries, err
}

// OpenFile opens one committed file.
func (c committedFiles) OpenFile(name string) (io.ReadCloser, error) {
	return fstest.MapFS(c).Open(name)
}

// TestPublishDrawings replaces only drawings that the starting commit and the
// staged copy both show Highbay generated. Each case changes one of them.
func TestPublishDrawings(t *testing.T) {
	const (
		view      = "diagram/design.json"
		export    = "gen/structurizr/model.json"
		oldExport = `{"name":"Old"}`
		newExport = `{"name":"New"}`
		newView   = "{\n  \"generated_by\": \"highbay\",\n\"name\":\"New\"}"
	)
	digest := func(data string) string {
		sum := sha256.Sum256([]byte(data))
		return hex.EncodeToString(sum[:])
	}
	remove := func(t *testing.T, dir, name string) {
		require.NoError(t, os.RemoveAll(filepath.Join(dir, name)))
	}
	// link replaces a staged path with a link to an identical outside copy.
	link := func(t *testing.T, dir, outside, name string) {
		target := filepath.Join(outside, "moved")
		require.NoError(t, os.Rename(filepath.Join(dir, name), target))
		require.NoError(t, os.Symlink(target, filepath.Join(dir, name)))
	}
	for _, tc := range []struct {
		name string
		// stage changes the staged copy or an outside folder before publication.
		stage func(t *testing.T, dir, outside string)
		// commit changes the starting commit.
		commit func(committed committedFiles)
		// view and export report which drawings must be replaced.
		view, export bool
	}{
		{name: "both generated", view: true, export: true},
		{name: "both share their file with another name", view: true, export: true, stage: func(t *testing.T, dir, outside string) {
			require.NoError(t, os.Link(filepath.Join(dir, view), filepath.Join(outside, "view")))
			require.NoError(t, os.Link(filepath.Join(dir, export), filepath.Join(outside, "export")))
		}},
		{name: "view without a marker", export: true, stage: func(t *testing.T, dir, _ string) {
			layout(t, dir, map[string]string{view: `{"name":"Mine","generated_by":"highbay"}`})
		}},
		{name: "no view", export: true, stage: func(t *testing.T, dir, _ string) { remove(t, dir, "diagram") }},
		{name: "view is a link", export: true, stage: func(t *testing.T, dir, outside string) { link(t, dir, outside, view) }},
		{name: "view folder is a link", export: true, stage: func(t *testing.T, dir, outside string) { link(t, dir, outside, "diagram") }},
		{name: "view is a directory", export: true, stage: func(t *testing.T, dir, _ string) {
			remove(t, dir, view)
			layout(t, dir, map[string]string{view + "/notes": "mine"})
		}},
		{name: "no export", view: true, stage: func(t *testing.T, dir, _ string) { remove(t, dir, "gen/structurizr") }},
		{name: "edited export", view: true, stage: func(t *testing.T, dir, _ string) {
			layout(t, dir, map[string]string{export: `{"name":"Mine"}`})
		}},
		{name: "export is a link", view: true, stage: func(t *testing.T, dir, outside string) { link(t, dir, outside, export) }},
		{name: "export folder is a link", view: true, stage: func(t *testing.T, dir, outside string) { link(t, dir, outside, "gen/structurizr") }},
		{name: "export is a named pipe", view: true, stage: func(t *testing.T, dir, _ string) {
			remove(t, dir, export)
			require.NoError(t, unix.Mkfifo(filepath.Join(dir, export), 0o600))
		}},
		{name: "no staged record", view: true, stage: func(t *testing.T, dir, _ string) { remove(t, dir, OutputsPath) }},
		{name: "no generated folder", view: true, stage: func(t *testing.T, dir, _ string) { remove(t, dir, "gen") }},
		{name: "staged record omits the export", view: true, stage: func(t *testing.T, dir, _ string) {
			record, err := encodeOutputs(map[string]string{"gen/orders/service.go": digest("package orders\n")})
			require.NoError(t, err)
			layout(t, dir, map[string]string{OutputsPath: string(record)})
		}},
		{name: "only the staged record claims the export", view: true, commit: func(committed committedFiles) {
			delete(committed, OutputsPath)
		}},
		{name: "export was edited in the starting commit", view: true, commit: func(committed committedFiles) {
			committed[export] = &fstest.MapFile{Data: []byte(`{"name":"Mine"}`)}
		}},
		{name: "export belongs to another module", view: true, commit: func(committed committedFiles) {
			committed["gen/structurizr/go.mod"] = &fstest.MapFile{Data: []byte("module example.com/model\n")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, root, outputs := stagedDrawings(t, oldExport, tc.commit)
			outside := t.TempDir()
			if tc.stage != nil {
				tc.stage(t, dir, outside)
			}
			want, wantOutside := files(t, dir, "."), files(t, outside, ".")
			if tc.view {
				want[view] = newView
			}
			if tc.export {
				want[export] = newExport
				want[OutputsPath] = strings.Replace(want[OutputsPath], digest(oldExport), digest(newExport), 1)
			}
			exports := 0
			require.NoError(t, outputs.PublishDrawings(root, []byte(newExport), func() ([]byte, error) {
				exports++
				return []byte(newExport), nil
			}))
			assert.Equal(t, want, files(t, dir, "."))
			assert.Equal(t, wantOutside, files(t, outside, "."))
			assert.Equal(t, tc.export, exports == 1, "export runs once, only for a generated file")
		})
	}

	t.Run("current export", func(t *testing.T) {
		dir, root, outputs := stagedDrawings(t, oldExport, nil)
		before, err := root.Stat(export)
		require.NoError(t, err)
		record, err := root.Stat(OutputsPath)
		require.NoError(t, err)
		require.NoError(t, outputs.PublishDrawings(root, []byte(newExport), func() ([]byte, error) { return []byte(oldExport), nil }))
		after, err := root.Stat(export)
		require.NoError(t, err)
		recordAfter, err := root.Stat(OutputsPath)
		require.NoError(t, err)
		assert.True(t, os.SameFile(before, after) && os.SameFile(record, recordAfter), "neither file is rewritten")
		assert.Equal(t, newView, files(t, dir, ".")[view])
	})
}

// TestPublishDrawingsRefusesBeforeWriting keeps both drawings when an input
// cannot be trusted, even if the other drawing could be replaced.
func TestPublishDrawingsRefusesBeforeWriting(t *testing.T) {
	failed := errors.New("export failed")
	for _, tc := range []struct {
		name, native, want string
		exportErr          error
		stage              func(t *testing.T, dir, outside string)
	}{
		{name: "invalid view", native: "[]", want: "non-empty Model design object"},
		{name: "failed export", native: `{"name":"New"}`, want: "export failed", exportErr: failed},
		{name: "malformed record", native: `{"name":"New"}`, want: "not a Highbay output record", stage: func(t *testing.T, dir, _ string) {
			layout(t, dir, map[string]string{OutputsPath: "{"})
		}},
		{name: "record is a link", native: `{"name":"New"}`, want: OutputsPath, stage: func(t *testing.T, dir, outside string) {
			require.NoError(t, os.Rename(filepath.Join(dir, OutputsPath), filepath.Join(outside, "record")))
			require.NoError(t, os.Symlink(filepath.Join(outside, "record"), filepath.Join(dir, OutputsPath)))
		}},
		{name: "generated folder is a link", native: `{"name":"New"}`, want: OutputsPath, stage: func(t *testing.T, dir, outside string) {
			require.NoError(t, os.Rename(filepath.Join(dir, "gen"), filepath.Join(outside, "gen")))
			require.NoError(t, os.Symlink(filepath.Join(outside, "gen"), filepath.Join(dir, "gen")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, root, outputs := stagedDrawings(t, `{"name":"Old"}`, nil)
			outside := t.TempDir()
			if tc.stage != nil {
				tc.stage(t, dir, outside)
			}
			before, beforeOutside := files(t, dir, "."), files(t, outside, ".")
			err := outputs.PublishDrawings(root, []byte(tc.native), func() ([]byte, error) {
				return []byte(`{"name":"New"}`), tc.exportErr
			})
			require.ErrorContains(t, err, tc.want)
			if tc.exportErr != nil {
				assert.ErrorIs(t, err, tc.exportErr)
			}
			assert.Equal(t, before, files(t, dir, "."))
			assert.Equal(t, beforeOutside, files(t, outside, "."))
		})
	}
}

// stagedDrawings publishes a module with both drawings, a service and project
// files. It returns that staged copy with the outputs of the starting commit,
// which commit may change first.
func stagedDrawings(
	t *testing.T, export string, commit func(committedFiles),
) (string, *os.Root, Outputs) {
	t.Helper()
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{"gen/orders/notes": "mine", "diagram/layout.json": "mine"})
	_, err := Publish(t.Context(), root, map[string][]byte{
		"diagram/design.json":        []byte(`{"name":"Old"}`),
		"gen/structurizr/model.json": []byte(export),
		"gen/orders/service.go":      []byte("package orders\n"),
		quickstartGuide:              []byte("guide"),
	})
	require.NoError(t, err)
	committed := committedFiles{}
	for name, content := range files(t, dir, ".") {
		committed[name] = &fstest.MapFile{Data: []byte(content)}
	}
	if commit != nil {
		commit(committed)
	}
	outputs, err := ReadOutputs(committed)
	require.NoError(t, err)
	return dir, root, outputs
}
