// This file writes a build's agreed design into the builder's module while
// preserving files outside the design snapshot's ownership.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"golang.org/x/sys/unix"
)

// writeBuildDesign synchronizes only the non-test Go files included by the
// design walk. The caller holds the builder turn and the opened module for
// the entire generation. Files are replaced atomically, without following
// links or modifying hard-linked aliases. A failure can leave an already
// written part of the agreed design; calling again finishes the same work.
// Test files, testdata, nested modules and other excluded files are retained.
func writeBuildDesign(ctx context.Context, root *os.Root, design map[string]string, entryDir string) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	for name := range design {
		if !validScopedProvenancePath(name, entryDir) {
			return fmt.Errorf("saved design file %q is outside the design walk", name)
		}
	}
	current, err := designeval.ReadDesignFilesFromRoot(root.Name(), root, entryDir)
	if err != nil {
		return err
	}
	authoredExtra, _, err := designeval.ReadSystemDesignFromRoot(root, "design")
	if err != nil {
		return err
	}
	if current == nil && len(authoredExtra) > 0 {
		current = make(map[string]string, len(authoredExtra))
	}
	for rel, content := range authoredExtra {
		if entryDir == "design" && strings.HasPrefix(rel, "design/") || !validProvenancePath(rel) {
			continue
		}
		current[rel] = content
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	base := int(dir.Fd())
	for _, name := range slices.Sorted(maps.Keys(design)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		desired := design[name]
		if existing, found := current[name]; found {
			if strings.HasSuffix(name, ".md") {
				carried, carryErr := designversion.CarryGeneratedMarkdown(desired, existing)
				if carryErr != nil {
					return fmt.Errorf("preserve generated sections in %s: %w", name, carryErr)
				}
				desired = carried
			}
			if existing == desired {
				continue
			}
		}
		parent, err := openBuildDesignParent(base, path.Dir(name))
		if err != nil {
			return fmt.Errorf("open agreed design directory for %s: %w", name, err)
		}
		_, exists, readErr := readAtNoFollow(parent, path.Base(name))
		if readErr != nil {
			return errors.Join(readErr, unix.Close(parent))
		}
		_, writeErr := writeAtomic(parent, path.Base(name), []byte(desired), !exists)
		if err := errors.Join(writeErr, unix.Close(parent)); err != nil {
			return fmt.Errorf("write agreed design file %s: %w", name, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(current)) {
		if _, kept := design[name]; kept {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		parent, err := openDirAt(base, path.Dir(name))
		if err != nil {
			return fmt.Errorf("open obsolete design directory for %s: %w", name, err)
		}
		_, exists, readErr := readAtNoFollow(parent, path.Base(name))
		if readErr != nil {
			return errors.Join(readErr, unix.Close(parent))
		}
		if exists {
			if err := unix.Unlinkat(parent, path.Base(name), 0); err != nil {
				return errors.Join(fmt.Errorf("remove obsolete design file %s: %w", name, err), unix.Close(parent))
			}
		}
		if err := unix.Close(parent); err != nil {
			return err
		}
	}
	return nil
}

// writeDesignAssets materializes the root package's selected embeds from
// their original source. The caller holds an isolated draft or build tree.
func writeDesignAssets(
	ctx context.Context, root *os.Root, design map[string]string, source designeval.ModuleSource, entryDir string,
) (retErr error) {
	names, err := designeval.EmbeddedDesignPaths(ctx, design, source, entryDir)
	if err != nil || len(names) == 0 {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeDesignAsset(int(dir.Fd()), source, name, ""); err != nil {
			return fmt.Errorf("write embedded design file %s: %w", name, err)
		}
	}
	return nil
}

// removeUnagreedBuildEmbeds keeps a staged wildcard from including a file
// the agreement never saw. Only former design inputs can be removed here.
func removeUnagreedBuildEmbeds(
	ctx context.Context, root *os.Root, design map[string]string,
	agreement designeval.ModuleSource, previous []string, entryDir string,
) error {
	agreed, err := designeval.EmbeddedDesignPaths(ctx, design, agreement, entryDir)
	if err != nil {
		return err
	}
	actual, err := designeval.EmbeddedDesignPaths(ctx, design, designeval.SourceFromRoot(root), entryDir)
	if err != nil {
		return err
	}
	for _, name := range actual {
		if _, kept := slices.BinarySearch(agreed, name); kept {
			continue
		}
		if _, owned := slices.BinarySearch(previous, name); !owned {
			return fmt.Errorf("the project would embed %s, which was outside the agreed design. Ask the Architect to include it or narrow the embed pattern, then agree the revision", name)
		}
		if err := writeUpdatedDraftFile(root, name, "", absentDesignVersion); err != nil {
			return fmt.Errorf("remove the old embedded design file %s from the staged build: %w", name, err)
		}
	}
	return nil
}

// writeDesignAsset keeps an asset from overwriting a link or special file.
// A digest binds a transfer from a working folder to the compared file.
func writeDesignAsset(base int, source designeval.ModuleSource, name, digest string) (retErr error) {
	parent, err := openBuildDesignParent(base, path.Dir(name))
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(parent)) }()
	var stat unix.Stat_t
	basename := path.Base(name)
	err = unix.Fstatat(parent, basename, &stat, unix.AT_SYMLINK_NOFOLLOW)
	create := errors.Is(err, unix.ENOENT)
	if err != nil && !create {
		return err
	}
	if !create && stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("expected a regular file")
	}
	input, err := source.OpenFile(name)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, input.Close()) }()
	var reader io.Reader = input
	if digest != "" {
		reader = &checkedAssetReader{source: input, digest: digest, hash: sha256.New()}
	}
	_, err = writeAtomicReader(parent, basename, reader, create)
	return err
}

