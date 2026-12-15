// This file validates symbolic links inside a checked Go module snapshot using
// only os.Root-confined operations. Pre-existing relative links whose resolution
// stays inside the module root and exposes no Go manifests, Go build inputs,
// reserved Go directories, or .git entries remain allowed, while escaping links,
// dangling parent traversals, loops, unbounded path expansions, and symlinked
// Go inputs are rejected without issuing any host filesystem syscall outside root.
package importguard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

type (
	// symlinkChecker validates symbolic links inside one opened module root
	// with O(entries) directory memoization and context cancellation.
	symlinkChecker struct {
		// ctx bounds traversal by the caller's deadline or cancellation.
		ctx context.Context
		// root confines every Lstat, Readlink, and ReadDir call to the module.
		root *os.Root
		// clean records directories already proven free of Go inputs and unsafe
		// symbolic links during this checker's lifetime.
		clean map[dirIdentity]bool
	}

	// dirIdentity uniquely identifies one directory inside root, preferring the
	// kernel (dev, ino) pair so case-insensitive aliases share cache entries.
	dirIdentity struct {
		// hasDevIno reports whether dev and ino were populated from syscall.Stat_t.
		hasDevIno bool
		// dev and ino identify the directory on Unix volumes.
		dev uint64
		ino uint64
		// rel is the fallback slash-separated path when Stat_t is unavailable.
		rel string
	}
)

const (
	// maxSymlinkHops matches POSIX and filepath.EvalSymlinks expansion bounds.
	maxSymlinkHops = 255
	// maxResolvedComponents bounds total pending and resolved segments during
	// symlink expansion so crafted dangling chains cannot amplify memory or CPU.
	maxResolvedComponents = 2048
	// maxResolvedPathBytes bounds total pending and resolved path bytes to PATH_MAX.
	maxResolvedPathBytes = 4096
)

// CheckSymlinks walks every non-.git entry inside root and validates each
// symbolic link against module containment and Go-input protection with shared
// O(entries) directory memoization. Returned errors reference only
// module-relative paths (or ctx.Err() on cancellation) so callers can display
// them without leaking host directories.
func CheckSymlinks(ctx context.Context, root *os.Root) error {
	validate := NewSymlinkValidator(ctx, root)
	var failed error
	walkErr := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return fmt.Errorf("%s: inspect checked module entry", name)
		}
		if entry.IsDir() && strings.EqualFold(entry.Name(), ".git") {
			return fs.SkipDir
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			if err := validate(name); err != nil {
				failed = err
				return fs.SkipAll
			}
		}
		return nil
	})
	if failed != nil {
		return failed
	}
	if walkErr != nil {
		return walkErr
	}
	return nil
}

// NewSymlinkValidator lets a module reader apply the same link rules during
// its own walk. Each call checks a module-relative link using confined metadata
// reads. The reader keeps root open and uses the validator for one walk.
func NewSymlinkValidator(ctx context.Context, root *os.Root) func(string) error {
	return newSymlinkChecker(ctx, root).validate
}

// newSymlinkChecker constructs one per-operation symlink validator for root.
func newSymlinkChecker(ctx context.Context, root *os.Root) *symlinkChecker {
	return &symlinkChecker{
		ctx:   ctx,
		root:  root,
		clean: make(map[dirIdentity]bool),
	}
}

// directoryIdentity builds a stable cache key for info, using (dev, ino) when
// available so differently cased path aliases map to the same directory.
func directoryIdentity(info fs.FileInfo, rel string) dirIdentity {
	if info != nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			return dirIdentity{hasDevIno: true, dev: uint64(st.Dev), ino: uint64(st.Ino)}
		}
	}
	return dirIdentity{rel: rel}
}

// isUnsafeLinkTarget reports whether a raw symlink target is empty or absolute.
func isUnsafeLinkTarget(target string) bool {
	return target == "" || filepath.IsAbs(target) || strings.HasPrefix(target, "/")
}

