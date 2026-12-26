package designeval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

var (
	// ErrNotRegularFile marks a read refused because the path is not a
	// regular file inside the root: a symbolic link at the path or at a
	// directory on the way, a directory, a FIFO, a device or a socket.
	ErrNotRegularFile = errors.New("not a regular file")
	// ErrFileTooLarge marks a read refused because the regular file holds
	// more bytes than the caller's limit.
	ErrFileTooLarge = errors.New("larger than the read limit")
)

// rootModuleSource streams regular files from an opened local module.
type rootModuleSource struct {
	root *os.Root
}

// SourceFromRoot makes local replacement source available to the evaluator.
// The caller closes root after the evaluator returns.
func SourceFromRoot(root *os.Root) ModuleSource {
	return rootModuleSource{root: root}
}

// OpenFile refuses links and special files, then streams the checked file.
func (s rootModuleSource) OpenFile(name string) (io.ReadCloser, error) {
	checked, err := checkRegularFile(s.root, name)
	if err != nil {
		return nil, err
	}
	return openCheckedFile(s.root, name, checked)
}

// ReadDir lists direct children without following links to directories.
func (s rootModuleSource) ReadDir(name string) ([]gomod.Entry, error) {
	if err := checkSnapshotDirs(s.root, name, name); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(s.root.FS(), name)
	if err != nil {
		return nil, err
	}
	children := make([]gomod.Entry, len(entries))
	for i, entry := range entries {
		children[i] = gomod.Entry{Name: entry.Name(), Type: entry.Type()}
	}
	return children, nil
}

// OpenModuleRoot opens dir as an os.Root after checking that dir is not a
// symbolic link and that the opened directory is the one checked.
func OpenModuleRoot(dir string) (string, *os.Root, error) {
	cleanDir := filepath.Clean(dir)
	lstatInfo, err := os.Lstat(cleanDir)
	if err != nil {
		return "", nil, err
	}
	if lstatInfo.Mode()&fs.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("%s is a symbolic link; a design snapshot holds only regular files", dir)
	}
	root, err := os.OpenRoot(cleanDir)
	if err != nil {
		return "", nil, err
	}
	rootInfo, err := root.Stat(".")
	if err != nil {
		return "", nil, errors.Join(err, root.Close())
	}
	if !os.SameFile(lstatInfo, rootInfo) {
		return "", nil, errors.Join(fmt.Errorf("%s changed while opening design snapshot root", dir), root.Close())
	}
	return cleanDir, root, nil
}

// ReadModuleSnapshot reads the module rooted at dir into a design snapshot:
// its go.mod, go.sum and every non-test .go file, keyed by slash-separated
// path relative to dir. Hidden, vendor and testdata directories and nested
// modules are skipped. The module root must be a real directory. The walker
// checks symbolic links against the module's Go input and containment rules
// and leaves them out of the snapshot. The opened root confines reads, which
// preserve the original file bytes for local preview and diff.
func ReadModuleSnapshot(ctx context.Context, dir string) (files map[string]string, err error) {
	cleanDir, root, err := OpenModuleRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return ReadModuleSnapshotFromRoot(ctx, cleanDir, root)
}

