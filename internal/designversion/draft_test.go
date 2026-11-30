// This file tests reading the guide's draft as a refresh evaluates it.
package designversion

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval"
)

// draftGoMod is the go.mod of every draft these tests read.
const draftGoMod = "module example.com/shop\n\ngo 1.27.3\n"

// TestReadDraftReadsGoModGoSumAndTheDesignWalkInGofmtForm reads a draft whose
// folders the design walk skips, and whose test file it leaves out, each
// holding text Go cannot parse, and checks that the snapshot holds exactly
// go.mod, go.sum and the other design files, in gofmt form.
func TestReadDraftReadsGoModGoSumAndTheDesignWalkInGofmtForm(t *testing.T) {
	const goSum = "goa.design/goa/v3 v3.35.0 h1:checksum=\n"
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":                draftGoMod,
		"go.sum":                goSum,
		"main.go":               "package main\n",
		"design/design.go":      "package design\nvar   A=1\n",
		"design/sub/types.go":   "package sub\n\nvar B = 2\n",
		"design/design_test.go": "not Go",
		"design/.hidden/h.go":   "not Go",
		"design/vendor/v.go":    "not Go",
		"design/testdata/t.go":  "not Go",
		"design/nested/go.mod":  "module example.com/nested\n",
		"design/nested/n.go":    "not Go",
	})

	got, err := readDraft(t, dir)

	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"go.mod":              draftGoMod,
		"go.sum":              goSum,
		"design/design.go":    "package design\n\nvar A = 1\n",
		"design/sub/types.go": "package sub\n\nvar B = 2\n",
	}, got)
}

// TestReadDraftRefusesWhatItCannotHoldAndReadsTheRest reads drafts holding a
// link, a go.sum that is not UTF-8, a design file Go cannot parse, or an
// import of a package of the project the snapshot does not hold, and checks
// that each refusal names the file, and the line where Go reads one. It also
// reads a draft importing a design subpackage, and one whose go.mod only the
// evaluator refuses, and checks the snapshot.
func TestReadDraftRefusesWhatItCannotHoldAndReadsTheRest(t *testing.T) {
	const (
		notHeld   = ", which the draft does not hold"
		importsX  = "package design\n\nimport \"example.com/shop/internal/x\"\n"
		blockForm = "module (\n\texample.com/shop\n)\n\ngo 1.27.3\n"
	)
	cases := []struct {
		name string
		// files are written over a draft that holds go.mod only.
		files map[string]string
		// links maps the path of a link to its target.
		links map[string]string
		// wantErr is a text of the refusal, where <draft> stands for the
		// draft's folder, and wantIs an error the refusal wraps. With
		// neither, the draft is read, and the snapshot holds its go.mod,
		// go.sum and files under design/.
		wantErr string
		wantIs  error
	}{
		{
			name:    "link at a design file",
			files:   map[string]string{"design/a.go": "package design\n"},
			links:   map[string]string{"design/link.go": "a.go"},
			wantErr: "<draft>/design/link.go is a symbolic link",
		},
		{
			name:    "linked design folder",
			files:   map[string]string{"real/a.go": "package design\n"},
			links:   map[string]string{"design": "real"},
			wantErr: "<draft>/design is a symbolic link",
		},
		{
			name:   "linked go.mod",
			files:  map[string]string{"real.mod": draftGoMod, "design/a.go": "package design\n"},
			links:  map[string]string{"go.mod": "real.mod"},
			wantIs: designeval.ErrNotRegularFile,
		},
		{
			name:    "go.sum not valid UTF-8",
			files:   map[string]string{"go.sum": "\xff\n", "design/a.go": "package design\n"},
			wantErr: "design snapshot file go.sum is not valid UTF-8",
		},
		{
			name: "design file Go cannot parse",
			files: map[string]string{
				"design/types.go": "package design\n\n<<<<<<< draft\nvar A = 10\n=======\nvar A = 11\n>>>>>>> project folder\n",
			},
			wantErr: "<draft>/design/types.go:3:1: expected declaration, found '<<'",
		},
		{
			name:    "import of the project outside design",
			files:   map[string]string{"design/api.go": importsX, "internal/x/x.go": "package x\n"},
			wantErr: "<draft>/design/api.go:3:8: imports example.com/shop/internal/x" + notHeld,
		},
		{
			name: "import of a folder whose name starts with design",
			files: map[string]string{
				"design/api.go":  "package design\n\nimport \"example.com/shop/designs/x\"\n",
				"designs/x/x.go": "package x\n",
			},
			wantErr: "<draft>/design/api.go:3:8: imports example.com/shop/designs/x" + notHeld,
		},
		{
			name: "import of a design folder the walk skips",
			files: map[string]string{
				"design/api.go":          "package design\n\nimport \"example.com/shop/design/testdata/x\"\n",
				"design/testdata/x/x.go": "package x\n",
			},
			wantErr: "<draft>/design/api.go:3:8: imports example.com/shop/design/testdata/x" + notHeld,
		},
		{
			name:    "module statement in block form",
			files:   map[string]string{"go.mod": blockForm, "design/api.go": importsX},
			wantErr: "<draft>/design/api.go:3:8: imports example.com/shop/internal/x" + notHeld,
		},
		{
			name: "import of a design subpackage",
			files: map[string]string{
				"design/api.go":     "package design\n\nimport \"example.com/shop/design/sub\"\n",
				"design/sub/sub.go": "package sub\n",
			},
		},
		{
			name: "go.mod only the evaluator refuses",
			files: map[string]string{
				"go.mod":      "module example.com/shop\n\nnot a directive\n",
				"design/a.go": "package design\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"go.mod": draftGoMod}
			maps.Copy(files, tc.files)
			for rel := range tc.links {
				delete(files, rel)
			}
			writeFiles(t, dir, files)
			for rel, target := range tc.links {
				require.NoError(t, os.Symlink(target, filepath.Join(dir, filepath.FromSlash(rel))))
			}

			got, err := readDraft(t, dir)

			switch {
			case tc.wantIs != nil:
				assert.ErrorIs(t, err, tc.wantIs)
				assert.ErrorContains(t, err, "go.mod")
			case tc.wantErr != "":
				assert.ErrorContains(t, err, strings.ReplaceAll(tc.wantErr, "<draft>", dir))
			default:
				require.NoError(t, err)
				want := map[string]string{}
				for rel, text := range files {
					if rel == "go.mod" || rel == "go.sum" || strings.HasPrefix(rel, "design/") {
						want[rel] = text
					}
				}
				assert.Equal(t, want, got, "fixtures in gofmt form are read as written")
			}
		})
	}
}