// checkedAssetReader refuses a changed working file before the writer renames
// its temporary copy. The destination therefore stays at the compared version.
type checkedAssetReader struct {
	source io.Reader
	digest string
	hash   hash.Hash
}

func (r *checkedAssetReader) Read(buffer []byte) (int, error) {
	n, err := r.source.Read(buffer)
	if _, hashErr := r.hash.Write(buffer[:n]); hashErr != nil {
		return n, hashErr
	}
	if errors.Is(err, io.EOF) && hex.EncodeToString(r.hash.Sum(nil)) != r.digest {
		return n, errors.New("the project embedded file changed while it was being copied; call update_draft again")
	}
	return n, err
}

// openBuildDesignParent creates missing design directories through held,
// no-follow descriptors. A nested module owns its contents independently of
// the agreed design, so an existing go.mod below design refuses the write.
// The caller owns the returned descriptor; base is left open.
func openBuildDesignParent(base int, rel string) (int, error) {
	fd, err := openDirAt(base, ".")
	if err != nil {
		return -1, err
	}
	for i, part := range strings.Split(rel, "/") {
		next, err := unix.Openat(fd, part, openDirFlags, 0)
		if errors.Is(err, unix.ENOENT) {
			if err := unix.Mkdirat(fd, part, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				return -1, errors.Join(err, unix.Close(fd))
			}
			next, err = unix.Openat(fd, part, openDirFlags, 0)
		}
		if err := errors.Join(err, unix.Close(fd)); err != nil {
			return -1, errors.Join(err, closeFD(next))
		}
		fd = next
		if i > 0 {
			var info unix.Stat_t
			err := unix.Fstatat(fd, "go.mod", &info, unix.AT_SYMLINK_NOFOLLOW)
			if err == nil {
				return -1, errors.Join(fmt.Errorf("%s is a nested module; its files are outside the agreed design", rel), unix.Close(fd))
			}
			if !errors.Is(err, unix.ENOENT) {
				return -1, errors.Join(err, unix.Close(fd))
			}
		}
	}
	return fd, nil
}
