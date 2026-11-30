// This file validates symbolic links inside a checked Go module snapshot.
// Pre-existing relative links whose resolution stays inside the module root
// (such as fixture links and dotfile skill links) remain allowed, while links
// that escape the module root, form cycles, or substitute Go manifests, Go
// build inputs, or Go package directories are rejected.
package importguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/goadesign/highbay/internal/abspath"
)

// ValidateSymlink checks that the symbolic link at slash-separated module path
// rel inside root uses a relative target that resolves within root and cannot
// act as a Go manifest, Go build source, or Go package directory. Returned
// errors reference only module-relative paths so callers can include them in
// captured check output without leaking host directories.
func ValidateSymlink(root *os.Root, rel string) error {
	resolvedRoot, err := abspath.Eval(root.Name())
	if err != nil {
		return fmt.Errorf("%s: resolve checked module root for symbolic link", rel)
	}
	return validateSymlinkInRoot(root, resolvedRoot, rel)
}

// validateSymlinkInRoot enforces module containment and Go-input protection
// for one symbolic link at rel inside resolvedRoot.
func validateSymlinkInRoot(root *os.Root, resolvedRoot, rel string) error {
	cleanRel := path.Clean(strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "./"))
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
		return fmt.Errorf("%s: symbolic link path is outside the module root", rel)
	}
	targetRel, err := resolveInRootSymlink(root, resolvedRoot, cleanRel)
	if err != nil {
		return err
	}
	base := path.Base(cleanRel)
	if isGoManifestName(base) {
		return fmt.Errorf("%s: Go manifest must not be a symbolic link", cleanRel)
	}
	if isGoBuildFileName(base) {
		return fmt.Errorf("%s: Go source file must not be a symbolic link", cleanRel)
	}
	if isReservedGoDirPath(cleanRel) {
		return fmt.Errorf("%s: Go module directory must not be a symbolic link", cleanRel)
	}
	info, statErr := root.Stat(cleanRel)
	if statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%s: symbolic link cannot be opened within the module root", cleanRel)
	}
	if !info.IsDir() {
		return nil
	}
	if targetRel == "." {
		return fmt.Errorf("%s: symbolic link to module root is not allowed", cleanRel)
	}
	if hasDotPathSegment(cleanRel) {
		return nil
	}
	hasGo, err := dirContainsGoInput(root, resolvedRoot, targetRel)
	if err != nil {
		return fmt.Errorf("%s: symbolic link directory contains unsafe target: %w", cleanRel, err)
	}
	if hasGo {
		return fmt.Errorf("%s: symbolic link directory must not expose Go source or manifest files", cleanRel)
	}
	return nil
}

// resolveInRootSymlink verifies that cleanRel has a relative link target whose
// fully expanded destination remains within resolvedRoot, returning the
// slash-separated path of the destination relative to resolvedRoot.
func resolveInRootSymlink(root *os.Root, resolvedRoot, cleanRel string) (string, error) {
	target, err := root.Readlink(cleanRel)
	if err != nil {
		return "", fmt.Errorf("%s: symbolic link could not be read", cleanRel)
	}
	if target == "" || filepath.IsAbs(target) || strings.HasPrefix(target, "/") {
		return "", fmt.Errorf("%s: symbolic link must use a relative target within the module root", cleanRel)
	}
	linkAbs := filepath.Join(resolvedRoot, filepath.FromSlash(cleanRel))
	resolvedTarget, err := abspath.EvalMissing(linkAbs)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", fmt.Errorf("%s: symbolic link loop is not allowed", cleanRel)
		}
		return "", fmt.Errorf("%s: symbolic link cannot be resolved within the module root", cleanRel)
	}
	within, err := abspath.Within(resolvedRoot, resolvedTarget)
	if err != nil || !within {
		return "", fmt.Errorf("%s: symbolic link escapes the module root", cleanRel)
	}
	relTarget, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil || relTarget == ".." || strings.HasPrefix(relTarget, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: symbolic link escapes the module root", cleanRel)
	}
	return filepath.ToSlash(relTarget), nil
}

// dirContainsGoInput reports whether startRel (or any directory reachable from
// startRel through in-root symbolic links) contains any Go manifest or Go build
// input file. Unsafe nested symbolic links return an error.
func dirContainsGoInput(root *os.Root, resolvedRoot, startRel string) (bool, error) {
	visited := map[string]bool{startRel: true}
	queue := []string{startRel}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		foundGo := false
		var nestedErr error
		walkErr := fs.WalkDir(root.FS(), cur, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == ".git" {
				return fs.SkipDir
			}
			if name == cur {
				return nil
			}
			if isGoManifestName(entry.Name()) || isGoBuildFileName(entry.Name()) {
				foundGo = true
				return fs.SkipAll
			}
			if entry.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			nestedTarget, err := resolveInRootSymlink(root, resolvedRoot, name)
			if err != nil {
				nestedErr = err
				return fs.SkipAll
			}
			info, statErr := root.Stat(name)
			if statErr != nil {
				if errors.Is(statErr, fs.ErrNotExist) {
					return nil
				}
				nestedErr = fmt.Errorf("%s: symbolic link cannot be opened within the module root", name)
				return fs.SkipAll
			}
			if info.IsDir() {
				if nestedTarget == "." {
					foundGo = true
					return fs.SkipAll
				}
				if !visited[nestedTarget] {
					visited[nestedTarget] = true
					queue = append(queue, nestedTarget)
				}
			}
			return nil
		})
		if nestedErr != nil {
			return false, nestedErr
		}
		if walkErr != nil {
			return false, fmt.Errorf("inspect symbolic link directory %s: %w", cur, walkErr)
		}
		if foundGo {
			return true, nil
		}
	}
	return false, nil
}

// isGoManifestName reports whether base names a Go module or workspace manifest.
func isGoManifestName(base string) bool {
	return strings.EqualFold(base, "go.mod") ||
		strings.EqualFold(base, "go.sum") ||
		strings.EqualFold(base, "go.work") ||
		strings.EqualFold(base, "go.work.sum")
}

// isGoBuildFileName reports whether base has an extension recognized as a Go,
// assembly, or cgo build input by the Go toolchain.
func isGoBuildFileName(base string) bool {
	switch strings.ToLower(path.Ext(base)) {
	case ".go", ".s", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx",
		".m", ".mm", ".f", ".for", ".f90", ".syso", ".swig", ".swigcxx":
		return true
	default:
		return false
	}
}

// isReservedGoDirPath reports whether cleanRel names a Go-owned module root
// directory or service/client container directory that must never be a link.
func isReservedGoDirPath(cleanRel string) bool {
	switch cleanRel {
	case "services", "gen", "design", "diagram", "eval":
		return true
	}
	rest, ok := strings.CutPrefix(cleanRel, "services/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 1 || (len(parts) == 2 && parts[1] == "clients")
}

// hasDotPathSegment reports whether any slash-separated segment of cleanRel
// begins with ".", which Go refuses in package import paths and skips in wildcards.
func hasDotPathSegment(cleanRel string) bool {
	for _, seg := range strings.Split(cleanRel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}
