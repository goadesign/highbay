// This file writes a set of design files to an operation's temporary Git index.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/gitread"
)

// writeDesignIndex hashes exact source bytes in one batch and adds their
// regular-file entries to the temporary index in one update. It uses numbered
// scratch files so a project path cannot change the hash input list or filters.
func writeDesignIndex(
	ctx context.Context, repo, index string, names []string, open func(string) (io.ReadCloser, error),
) error {
	gitDir, err := runGitRead(ctx, repo, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return fmt.Errorf("resolve design repository for indexing: %w", err)
	}
	dir := filepath.Dir(index)
	var paths strings.Builder
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stage design file %q: %w", name, err)
		}
		in, err := open(name)
		if err != nil {
			return fmt.Errorf("open design file %q for indexing: %w", name, err)
		}
		number := strconv.Itoa(i)
		if err := stageDesignIndexFile(ctx, filepath.Join(dir, number), in); err != nil {
			return fmt.Errorf("stage design file %q: %w", name, err)
		}
		paths.WriteString(number)
		paths.WriteByte('\n')
	}
	gitDirOpt := "--git-dir=" + strings.TrimSuffix(string(gitDir), "\n")
	command := gitread.Command(ctx, dir, gitDirOpt, "hash-object", "-w", "--no-filters", "--stdin-paths")
	command.Stdin = strings.NewReader(paths.String())
	out, err := command.CombinedOutput()
	if err != nil {
		if cause := ctx.Err(); cause != nil {
			return fmt.Errorf("hash %d design files: %w", len(names), cause)
		}
		return fmt.Errorf("hash %d design files: %w (%s)", len(names), err, strings.TrimSpace(string(out)))
	}
	ids := strings.Fields(string(out))
	if len(ids) != len(names) {
		return fmt.Errorf("Git returned %d blob IDs for %d design files", len(ids), len(names))
	}
	var entries strings.Builder
	for i, name := range names {
		fmt.Fprintf(&entries, "100644 %s\t%s\x00", ids[i], name)
	}
	_, err = runGitPlumbingWithStdin(ctx, repo, index, []byte(entries.String()), "update-index", "-z", "--index-info")
	return err
}

// stageDesignIndexFile streams a blob to its private scratch file and closes
// both ends before the batch hash starts.
func stageDesignIndexFile(ctx context.Context, name string, in io.ReadCloser) (retErr error) {
	defer func() { retErr = errors.Join(retErr, in.Close()) }()
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, ctxReader{ctx: ctx, r: in})
	return errors.Join(err, out.Close())
}
