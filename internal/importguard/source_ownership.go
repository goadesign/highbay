// This file compares ownership rules against one immutable committed module.
package importguard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
)

type (
	// ServiceSourceLayout identifies the authored entry and the package
	// ownership rules evaluated for one design.
	ServiceSourceLayout struct {
		// EntryDir is the module-relative Goa design entry directory.
		EntryDir string
		// Inventory names the service placements and their package boundaries.
		Inventory Inventory
	}

	// CheckedServiceDesignImports supplies the authored files already checked
	// against the proposed rules. Pending includes only unchanged committed
	// occurrences that need comparison with the original rules.
	CheckedServiceDesignImports struct {
		// Includes reports whether a source path belongs to the editable design.
		Includes func(string) bool
		// Draft supplies the exact already-read bytes for pending files.
		Draft map[string]string
		// Pending groups proposed findings from those files by path.
		Pending map[string][]SourceFinding
	}

	// sourceScanScope records whether an ownership rule set reads a directory.
	sourceScanScope uint8

	// sourceScanRoot specifies whether a selected source tree includes subpackages.
	sourceScanRoot struct {
		// name is the module-relative root of this walk.
		name string
		// recursive includes Go files in ordinary subpackages.
		recursive bool
	}
)

const (
	// sourceInOriginal marks a directory or file visited by the original rules.
	sourceInOriginal sourceScanScope = 1 << iota
	// sourceInProposal marks a directory or file visited by the proposed rules.
	sourceInProposal
)

// ScanServiceSourceChanges returns the additional source findings the proposed
// boundaries produce. Both rule sets see the same bytes, and a file selected
// by both is read only once. A layout with no services has no boundaries. An
// implementation or command that does not exist at this commit has no source
// to inherit. A read or inspection failure returns no findings for approval.
func ScanServiceSourceChanges(
	ctx context.Context, dir string, original, proposed ServiceSourceLayout,
	proposedGoMod string, design *CheckedServiceDesignImports,
) (_ []SourceFinding, retErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open committed module: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	var originalModules, proposedModules moduleImports
	roots := make(map[sourceScanRoot]sourceScanScope)
	for _, input := range []struct {
		layout  ServiceSourceLayout
		modules *moduleImports
		scope   sourceScanScope
	}{
		{original, &originalModules, sourceInOriginal},
		{proposed, &proposedModules, sourceInProposal},
	} {
		if len(input.layout.Inventory) == 0 {
			continue
		}
		var modules moduleImports
		var err error
		if input.scope == sourceInOriginal {
			modules, err = readModuleImports(root, input.layout.Inventory, input.layout.EntryDir)
		} else {
			modules, err = parseModuleImports([]byte(proposedGoMod), input.layout.Inventory.Locations(), localContracts{root}, input.layout.EntryDir)
		}
		if err != nil {
			return nil, err
		}
		*input.modules = modules
		for name, recursive := range serviceSourceDirectories(modules) {
			roots[sourceScanRoot{name, recursive}] |= input.scope
		}
	}
	files, err := committedServiceSources(ctx, root, roots)
	if err != nil {
		return nil, err
	}
	var findings []SourceFinding
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if files[name]&sourceInProposal == 0 {
			continue
		}
		var data []byte
		var proposedFindings []SourceFinding
		if design != nil && design.Includes(name) {
			proposedFindings = design.Pending[name]
			if len(proposedFindings) == 0 {
				continue
			}
			data = []byte(design.Draft[name])
		} else {
			data, err = root.ReadFile(name)
			if err != nil {
				return nil, err
			}
			proposedFindings, err = checkServiceSource(proposedModules, name, data, proposed.Inventory)
			if err != nil {
				return nil, err
			}
		}
		if len(proposedFindings) == 0 || files[name]&sourceInOriginal == 0 {
			findings = append(findings, proposedFindings...)
			continue
		}
		originalFindings, err := checkServiceSource(originalModules, name, data, original.Inventory)
		if err != nil {
			return nil, err
		}
		known := make([]SourceIssue, 0, len(originalFindings))
		for _, finding := range originalFindings {
			known = append(known, finding.SourceIssue)
		}
		_, introduced := PartitionSourceFindings(proposedFindings, known)
		findings = append(findings, introduced...)
	}
	return findings, nil
}

// committedServiceSources collects only names and rule-set membership. The
// shared walker visits a common scope once, and a changed placement can add a
// new scope without reading the same file again.
func committedServiceSources(
	ctx context.Context, root *os.Root, roots map[sourceScanRoot]sourceScanScope,
) (map[string]sourceScanScope, error) {
	dirs := slices.SortedFunc(maps.Keys(roots), func(a, b sourceScanRoot) int {
		return cmp.Compare(a.name, b.name)
	})
	symlinks := newSymlinkChecker(ctx, root)
	files := make(map[string]sourceScanScope)
	for _, dir := range dirs {
		if _, err := root.Lstat(dir.name); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		err := walkServiceSourceDir(ctx, root, symlinks, dir.name, dir.recursive, func(name string) error {
			files[name] |= roots[dir]
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}
