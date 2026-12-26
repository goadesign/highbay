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
	"github.com/goadesign/highbay/internal/repoclass"
)

// maxModuleFileBytes bounds the read of the draft's go.mod and of its go.sum,
// files the guide writes, as Highbay bounds its other reads of a go.mod or
// go.sum an agent can write: the tests check's dependency lists and the
// project's test layout.
const maxModuleFileBytes = 1 << 20

// ReadDraft captures the module manifests, the selected design entry, the
// service designs, the system diagram, and the design documents. The caller
// selects designDir from the source it already authorized. File paths are
// relative to root. cleanDir names the folder in errors.
//
// It reports selected links, missing or invalid manifests, and invalid Go
// or Markdown. The evaluator resolves imports from the draft's authored
// files and the pinned project source.
//
// The design texts are in gofmt form, so an evaluation's diagnostics cite
// lines of that form, which differ from the lines of a draft file that is
// not in gofmt form.
func ReadDraft(cleanDir string, root *os.Root, designDir string) (map[string]string, error) {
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
	design, err := designeval.ReadDesignFilesFromRoot(cleanDir, root, designDir)
	if err != nil {
		return nil, err
	}
	authoredExtra, _, err := designeval.ReadSystemDesignFromRoot(root, "design")
	if err != nil {
		return nil, fmt.Errorf("draft %s: %w", cleanDir, err)
	}
	if design == nil && len(authoredExtra) > 0 {
		design = make(map[string]string, len(authoredExtra))
	}
	for rel, content := range authoredExtra {
		if (designDir == repoclass.StandardDesignDir && strings.HasPrefix(rel, "design/")) ||
			hasVendorSegment(rel) {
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
