// This file snapshots live source and reads the private check inputs. A
// committed export can use the same input discovery without copying any files.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
)

type (
	// grantCopy is the result of copying one grant: the modules found under
	// the workspace and the manifest bytes as they were read from the live
	// tree.
	grantCopy struct {
		// modules are workspace-relative module directories, in lexical
		// order, such as "." and "eval".
		modules []string
		// manifests maps each copied go.mod and go.sum to the bytes read
		// from its grant-relative path in the live tree.
		manifests map[string][]byte
		// toolRequirements records declarations in copied Go tests. The Go
		// package inventory decides which of these tests the check will run.
		toolRequirements map[string][]checkToolRequirement
		// skipped lists grant-relative paths of entries that are neither
		// regular files, directories nor symlinks (sockets, devices), which a
		// copy cannot reproduce.
		skipped []string
	}

	// grantCopier walks one grant through descriptors it holds and writes the
	// copy. It never follows a symlink and excludes protected entries
	// with the kernel's own name resolution.
	grantCopier struct {
		// ctx bounds the copy by the operation's deadline; the walk checks it
		// before each entry and while reading each file.
		ctx context.Context
		// workspaceRel is the workspace's slash path relative to the grant
		// root, "." when they are the same directory.
		workspaceRel string
		// workspaceID is the verified workspace's identity; a directory at
		// workspaceRel with any other identity was replaced.
		workspaceID fileID
		// manifests records the bytes to compare before publishing live updates.
		manifests map[string][]byte
		// skipped names entries with no regular-file, directory, or symlink copy.
		skipped []string
	}

	// errSourceChanged reports that an entry vanished or was replaced while
	// the copy held its directory, so its identity could not be
	// established. The caller asks the agent to call again.
	errSourceChanged struct {
		// rel is the grant-relative path of the entry.
		rel string
		// err is the failure that revealed the change.
		err error
	}

	// fileID is a file's device and inode.
	fileID struct {
		// dev is the device number.
		dev uint64
		// ino is the inode number.
		ino uint64
	}

	// ctxReader reads from r until ctx ends, so copying a file that keeps
	// growing still stops at the operation's deadline.
	ctxReader struct {
		// ctx bounds the reads.
		ctx context.Context
		// r is the file being copied.
		r io.Reader
	}
)

// openDirFlags open a directory the walk holds without following a link.
const openDirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// errCheckSourceRefused marks source that cannot be checked without reading
// outside the selected copy. A Builder can fix the source and check again.
var errCheckSourceRefused = errors.New("the check source cannot be used")

// copyGrant copies the grant held open as rootFD into dst, which must exist
// and be empty. workspaceRel is the active workspace's slash path inside the
// grant ("." when they are the same directory), workspaceID is the verified
// workspace's identity. It skips .git and .highbay*
// entries, any entry the kernel resolves as the directory's .git or .highbay
// (a case or Unicode alias on a case-insensitive volume), each decided when
// its entry is opened; it copies every other regular file (keeping its mode),
// directory and symlink (with its raw target). It refuses a workspace path
// that no longer resolves to the verified workspace, and stops with ctx's
// error when ctx ends.
func copyGrant(ctx context.Context, rootFD int, workspaceRel string, workspaceID fileID, dst string) (grantCopy, error) {
	c := &grantCopier{
		ctx:          ctx,
		workspaceRel: workspaceRel,
		workspaceID:  workspaceID,
		manifests:    make(map[string][]byte),
	}
	if c.workspaceRel == "." {
		if err := c.requireWorkspace(rootFD, "."); err != nil {
			return grantCopy{}, err
		}
	}
	if err := c.copyDir(rootFD, ".", dst); err != nil {
		return grantCopy{}, err
	}
	inputs, err := readCheckSource(ctx, dst, workspaceRel, c.manifests)
	inputs.skipped = c.skipped
	return inputs, err
}

// Error implements error.
func (e *errSourceChanged) Error() string {
	return fmt.Sprintf("the workspace changed while check_project was copying %s; call check_project again: %v", e.rel, e.err)
}

// Unwrap returns the failure that revealed the change.
func (e *errSourceChanged) Unwrap() error {
	return e.err
}

