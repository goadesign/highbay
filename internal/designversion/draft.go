// This file reads the guide's draft, the module folder where the guide writes
// the next revision's design, as a refresh evaluates it.
package designversion

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
)

// maxModuleFileBytes bounds the read of the draft's go.mod and of its go.sum,
// files the guide writes, as Highbay bounds its other reads of a go.mod or
// go.sum an agent can write: the tests check's dependency lists and the
// project's test layout.
const maxModuleFileBytes = 1 << 20

// ReadDraft reads the guide's draft, the module folder opened as root, as a
// refresh evaluates it, and returns it as a design snapshot keyed by
// slash-separated path relative to the folder: go.mod, go.sum when the folder
// has one, and the design files that designeval.ReadDesignFilesFromRoot's
// walk of design/ finds (hidden, vendor, testdata and nested-module folders
// skipped, test files left out), each in gofmt form (Canonical). Nothing else
// in the folder is read. cleanDir is the folder's path; it only names files in
// errors.
//
// It refuses, naming the file: a link at go.mod, go.sum or design/, or
// anywhere the walk goes; a go.mod or go.sum that is not a regular file or
// holds more than 1 MiB; a design/ that is not a folder; a draft with no
// go.mod; a path or file that is not valid UTF-8; or an invalid Go or Markdown
// design file. The evaluator resolves imports using this snapshot, the pinned
// project source and the Go module graph. The draft supplies authored bytes only.
//
// The design texts are in gofmt form, so an evaluation's diagnostics cite
// lines of that form, which differ from the lines of a draft file that is
// not in gofmt form.
func ReadDraft(cleanDir string, root *os.Root) (map[string]string, error) {
	goMod, err := designeval.ReadRegularFile(root, "go.mod", maxModuleFileBytes)
	if err != nil {
		return nil, fmt.Errorf("draft %s: %w", cleanDir, err)
	}
	files := map[string]string{"go.mod": string(goMod)}
	goSum, err := designeval.ReadRegularFile(root, "go.sum", maxModuleFileBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A module without go.sum is the evaluator's to refuse, as it
		// refuses every snapshot without one.
	case err != nil:
		return nil, fmt.Errorf("draft %s: %w", cleanDir, err)
	default:
		files["go.sum"] = string(goSum)
	}
	design, err := designeval.ReadDesignFilesFromRoot(cleanDir, root)
	if err != nil {
		return nil, err
	}
	authoredExtra, _, err := designeval.ReadSystemDesignFromRoot(root)
	if err != nil {
		return nil, fmt.Errorf("draft %s: %w", cleanDir, err)
	}
	if design == nil && len(authoredExtra) > 0 {
		design = make(map[string]string, len(authoredExtra))
	}
	for rel, content := range authoredExtra {
		if strings.HasPrefix(rel, "design/") || hasVendorSegment(rel) {
			continue
		}
		design[rel] = content
	}
	maps.Copy(files, design)
	if err := designeval.ValidateUTF8Snapshot(files); err != nil {
		return nil, fmt.Errorf("draft %s: %w", cleanDir, err)
	}
	// Collect every invalid design file so the guide can correct them together.
	var problems []error
	for _, rel := range slices.Sorted(maps.Keys(design)) {
		name := rel
		if !strings.HasSuffix(rel, ".md") {
			name = filepath.Join(cleanDir, filepath.FromSlash(rel))
		}
		text, err := Canonical(name, design[rel])
		if err != nil {
			problems = append(problems, err)
			continue
		}
		files[rel] = text
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	return files, nil
}

// hasVendorSegment reports whether cleanPath contains a "vendor" path segment.
func hasVendorSegment(cleanPath string) bool {
	return slices.Contains(strings.Split(cleanPath, "/"), "vendor")
}