// readDraft opens dir as the draft's module folder, as a caller does, and
// reads it with ReadDraft.
func readDraft(t *testing.T, dir string) (map[string]string, error) {
	t.Helper()
	cleanDir, root, err := designeval.OpenModuleRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	return ReadDraft(cleanDir, root)
}

// writeFiles writes each text of files at its slash-separated path in dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, text := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(text), 0o600))
	}
}

// TestReadDraftReadsFourLayerSystemPathsAndValidatesHeldImports verifies that
// ReadDraft includes services/<svc>/design/*.go, diagram/**/*.go, and
// docs/design/*.md (with LF normalization), permits intra-module imports of
// held service design and diagram packages, rejects imports of non-design
// service packages, and skips Markdown files in MissingModules.
func TestReadDraftReadsFourLayerSystemPathsAndValidatesHeldImports(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":                             "module example.com/shop\n\ngo 1.27.3\n\nrequire goa.design/goa/v3 v3.36.0\n",
		"design/design.go":                   "package design\n\nimport (\n\t_ \"example.com/shop/diagram/model\"\n\t_ \"example.com/shop/services/intake/design\"\n\t_ \"goa.design/goa/v3/dsl\"\n)\n",
		"services/intake/design/design.go":   "package design\n\nvar Intake = 1\n",
		"services/intake/service.go":         "package intake\n",
		"diagram/model/model.go":             "package model\n\nvar System = 1\n",
		"diagram/layout.json":                "{}",
		"docs/design/index.md":               "# System Overview\r\n\r\nSee @service:intake.\r\n",
		"docs/HOW_IT_WORKS.md":               "# Ignored outside docs/design\n",
		"services/intake/design/vendor/v.go": "not Go",
	})

	got, err := readDraft(t, dir)
	require.NoError(t, err)
	assert.Contains(t, got, "services/intake/design/design.go")
	assert.Contains(t, got, "diagram/model/model.go")
	assert.Equal(t, "# System Overview\n\nSee @service:intake.\n", got["docs/design/index.md"])
	assert.NotContains(t, got, "services/intake/service.go")
	assert.NotContains(t, got, "diagram/layout.json")
	assert.NotContains(t, got, "docs/HOW_IT_WORKS.md")

	saved, err := Requirements(got["go.mod"])
	require.NoError(t, err)
	builder, err := Requirements("module example.com/shop\n\ngo 1.27.3\n")
	require.NoError(t, err)
	missing, findings, err := MissingModules(got, saved, builder)
	require.NoError(t, err)
	require.Len(t, missing, 1)
	assert.Equal(t, "goa.design/goa/v3", missing[0].Path)
	assert.Empty(t, findings)

	// Importing a non-design package under services/<svc>/internal is refused.
	badDir := t.TempDir()
	writeFiles(t, badDir, map[string]string{
		"go.mod":                           draftGoMod,
		"services/intake/internal/x/x.go":  "package x\n",
		"services/intake/design/design.go": "package design\n\nimport _ \"example.com/shop/services/intake/internal/x\"\n",
	})
	_, err = readDraft(t, badDir)
	require.Error(t, err)
	assert.ErrorContains(t, err, "which the draft does not hold")
}