// copyDir copies every entry of the held directory dirFD (grant-relative
// slash path rel) into the existing directory dst.
func (c *grantCopier) copyDir(dirFD int, rel, dst string) error {
	names, err := readDirNames(dirFD)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", rel, err)
	}
	for _, name := range names {
		if name == ".git" || strings.HasPrefix(name, ".highbay") {
			continue
		}
		if err := c.copyEntry(dirFD, path.Join(rel, name), name, dst); err != nil {
			return err
		}
	}
	return nil
}

// protectedNames are the directories a copy never includes under any name
// the kernel resolves to them.
var protectedNames = []string{".git", ".highbay"}

// copyEntry copies one entry of dirFD unless the kernel currently resolves
// .git or .highbay in dirFD to it.
func (c *grantCopier) copyEntry(dirFD int, rel, name, dst string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	fd, err := openEntry(dirFD, name)
	if err != nil {
		if errors.Is(err, unix.ENOSYS) {
			return err
		}
		return &errSourceChanged{rel: rel, err: err}
	}
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	excluded, err := isProtectedEntry(dirFD, fd)
	if err != nil {
		if errors.Is(err, unix.ENOSYS) {
			return err
		}
		return &errSourceChanged{rel: rel, err: err}
	}
	if excluded {
		return nil
	}
	info, err := f.Stat()
	if err != nil {
		return &errSourceChanged{rel: rel, err: err}
	}
	target := filepath.Join(dst, name)
	switch {
	case info.Mode().IsDir():
		if rel == c.workspaceRel {
			if err := c.requireWorkspace(fd, rel); err != nil {
				return err
			}
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", target, err)
		}
		if err := c.copyDir(fd, rel, target); err != nil {
			return err
		}
		return os.Chmod(target, info.Mode().Perm()|0o700)
	case info.Mode()&fs.ModeSymlink != 0:
		link, err := readlinkAt(dirFD, name)
		if err != nil {
			return &errSourceChanged{rel: rel, err: err}
		}
		return os.Symlink(link, target)
	case info.Mode().IsRegular():
		return c.copyFile(f, rel, target, info.Mode().Perm())
	default:
		c.skipped = append(c.skipped, rel)
		return nil
	}
}

// copyFile copies the already opened live file into private scratch.
func (c *grantCopier) copyFile(f *os.File, rel, target string, perm fs.FileMode) error {
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm|0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", rel, err)
	}
	var w io.Writer = out
	var manifest bytes.Buffer
	name := path.Base(rel)
	isManifest := name == "go.mod" || name == "go.sum"
	if isManifest {
		w = io.MultiWriter(out, &manifest)
	}
	_, copyErr := io.Copy(w, ctxReader{ctx: c.ctx, r: f})
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	if isManifest {
		c.manifests[rel] = manifest.Bytes()
	}
	return nil
}

// requireWorkspace fails with errSourceChanged unless the open directory fd
// at grant-relative rel is the verified workspace.
func (c *grantCopier) requireWorkspace(fd int, rel string) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &errSourceChanged{rel: rel, err: err}
	}
	if (fileID{dev: uint64(st.Dev), ino: st.Ino}) != c.workspaceID {
		return &errSourceChanged{rel: rel, err: errors.New("the workspace directory was replaced")}
	}
	return nil
}

// Read implements io.Reader, failing with ctx's error once ctx ends.
func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// isProtectedEntry reports whether the kernel resolves a protected name
// in dirFD to the open entry entryFD: the same file, or the same stored
// name. A missing protected name excludes nothing. An entry whose stored name
// cannot be read was unlinked while open, which is an error unless the same
// file is already proven.
func isProtectedEntry(dirFD, entryFD int) (bool, error) {
	var entryStat unix.Stat_t
	if err := unix.Fstat(entryFD, &entryStat); err != nil {
		return false, err
	}
	for _, name := range protectedNames {
		rfd, err := openEntry(dirFD, name)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return false, err
		}
		match, err := sameEntry(entryFD, rfd, entryStat)
		err = errors.Join(err, unix.Close(rfd))
		if err != nil || match {
			return match, err
		}
	}
	return false, nil
}