// targetRequiresDir reports whether POSIX path resolution requires target's
// resolved endpoint to be a directory (trailing separator, ".", or "/.").
func targetRequiresDir(target string) bool {
	if target == "." {
		return true
	}
	last := target[len(target)-1]
	if last == '/' || os.IsPathSeparator(last) {
		return true
	}
	if strings.HasSuffix(target, "/.") {
		return true
	}
	return os.PathSeparator != '/' && strings.HasSuffix(target, string(os.PathSeparator)+".")
}

// splitLinkComponents splits a relative symlink target on path separators,
// omitting empty and "." segments while keeping ".." segments in order.
func splitLinkComponents(target string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(target); i++ {
		if i == len(target) || target[i] == '/' || os.IsPathSeparator(target[i]) {
			part := target[start:i]
			if part != "" && part != "." {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	return out
}

// pushLinkComponents appends elems in reverse order onto a LIFO stack pending
// so the leftmost component sits at the tail and pops in O(1), enforcing the
// component and byte expansion bounds against existing parts.
func pushLinkComponents(
	pending []string,
	elems []string,
	partsCount, partsBytes, pendingBytes int,
) ([]string, int, bool) {
	addedBytes := 0
	for _, elem := range elems {
		addedBytes += len(elem) + 1
	}
	if partsCount+len(pending)+len(elems) > maxResolvedComponents ||
		partsBytes+pendingBytes+addedBytes > maxResolvedPathBytes {
		return nil, 0, false
	}
	for i := len(elems) - 1; i >= 0; i-- {
		pending = append(pending, elems[i])
	}
	return pending, pendingBytes + addedBytes, true
}

// hasGitSegment reports whether slash-separated rel names or traverses ".git".
func hasGitSegment(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// isGoManifestName reports whether base names a Go module or workspace manifest.
func isGoManifestName(base string) bool {
	return strings.EqualFold(base, "go.mod") ||
		strings.EqualFold(base, "go.sum") ||
		strings.EqualFold(base, "go.work") ||
		strings.EqualFold(base, "go.work.sum")
}

// isGoBuildFileName reports whether base has an extension recognized as a Go,
// assembly, or cgo build input by go/build.
func isGoBuildFileName(base string) bool {
	switch strings.ToLower(path.Ext(base)) {
	case ".go", ".s", ".sx", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx",
		".m", ".mm", ".f", ".for", ".f90", ".syso", ".swig", ".swigcxx":
		return true
	default:
		return false
	}
}

// isReservedGoDirPath reports whether cleanRel names a Go-owned module root
// directory or service/client/command/design container directory that must
// never be a symbolic link (matched case-insensitively for APFS/HFS+ volumes).
func isReservedGoDirPath(cleanRel string) bool {
	parts := strings.Split(cleanRel, "/")
	switch {
	case len(parts) == 1:
		return strings.EqualFold(parts[0], "services") ||
			strings.EqualFold(parts[0], "gen") ||
			strings.EqualFold(parts[0], "design") ||
			strings.EqualFold(parts[0], "diagram") ||
			strings.EqualFold(parts[0], "eval")
	case !strings.EqualFold(parts[0], "services"):
		return false
	case len(parts) == 2:
		return true
	case len(parts) == 3:
		return strings.EqualFold(parts[2], "clients") ||
			strings.EqualFold(parts[2], "cmd") ||
			strings.EqualFold(parts[2], "design")
	case len(parts) == 4:
		return strings.EqualFold(parts[2], "clients")
	case len(parts) == 5:
		return strings.EqualFold(parts[2], "clients") && strings.EqualFold(parts[4], "mocks")
	default:
		return false
	}
}

// validate checks one symbolic link at module-relative path rel inside c.root.
func (c *symlinkChecker) validate(rel string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	cleanRel := path.Clean(strings.TrimPrefix(filepath.ToSlash(rel), "./"))
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." ||
		strings.HasPrefix(cleanRel, "/") || strings.HasPrefix(cleanRel, "../") {
		return fmt.Errorf("%s: symbolic link path is outside the module root", rel)
	}
	if hasGitSegment(cleanRel) {
		return fmt.Errorf("%s: symbolic link into .git is not allowed", cleanRel)
	}
	targetRel, info, exists, err := c.resolve(cleanRel)
	if err != nil {
		return err
	}
	if hasGitSegment(targetRel) {
		return fmt.Errorf("%s: symbolic link into .git is not allowed", cleanRel)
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
	if !exists || !info.IsDir() {
		return nil
	}
	if targetRel == "." {
		return fmt.Errorf("%s: symbolic link to module root is not allowed", cleanRel)
	}
	hasGo, err := c.dirContainsGoInput(targetRel, info)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("%s: symbolic link directory contains unsafe target: %w", cleanRel, err)
	}
	if hasGo {
		return fmt.Errorf("%s: symbolic link directory must not expose Go source or manifest files", cleanRel)
	}
	return nil
}

// resolve expands the symbolic link at cleanRel step-by-step strictly inside
// c.root using only c.root.Readlink and c.root.Lstat. Any empty or absolute
// target, parent traversal past the root, parent traversal after a missing path
// component, traversal through .git or a non-directory, hop cycle, or path
// exceeding PATH_MAX bounds is rejected immediately without touching the host
// filesystem outside c.root.
func (c *symlinkChecker) resolve(
	cleanRel string,
) (targetRel string, info fs.FileInfo, exists bool, err error) {
	target, err := c.root.Readlink(cleanRel)
	if err != nil {
		return "", nil, false, fmt.Errorf("%s: symbolic link could not be read", cleanRel)
	}
	if isUnsafeLinkTarget(target) {
		return "", nil, false, fmt.Errorf("%s: symbolic link must use a relative target within the module root", cleanRel)
	}
	var parts []string
	partsBytes := 0
	if parent := path.Dir(cleanRel); parent != "." {
		parts = strings.Split(parent, "/")
		for _, p := range parts {
			partsBytes += len(p) + 1
		}
	}
	pending, pendingBytes, ok := pushLinkComponents(nil, splitLinkComponents(target), len(parts), partsBytes, 0)
	if !ok {
		return "", nil, false, fmt.Errorf("%s: symbolic link path exceeds maximum resolution length", cleanRel)
	}
	mustBeDir := targetRequiresDir(target)
	hops := 1
	missing := false
	var finalInfo fs.FileInfo

	for len(pending) > 0 {
		if err := c.ctx.Err(); err != nil {
			return "", nil, false, err
		}
		elem := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		pendingBytes -= len(elem) + 1
		if elem == ".." {
			if missing {
				return "", nil, false, fmt.Errorf("%s: symbolic link cannot traverse parent of missing path", cleanRel)
			}
			if len(parts) == 0 {
				return "", nil, false, fmt.Errorf("%s: symbolic link escapes the module root", cleanRel)
			}
			partsBytes -= len(parts[len(parts)-1]) + 1
			parts = parts[:len(parts)-1]
			finalInfo = nil
			continue
		}
		if strings.EqualFold(elem, ".git") {
			return "", nil, false, fmt.Errorf("%s: symbolic link into .git is not allowed", cleanRel)
		}
		if missing {
			parts = append(parts, elem)
			partsBytes += len(elem) + 1
			continue
		}
		nextRel := elem
		if len(parts) > 0 {
			nextRel = strings.Join(parts, "/") + "/" + elem
		}
		st, lstatErr := c.root.Lstat(nextRel)
		if lstatErr != nil {
			if errors.Is(lstatErr, fs.ErrNotExist) {
				missing = true
				parts = append(parts, elem)
				partsBytes += len(elem) + 1
				finalInfo = nil
				continue
			}
			return "", nil, false, fmt.Errorf("%s: symbolic link cannot be resolved within the module root", cleanRel)
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return "", nil, false, fmt.Errorf("%s: symbolic link loop is not allowed", cleanRel)
			}
			nextTarget, rErr := c.root.Readlink(nextRel)
			if rErr != nil {
				return "", nil, false, fmt.Errorf("%s: symbolic link could not be read", cleanRel)
			}
			if isUnsafeLinkTarget(nextTarget) {
				return "", nil, false, fmt.Errorf("%s: symbolic link must use a relative target within the module root", cleanRel)
			}
			if len(pending) == 0 {
				mustBeDir = mustBeDir || targetRequiresDir(nextTarget)
			}
			var fits bool
			pending, pendingBytes, fits = pushLinkComponents(
				pending, splitLinkComponents(nextTarget), len(parts), partsBytes, pendingBytes,
			)
			if !fits {
				return "", nil, false, fmt.Errorf("%s: symbolic link path exceeds maximum resolution length", cleanRel)
			}
			finalInfo = nil
			continue
		}
		if len(pending) > 0 && !st.IsDir() {
			return "", nil, false, fmt.Errorf("%s: symbolic link cannot be resolved within the module root", cleanRel)
		}
		parts = append(parts, elem)
		partsBytes += len(elem) + 1
		finalInfo = st
	}

	if len(parts) == 0 {
		targetRel = "."
	} else {
		targetRel = strings.Join(parts, "/")
	}
	if missing {
		return targetRel, nil, false, nil
	}
	if finalInfo == nil {
		st, lstatErr := c.root.Lstat(targetRel)
		if lstatErr != nil {
			return "", nil, false, fmt.Errorf("%s: symbolic link cannot be resolved within the module root", cleanRel)
		}
		finalInfo = st
	}
	if mustBeDir && !finalInfo.IsDir() {
		return "", nil, false, fmt.Errorf("%s: symbolic link cannot be resolved within the module root", cleanRel)
	}
	return targetRel, finalInfo, true, nil
}

// dirContainsGoInput reports whether startRel (or any directory reachable from
// startRel through in-root symbolic links) contains any Go manifest, Go build
// input, .git directory, or unsafe nested symbolic link. Directories proven
// clean during a completed traversal are memoized in c.clean so repeated
// symbolic links across one preflight pass scan each directory at most once.
func (c *symlinkChecker) dirContainsGoInput(startRel string, startInfo fs.FileInfo) (bool, error) {
	visiting := make(map[dirIdentity]bool)
	hasGo, err := c.scanDir(startRel, startInfo, visiting)
	if err != nil || hasGo {
		return hasGo, err
	}
	for id := range visiting {
		c.clean[id] = true
	}
	return false, nil
}

// scanDir recursively inspects curRel and any in-root directory symlinks it
// contains, tracking active directories in visiting to terminate cycles.
func (c *symlinkChecker) scanDir(
	curRel string,
	curInfo fs.FileInfo,
	visiting map[dirIdentity]bool,
) (bool, error) {
	if err := c.ctx.Err(); err != nil {
		return false, err
	}
	id := directoryIdentity(curInfo, curRel)
	if c.clean[id] || visiting[id] {
		return false, nil
	}
	visiting[id] = true

	entries, err := fs.ReadDir(c.root.FS(), curRel)
	if err != nil {
		return false, fmt.Errorf("%s: symbolic link directory cannot be inspected within the module root", curRel)
	}
	for _, entry := range entries {
		if err := c.ctx.Err(); err != nil {
			return false, err
		}
		name := entry.Name()
		childRel := path.Join(curRel, name)
		if strings.EqualFold(name, ".git") {
			return false, fmt.Errorf("%s: symbolic link into .git is not allowed", childRel)
		}
		if isGoManifestName(name) || isGoBuildFileName(name) {
			return true, nil
		}
		if entry.IsDir() {
			childInfo, lErr := c.root.Lstat(childRel)
			if lErr != nil {
				return false, fmt.Errorf("%s: symbolic link directory cannot be inspected within the module root", childRel)
			}
			hasGo, sErr := c.scanDir(childRel, childInfo, visiting)
			if sErr != nil || hasGo {
				return hasGo, sErr
			}
			continue
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			continue
		}
		nestedTarget, nestedInfo, nestedExists, rErr := c.resolve(childRel)
		if rErr != nil {
			return false, rErr
		}
		if hasGitSegment(nestedTarget) {
			return false, fmt.Errorf("%s: symbolic link into .git is not allowed", childRel)
		}
		if nestedExists && nestedInfo.IsDir() {
			if nestedTarget == "." {
				return true, nil
			}
			hasGo, sErr := c.scanDir(nestedTarget, nestedInfo, visiting)
			if sErr != nil || hasGo {
				return hasGo, sErr
			}
		}
	}
	return false, nil
}
