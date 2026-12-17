// This file records the paths and first error a repository finding reports.
package repoclass

import (
	"errors"
	"fmt"
	"go/scanner"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// addFinding records a finding whose named paths are regular files.
func addFinding(
	insp *Inspection, code FindingCode, severity Severity, title, detail string, files ...string,
) {
	var paths []FindingPath
	for _, name := range files {
		paths = append(paths, FindingPath{Path: name, Regular: true})
	}
	addFindingWithPaths(insp, code, severity, title, detail, paths)
}

// addFindingWithPaths keeps the scanner's entry kind attached to each unique API path.
func addFindingWithPaths(
	insp *Inspection, code FindingCode, severity Severity, title, detail string, paths []FindingPath,
) {
	paths = slices.DeleteFunc(paths, func(item FindingPath) bool {
		return item.Path == "" || len(item.Path) > 4096 || !utf8.ValidString(item.Path)
	})
	slices.SortFunc(paths, func(a, b FindingPath) int { return strings.Compare(a.Path, b.Path) })
	paths = slices.CompactFunc(paths, func(a, b FindingPath) bool {
		return a.Path == b.Path
	})
	insp.Findings = append(insp.Findings, ReadinessFinding{
		Code:     code,
		Severity: severity,
		Title:    title,
		Detail:   detail,
		Paths:    paths,
	})
}

// findingEntryPath returns the regular entry's path from the scan's file root.
func findingEntryPath(insp *Inspection, entry fileEntry) string {
	if !entry.Regular {
		return ""
	}
	return findingPath(insp, entry.RelPath)
}

// findingPath expresses a scan entry relative to its committed or local root.
func findingPath(insp *Inspection, name string) string {
	if insp.Source == SourceCommittedTree {
		return path.Join(insp.ModulePrefix, name)
	}
	return name
}

// findingFileError keeps the diagnostic without repeating the file list.
func findingFileError(err error) string {
	var parsed scanner.ErrorList
	if errors.As(err, &parsed) && len(parsed) > 0 {
		first := parsed[0]
		if first.Pos.IsValid() {
			return fmt.Sprintf("line %d, column %d, %s", first.Pos.Line, first.Pos.Column, first.Msg)
		}
		return first.Msg
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return err.Error()
}