// sameEntry reports whether open descriptors a and b are the same file or
// carry the same kernel-stored name.
func sameEntry(a, b int, aStat unix.Stat_t) (bool, error) {
	var bStat unix.Stat_t
	if err := unix.Fstat(b, &bStat); err != nil {
		return false, err
	}
	if aStat.Dev == bStat.Dev && aStat.Ino == bStat.Ino {
		return true, nil
	}
	aPath, err := abspath.FDPath(a)
	if err != nil {
		return false, err
	}
	bPath, err := abspath.FDPath(b)
	if err != nil {
		return false, err
	}
	return filepath.Base(aPath) == filepath.Base(bPath), nil
}

// readCheckSource discovers modules and tool declarations from the private
// source the Go commands will see. Source symlinks must resolve within this
// tree. A missing in-tree target can remain a broken fixture link.
func readCheckSource(
	ctx context.Context, source, workspace string, manifests map[string][]byte,
) (inputs grantCopy, retErr error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return inputs, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	inputs.manifests = manifests
	inputs.toolRequirements = make(map[string][]checkToolRequirement)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			if err := validateCheckSourceLink(root, name); err != nil {
				return err
			}
		}
		if entry.Name() == "go.mod" {
			if mod, found := checkSourceModule(path.Dir(name), workspace); found {
				inputs.modules = append(inputs.modules, mod)
			}
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return inputs.readCheckToolHints(ctx, root, name)
	})
	slices.Sort(inputs.modules)
	if err != nil {
		return inputs, err
	}
	return inputs, validateCheckModuleReplacements(root, workspace, inputs)
}

// validateCheckModuleReplacements keeps local dependency paths within the
// operation's source. Go still owns syntax errors in the module file.
func validateCheckModuleReplacements(root *os.Root, workspace string, inputs grantCopy) error {
	for _, module := range inputs.modules {
		dir := path.Join(workspace, module)
		name := path.Join(dir, "go.mod")
		data, copied := inputs.manifests[name]
		if !copied {
			var err error
			data, err = root.ReadFile(name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
		}
		manifest, err := modfile.Parse(name, data, nil)
		if err != nil {
			continue
		}
		for _, replacement := range manifest.Replace {
			if replacement.New.Version != "" {
				continue
			}
			destination := replacement.New.Path
			if filepath.IsAbs(destination) || !filepath.IsLocal(filepath.Join(dir, destination)) {
				return fmt.Errorf("%w: %s: local replacement for %s points outside the check source", errCheckSourceRefused, name, replacement.Old.Path)
			}
		}
	}
	return nil
}

// validateCheckSourceLink refuses links that can bring live files into a check.
func validateCheckSourceLink(root *os.Root, name string) error {
	target, err := root.Readlink(name)
	if err != nil {
		return err
	}
	if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) {
		return fmt.Errorf("%w: symbolic link %q points outside the check source", errCheckSourceRefused, name)
	}
	if _, err := root.Stat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: resolve symbolic link %q inside the check source: %w", errCheckSourceRefused, name, err)
	}
	return nil
}

// checkSourceModule finds the module path relative to the checked workspace.
func checkSourceModule(dir, workspace string) (string, bool) {
	if dir == workspace {
		return ".", true
	}
	if workspace != "." {
		var inside bool
		dir, inside = strings.CutPrefix(dir, workspace+"/")
		if !inside {
			return "", false
		}
	}
	for part := range strings.SplitSeq(dir, "/") {
		if part == "testdata" || part == "vendor" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return "", false
		}
	}
	return dir, true
}

// readCheckToolHints scans Go test files for commands the tests require.
func (inputs *grantCopy) readCheckToolHints(ctx context.Context, root *os.Root, name string) error {
	if !strings.HasSuffix(name, "_test.go") {
		return nil
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	var hint checkToolHint
	_, err = io.Copy(&hint, ctxReader{ctx: ctx, r: file})
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if hint.found {
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		if tools := checkToolRequirements(name, data); len(tools) > 0 {
			inputs.toolRequirements[name] = tools
		}
	}
	return nil
}

// readDirNames returns the stored names in the held directory dirFD, sorted.
func readDirNames(dirFD int) ([]string, error) {
	dup, err := unix.Dup(dirFD)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(dup), "dir")
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// readlinkAt returns the raw target of the symlink name in dirFD.
func readlinkAt(dirFD int, name string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dirFD, name, buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}
