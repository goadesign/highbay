// This file exports committed module files from Git objects. It does not use
// checkout filters, working-tree files, submodules, or archive attributes.
package controlplane

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/procgroup"
)

// baselineFile identifies a path, Git mode, and blob in the selected commit.
type baselineFile struct {
	name string
	mode string
	oid  string
}

// exportBaselineModule writes the selected module's committed tree in an
// operation-private directory, reading each file's original Git blob.
func exportBaselineModule(ctx context.Context, repo, prefix, commit, dest string) error {
	files, err := listBaselineFiles(ctx, repo, prefix, commit)
	if err != nil {
		return err
	}
	return exportBaselineFiles(ctx, repo, files, dest)
}

// exportCommitToDir writes the committed source used by Build and checks.
// Submodules remain unpopulated. Checkout attributes cannot change the bytes
// that package discovery and publication use to confirm ownership.
func exportCommitToDir(ctx context.Context, repo, commit, dest string) error {
	entries, err := lsCommittedTreeEntries(ctx, repo, commit, "")
	if err != nil {
		return err
	}
	files := make([]baselineFile, 0, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[name]
		if entry.mode != "160000" {
			files = append(files, baselineFile{name: name, mode: entry.mode, oid: entry.oid})
		}
	}
	return exportBaselineFiles(ctx, repo, files, dest)
}

// exportBaselineFiles materializes the selected Git blobs without interpreting
// them as links or following an exported path outside the snapshot.
func exportBaselineFiles(ctx context.Context, repo string, files []baselineFile, dest string) (retErr error) {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	var input strings.Builder
	for _, file := range files {
		fmt.Fprintln(&input, file.oid)
	}
	cmd := gitread.Command(ctx, repo, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(input.String())
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stderr = stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	reader := bufio.NewReader(out)
	for _, file := range files {
		if err := writeBaselineFile(reader, file, root); err != nil {
			closeErr := out.Close()
			waitErr := cmd.Wait()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return errors.Join(fmt.Errorf("export baseline file %q: %w", file.name, ctxErr), closeErr)
			}
			return errors.Join(fmt.Errorf("export baseline file %q: %w", file.name, err), closeErr, waitErr)
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("read committed baseline files: %w", ctxErr)
		}
		return fmt.Errorf("read committed baseline files: %w: %s", err, stderr.buf.String())
	}
	return nil
}

// releaseExport removes dest, an export that Go commands ran in, after the
// step that ran them returned err. A *procgroup.StopError in err means one of
// those commands' process groups may still use dest: dest is kept, and the
// returned error names it and still holds the StopError for errors.As.
func releaseExport(dest string, err error) error {
	if stuck := (*procgroup.StopError)(nil); errors.As(err, &stuck) {
		return fmt.Errorf("%w; the folder %s is kept because Go commands that used it may still be running", err, dest)
	}
	return errors.Join(err, os.RemoveAll(dest))
}

// listBaselineFiles reads bounded tree metadata and selects paths below prefix.
func listBaselineFiles(ctx context.Context, repo, prefix, commit string) ([]baselineFile, error) {
	args := []string{"ls-tree", "-r", "-z", "--full-tree", commit}
	if prefix != "" {
		prefix = strings.TrimSuffix(prefix, "/") + "/"
		args = append(args, "--", prefix)
	}
	cmd := gitread.Command(ctx, repo, args...)
	out := &cappedBuffer{limit: 16 << 20}
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout, cmd.Stderr = out, stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("list committed baseline files: %w", ctxErr)
		}
		return nil, fmt.Errorf("list committed baseline files: %w: %s", err, stderr.buf.String())
	}
	if out.overflow {
		return nil, errors.New("the selected module exceeds the baseline check's Git tree size limit")
	}
	var result []baselineFile
	for entry := range strings.SplitSeq(strings.TrimSuffix(out.buf.String(), "\x00"), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		name, inside := strings.CutPrefix(name, prefix)
		if !ok || !inside || len(fields) != 3 || !fs.ValidPath(name) || name == "." {
			return nil, errors.New("Git returned an invalid baseline tree entry")
		}
		if fields[1] != "blob" || !commitIDPattern.MatchString(fields[2]) {
			return nil, fmt.Errorf("baseline source %q is not a Git blob; fetch or replace the submodule before running this check", name)
		}
		result = append(result, baselineFile{name: name, mode: fields[0], oid: fields[2]})
	}
	return result, nil
}

// writeBaselineFile reads one announced blob and materializes it without
// following paths outside the private snapshot directory.
func writeBaselineFile(reader *bufio.Reader, file baselineFile, root *os.Root) error {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return err
	}
	fields := strings.Fields(string(line))
	if len(fields) != 3 || fields[0] != file.oid || fields[1] != "blob" {
		return errors.New("the committed Git object is missing or unreadable")
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return errors.New("Git reported an invalid blob size")
	}
	target := filepath.FromSlash(file.name)
	if err := root.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	switch file.mode {
	case "100644", "100755":
		perm := fs.FileMode(0o600)
		if file.mode == "100755" {
			perm = 0o700
		}
		f, err := root.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, reader, size)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	case "120000":
		if size < 1 || size > 4096 {
			return errors.New("Git symlink has an invalid target size")
		}
		link := make([]byte, size)
		if _, err := io.ReadFull(reader, link); err != nil {
			return err
		}
		if err := root.Symlink(string(link), target); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported Git blob mode %s", file.mode)
	}
	if delimiter, err := reader.ReadByte(); err != nil || delimiter != '\n' {
		return errors.New("Git did not terminate the blob")
	}
	return nil
}
