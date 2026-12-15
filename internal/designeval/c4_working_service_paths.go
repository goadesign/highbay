// This file reads candidate service folders in the CLI's working module
// after the staged generator evaluates the Architect's declared locations.
package designeval

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
)

// workingServicePaths reads a validated placement's entries and the files
// that can block it at an ancestor. It never walks sibling directories and
// leaves untracked files visible to the reservation check.
func workingServicePaths(
	moduleDir string, published map[string]bool, location importguard.ServiceLocation,
) (_ map[string]bool, retErr error) {
	root, err := os.OpenRoot(moduleDir)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	entries := make(map[string]bool)
	var roots []string
	for _, dir := range []string{location.Implementation, location.Command} {
		parent := ""
		for _, part := range strings.Split(dir, "/") {
			parent = path.Join(parent, part)
			entry, err := root.Lstat(parent)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return nil, err
			}
			if !entry.IsDir() {
				entries[parent] = entry.Mode().IsRegular()
				break
			}
			manifest := path.Join(parent, "go.mod")
			info, err := root.Lstat(manifest)
			if err == nil && !info.IsDir() {
				entries[manifest] = info.Mode().IsRegular()
				break
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if parent == dir {
				roots = append(roots, dir)
			}
		}
	}
	if len(roots) == 2 {
		if strings.HasPrefix(roots[1], roots[0]+"/") {
			roots = roots[:1]
		} else if strings.HasPrefix(roots[0], roots[1]+"/") {
			roots = roots[1:]
		}
	}
	for _, dir := range roots {
		err := fs.WalkDir(root.FS(), dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() && !(entry.Type().IsRegular() && published[name]) {
				entries[name] = entry.Type().IsRegular()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}