// ReadModuleSnapshotFromRoot walks root and reads its module snapshot files
// relative to root. cleanDir is used only to format diagnostic paths.
func ReadModuleSnapshotFromRoot(
	ctx context.Context, cleanDir string, root *os.Root,
) (map[string]string, error) {
	files := map[string]string{}
	validateLink := importguard.NewSymlinkValidator(ctx, root)
	err := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if err := validateLink(rel); err != nil {
				return fmt.Errorf("%s is a symbolic link: %w", filepath.Join(cleanDir, filepath.FromSlash(rel)), err)
			}
			return nil
		}
		if d.IsDir() {
			if shouldSkipSnapshotDir(root, ".", rel, d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		keep := rel == "go.mod" || rel == "go.sum" ||
			(strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go"))
		if !keep || !d.Type().IsRegular() {
			return nil
		}
		b, err := readSnapshotFileBytes(cleanDir, root, rel)
		if err != nil {
			return err
		}
		files[rel] = string(b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// ReadDesignFilesFromRoot reads the non-test Go files under the conventional
// design tree or in the selected entry package. The caller selects designDir
// from the project source that owns the operation. File paths are relative to
// root. A missing entry directory returns no files, and symlinks on selected
// paths fail the read.
func ReadDesignFilesFromRoot(cleanDir string, root *os.Root, designDir string) (map[string]string, error) {
	if err := checkSnapshotDirs(root, path.Dir(designDir), designDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	entryDir := filepath.FromSlash(designDir)
	info, err := root.Lstat(entryDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(cleanDir, entryDir), err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symbolic link; a design snapshot holds only regular files",
			filepath.Join(cleanDir, entryDir))
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", filepath.Join(cleanDir, entryDir))
	}
	if designDir != repoclass.StandardDesignDir {
		for dir := designDir; dir != "."; dir = path.Dir(dir) {
			manifest := filepath.FromSlash(path.Join(dir, "go.mod"))
			if _, err := root.Lstat(manifest); err == nil {
				return nil, fmt.Errorf("design package %s is inside the nested module %s", designDir, dir)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
	}
	files := map[string]string{}
	err = fs.WalkDir(root.FS(), designDir, func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symbolic link; a design snapshot holds only regular files",
				filepath.Join(cleanDir, filepath.FromSlash(rel)))
		}
		if d.IsDir() {
			if (designDir != repoclass.StandardDesignDir && rel != designDir) ||
				shouldSkipSnapshotDir(root, designDir, rel, d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || !d.Type().IsRegular() {
			return nil
		}
		if designDir != repoclass.StandardDesignDir && !IsGoaEntrySourcePath(rel, designDir) {
			return nil
		}
		b, err := readSnapshotFileBytes(cleanDir, root, rel)
		if err != nil {
			return err
		}
		files[rel] = string(b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// IsGoaEntrySourcePath identifies authored Go source in the selected package.
// Another package below or beside that directory keeps its own source.
func IsGoaEntrySourcePath(name, designDir string) bool {
	return IsGoaEntryGoFile(name, designDir) && snapshotGoFile(name) && !strings.HasSuffix(name, "_gen.go")
}

// IsGoaEntryGoFile identifies Go files directly in the selected package,
// including generated and test files that the editable draft excludes.
func IsGoaEntryGoFile(name, designDir string) bool {
	return fs.ValidPath(name) && !strings.ContainsRune(name, '\\') &&
		path.Dir(name) == designDir && strings.HasSuffix(name, ".go")
}

// ReadRegularFile reads the regular file at slash-separated path rel inside
// root without following a symbolic link or blocking on a FIFO or device,
// and reads at most limit bytes. Callers read files an agent can write with
// it, so the file can be anything. It checks rel and every directory on the
// way to it with Lstat, as the snapshot walkers check each entry before
// opening it, because a root follows a link inside it even when asked not
// to; it then opens rel with the snapshot readers' opener and refuses a file
// that is not the one it checked. A missing file or directory wraps
// fs.ErrNotExist, a path that is not a regular file there (a link at it or
// on the way, a directory, a FIFO, a device) wraps ErrNotRegularFile, and a
// file of more than limit bytes wraps ErrFileTooLarge; any other error is a
// failure to read.
func ReadRegularFile(root *os.Root, rel string, limit int64) ([]byte, error) {
	checked, err := checkRegularFile(root, rel)
	if err != nil {
		return nil, err
	}
	return readCheckedFile(root, rel, checked, limit)
}

// checkSnapshotDirs verifies each path component inside the opened root.
func checkSnapshotDirs(root *os.Root, dir, rel string) error {
	if !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\\x00") {
		return fmt.Errorf("read %s: %w", rel, fs.ErrInvalid)
	}
	for ; dir != "."; dir = path.Dir(dir) {
		info, err := root.Lstat(filepath.FromSlash(dir))
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("read %s: %s is %w", rel, dir, ErrNotRegularFile)
		}
	}
	return nil
}

// checkRegularFile records the original file for a read that refuses links.
func checkRegularFile(root *os.Root, rel string) (fs.FileInfo, error) {
	if err := checkSnapshotDirs(root, path.Dir(rel), rel); err != nil {
		return nil, err
	}
	checked, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	// A link is refused here, before the root would fail to open one that
	// leaves it or would open the file one inside it names.
	if !checked.Mode().IsRegular() {
		return nil, fmt.Errorf("read %s: %w", rel, ErrNotRegularFile)
	}
	return checked, nil
}

// ValidateUTF8Snapshot checks that every file path and content in files is
// valid UTF-8 before encoding the snapshot as JSON or sending it to a model,
// because encoding/json silently replaces invalid UTF-8 bytes with U+FFFD.
func ValidateUTF8Snapshot(files map[string]string) error {
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if !utf8.ValidString(p) {
			return fmt.Errorf("design snapshot path %q is not valid UTF-8", p)
		}
		if !utf8.ValidString(files[p]) {
			return fmt.Errorf("design snapshot file %s is not valid UTF-8", p)
		}
	}
	return nil
}

// SnapshotDigest returns the SHA-256 of a snapshot's canonical encoding: each
// path and its content in path order, each length-prefixed, so two snapshots
// have the same digest only when they hold exactly the same files.
func SnapshotDigest(files map[string]string) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		for _, part := range []string{name, files[name]} {
			_, _ = fmt.Fprintf(h, "%d:", len(part))
			_, _ = io.WriteString(h, part)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// shouldSkipSnapshotDir reports whether WalkDir should skip directory rel
// when walking from walkRoot ("." or "design").
func shouldSkipSnapshotDir(root *os.Root, walkRoot, rel, name string) bool {
	if rel == walkRoot {
		return false
	}
	if strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" {
		return true
	}
	_, err := root.Lstat(filepath.FromSlash(rel + "/go.mod"))
	return err == nil
}

// readSnapshotFileBytes opens and reads the regular file at slash-separated
// path rel inside root without blocking on special files. Like
// openSnapshotFile, it relies on its caller having checked that rel is not a
// symbolic link: the snapshot walkers check each entry's type first.
func readSnapshotFileBytes(cleanDir string, root *os.Root, rel string) ([]byte, error) {
	f, err := openSnapshotFile(root, rel)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(cleanDir, filepath.FromSlash(rel)), err)
	}
	b, readErr := io.ReadAll(f)
	if err := errors.Join(readErr, f.Close()); err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(cleanDir, filepath.FromSlash(rel)), err)
	}
	return b, nil
}

// readCheckedFile opens rel inside root with the snapshot readers' opener and
// reads at most limit bytes of it, refusing it with ErrNotRegularFile when the
// opened file is not checked, the file ReadRegularFile examined: rel was
// replaced between that check and the open.
func readCheckedFile(root *os.Root, rel string, checked fs.FileInfo, limit int64) ([]byte, error) {
	f, err := openCheckedFile(root, rel, checked)
	if err != nil {
		return nil, err
	}
	b, readErr := io.ReadAll(io.LimitReader(f, limit+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("read %s: %w of %d bytes", rel, ErrFileTooLarge, limit)
	}
	return b, nil
}

// openCheckedFile rejects a replacement between the path check and open.
func openCheckedFile(root *os.Root, rel string, checked fs.FileInfo) (*os.File, error) {
	f, err := openSnapshotFile(root, rel)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	opened, err := f.Stat()
	if err == nil && !os.SameFile(checked, opened) {
		err = fmt.Errorf("%s changed while it was opened: %w", rel, ErrNotRegularFile)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read %s: %w", rel, err), f.Close())
	}
	return f, nil
}

// openSnapshotFile opens the file at slash-separated path rel inside root
// without blocking on special files, and checks that the opened descriptor is
// a regular file. A root opens the file a symbolic link inside it names even
// with O_NOFOLLOW, so callers check that rel is not a link before calling it.
func openSnapshotFile(root *os.Root, rel string) (*os.File, error) {
	f, err := root.OpenFile(filepath.FromSlash(rel), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is %w", rel, ErrNotRegularFile)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// validateSnapshot checks a design snapshot and returns its parsed go.mod.
//
// The snapshot holds the module's Go files and manifests, plus the selected
// packages and manifests of its in-module replacements. Every path is clean
// and relative to the module root. go.mod, go.sum and at least one
// design/*.go file are required.
func validateSnapshot(files map[string]string) (*modfile.File, error) {
	return validateModuleSnapshot(files, nil, repoclass.StandardDesignDir)
}

// validateModuleSnapshot admits the main Go files. Directory replacements
// live in the source that the evaluator streams into scratch.
func validateModuleSnapshot(
	files map[string]string, parent *modfile.File, designDir string,
) (*modfile.File, error) {
	mod, err := parseSnapshotModule(files, parent)
	if err != nil {
		return nil, err
	}
	designFiles := 0
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := validatePath(name); err != nil {
			return nil, err
		}
		if path.Dir(name) == designDir && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			designFiles++
		}
	}
	if designFiles == 0 {
		return nil, fmt.Errorf("design snapshot has no %s/*.go file", designDir)
	}
	return mod, nil
}

// validateModuleManifests keeps separated module metadata from staging any
// project source that is outside its authored design or agreed closure.
func validateModuleManifests(manifests map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(manifests)) {
		if name != "go.mod" && name != "go.sum" {
			return fmt.Errorf("module manifests cannot supply %q", name)
		}
	}
	return nil
}

// parseSnapshotModule validates manifests before staging. A parent replacement
// has exactly one authorized module and a compiler-controlled location.
func parseSnapshotModule(files map[string]string, parent *modfile.File) (*modfile.File, error) {
	if _, ok := files["go.mod"]; !ok {
		return nil, errors.New("design snapshot has no go.mod: run init_project or create go.mod in the project before calling refresh_story")
	}
	if _, ok := files["go.sum"]; !ok {
		return nil, errors.New("design snapshot has no go.sum: the evaluator loads dependencies read-only, so go.sum must list every dependency's checksum; run `GOWORK=off go mod tidy` in the module being evaluated and try again")
	}
	mod, err := modfile.Parse("go.mod", []byte(files["go.mod"]), nil)
	if err != nil {
		return nil, fmt.Errorf("parse snapshot go.mod: %w", err)
	}
	if mod.Module == nil || mod.Module.Mod.Path == "" {
		return nil, errors.New("snapshot go.mod declares no module path")
	}
	if parent != nil {
		wantPath := gomod.TestModulePath(parent.Module.Mod.Path)
		if mod.Module.Mod.Path != wantPath {
			return nil, fmt.Errorf("suite go.mod must declare module %s; found %s", wantPath, mod.Module.Mod.Path)
		}
	}
	parentReplaced := false
	for _, r := range mod.Replace {
		if parent != nil {
			if !AllowsSuiteReplacement(parent, r, "..") {
				if r.Old.Path == parent.Module.Mod.Path {
					return nil, fmt.Errorf("suite go.mod must replace %s with the agreed system at ..", r.Old.Path)
				}
				return nil, fmt.Errorf("suite go.mod replaces %s with %q; use the agreed system at .. or mirror its replacement directory",
					r.Old.Path, r.New.Path)
			}
			parentReplaced = parentReplaced || r.Old.Path == parent.Module.Mod.Path
			continue
		}
		if r.New.Version != "" {
			continue
		}
		if _, inside := gomod.LocalReplacementDir(r.New.Path); !inside {
			return nil, fmt.Errorf("snapshot go.mod replaces %s with local directory %q; Highbay reads only clean replacement paths inside this module",
				r.Old.Path, r.New.Path)
		}
	}
	if parent != nil && !parentReplaced {
		return nil, fmt.Errorf("suite go.mod must declare replace %s => ..", parent.Module.Mod.Path)
	}
	return mod, nil
}

// validatePath enforces the snapshot path rules for one file.
func validatePath(name string) error {
	switch {
	case name == "" || path.IsAbs(name) || strings.Contains(name, `\`) || path.Clean(name) != name:
		return fmt.Errorf("snapshot path %q is not a clean relative path", name)
	case name == ".." || strings.HasPrefix(name, "../"):
		return fmt.Errorf("snapshot path %q leaves the module", name)
	case name == gomod.EvaluatorDir || strings.HasPrefix(name, gomod.EvaluatorDir+"/"):
		return fmt.Errorf("snapshot path %q uses the evaluator's reserved directory", name)
	case name == "go.mod" || name == "go.sum":
		return nil
	case path.Base(name) == "go.mod" || path.Base(name) == "go.sum":
		return fmt.Errorf("snapshot path %q is a nested module file; replacement files come from the module source", name)
	case !strings.HasSuffix(name, ".go"):
		return fmt.Errorf("snapshot path %q is not a .go, go.mod or go.sum file", name)
	}
	return nil
}

// stageSnapshot writes exactly the snapshot's bytes under a fresh,
// compiler-owned directory. Each file is created exclusively, so nothing that
// already exists, such as a symbolic link, is followed or overwritten; no
// host path named by the snapshot is ever read.
func stageSnapshot(dir string, files map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return fmt.Errorf("stage %s: %w", name, err)
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("stage %s: %w", name, err)
		}
		_, writeErr := f.WriteString(files[name])
		if closeErr := f.Close(); writeErr != nil || closeErr != nil {
			return fmt.Errorf("stage %s: %w", name, errors.Join(writeErr, closeErr))
		}
	}
	return nil
}
