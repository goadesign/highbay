// This file selects the regular files used by a Go package's embed directives.
package designeval

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"golang.org/x/mod/module"

	"github.com/goadesign/highbay/internal/gomod"
)

// embedSelection resolves patterns through one module source. Its caller owns
// the destination, such as a private compiler directory or a saved Git tree.
type embedSelection struct {
	ctx     context.Context
	source  ModuleSource
	include func(string) error
}

// selectEmbeddedFiles visits the regular files matched by package-relative Go
// patterns. It cannot follow a link or enter another module.
func selectEmbeddedFiles(
	ctx context.Context, source ModuleSource, packageDir string, patterns []string, include func(string) error,
) error {
	selection := embedSelection{ctx: ctx, source: source, include: include}
	for _, pattern := range patterns {
		glob, all := strings.CutPrefix(pattern, "all:")
		if _, err := path.Match(glob, ""); err != nil || !fs.ValidPath(glob) || glob == "." {
			return fmt.Errorf("%s: invalid //go:embed pattern %q", packageDir, pattern)
		}
		parts := strings.Split(glob, "/")
		entries, err := source.ReadDir(packageDir)
		if err == nil {
			_, err = selection.match(packageDir, parts, entries, all, "")
		}
		if err != nil {
			return fmt.Errorf("%s: stage //go:embed %q: %w", packageDir, pattern, err)
		}
		// A file for another Go target can contribute a pattern the chosen
		// build never uses. The compiler reports unmatched active patterns.
	}
	return nil
}

// match advances one path component at a time. An empty pattern
// means a directory matched directly, and its descendants are included.
func (s embedSelection) match(
	dir string, parts []string, entries []gomod.Entry, all bool, foreign string,
) (bool, error) {
	matched := false
	for _, entry := range entries {
		if err := s.ctx.Err(); err != nil {
			return false, err
		}
		if len(parts) == 0 {
			if !all && (strings.HasPrefix(entry.Name, ".") || strings.HasPrefix(entry.Name, "_")) {
				continue
			}
		} else {
			ok, err := path.Match(parts[0], entry.Name)
			if err != nil {
				return false, err
			}
			if !ok {
				continue
			}
		}
		name := path.Join(dir, entry.Name)
		if excludedEmbedName(entry.Name) {
			if len(parts) == 0 && (entry.Type.IsDir() || strings.HasPrefix(entry.Name, ".")) {
				continue
			}
			return false, fmt.Errorf("cannot embed %s: invalid module file name", name)
		}
		if entry.Type.IsDir() {
			children, err := s.source.ReadDir(name)
			if err != nil {
				return false, err
			}
			boundary := foreign
			if hasModuleManifest(children) {
				if len(parts) == 0 {
					continue
				}
				boundary = name
			}
			if boundary != "" && len(parts) == 1 {
				return false, fmt.Errorf("cannot embed %s: it belongs to the nested module %s", name, boundary)
			}
			remaining := parts
			if len(remaining) != 0 {
				remaining = remaining[1:]
			}
			found, err := s.match(name, remaining, children, all, boundary)
			if err != nil {
				return false, err
			}
			if !found && len(parts) == 1 {
				return false, fmt.Errorf("cannot embed directory %s: it contains no embeddable files", name)
			}
			matched = matched || found
			continue
		}
		if len(parts) > 1 || len(parts) == 0 && !entry.Type.IsRegular() {
			continue
		}
		if foreign != "" {
			return false, fmt.Errorf("cannot embed %s: it belongs to the nested module %s", name, foreign)
		}
		if !entry.Type.IsRegular() {
			return false, fmt.Errorf("cannot embed %s: it is not a regular file", name)
		}
		if err := s.include(name); err != nil {
			return false, err
		}
		matched = true
	}
	return matched, nil
}

// excludedEmbedName reports names Go leaves out of modules.
func excludedEmbedName(name string) bool {
	switch name {
	case ".bzr", ".git", ".hg", ".svn":
		return true
	default:
		return module.CheckFilePath(name) != nil
	}
}
