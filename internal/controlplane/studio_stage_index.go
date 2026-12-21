// This file commits the staged build source through a private Git index.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/gitread"
)

// buildTreeEntry records the index data for one staged file.
type buildTreeEntry struct {
	// path is the name relative to the repository root, including any module prefix.
	path string
	// mode is Git's regular, executable, or symbolic link mode.
	mode string
}

// gitHashPathEscapes keeps an arbitrary filesystem path on one C-quoted line
// for Git hash-object --stdin-paths.
var gitHashPathEscapes = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\r", "\\r", "\n", "\\n")

// commitStagedModuleTree replaces the selected module in baseCommit with the
// staged files and creates a child commit using a private Git index. baseCommit
// is a full object ID and prefix ends in a slash or is empty at the root. One
// Git process hashes the staged bytes and one applies the index entries. The
// real index, working tree and refs stay untouched.
func commitStagedModuleTree(
	ctx context.Context,
	repo, prefix, baseCommit, stageModuleDir, indexPath, message string,
) (_ string, retErr error) {
	if _, err := runBuildTreeGit(ctx, repo, indexPath, nil, "read-tree", baseCommit); err != nil {
		return "", err
	}
	lsOut, err := runBuildTreeGit(ctx, repo, indexPath, nil, "ls-files", "-z")
	if err != nil {
		return "", err
	}
	removed := make(map[string]struct{})
	for entry := range strings.SplitSeq(lsOut, "\x00") {
		if entry != "" && strings.HasPrefix(entry, prefix) {
			removed[entry] = struct{}{}
		}
	}

	// Git hashes regular files where they already live. A link's target text
	// becomes a private input file so Git never follows the link.
	var linkDir string
	defer func() {
		if linkDir != "" {
			if err := os.RemoveAll(linkDir); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove temporary link contents: %w", buildTreeCause(err)))
			}
		}
	}()
	var paths strings.Builder
	var entries []buildTreeEntry
	walkErr := filepath.WalkDir(stageModuleDir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".highbay") || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(stageModuleDir, full)
		if err != nil {
			return errors.New("a staged file could not be located in the module")
		}
		entry := buildTreeEntry{path: prefix + filepath.ToSlash(rel)}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return err
			}
			if linkDir == "" {
				linkDir, err = os.MkdirTemp(filepath.Dir(indexPath), "build-links-")
				if err != nil {
					return err
				}
			}
			full = filepath.Join(linkDir, strconv.Itoa(len(entries)))
			if err := os.WriteFile(full, []byte(target), 0o600); err != nil {
				return err
			}
			entry.mode = "120000"
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			entry.mode = "100644"
			if info.Mode()&0o111 != 0 {
				entry.mode = "100755"
			}
		default:
			return nil
		}
		paths.WriteByte('"')
		paths.WriteString(gitHashPathEscapes.Replace(full))
		paths.WriteString("\"\n")
		entries = append(entries, entry)
		delete(removed, entry.path)
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("read staged build source files: %w", buildTreeCause(walkErr))
	}

	// Apply removals first so a file can replace a directory or vice versa.
	var update strings.Builder
	zeroOID := strings.Repeat("0", len(baseCommit))
	for name := range removed {
		fmt.Fprintf(&update, "0 %s\t%s\x00", zeroOID, name)
	}
	if len(entries) > 0 {
		blobs, err := runBuildTreeGit(ctx, repo, indexPath, strings.NewReader(paths.String()),
			"hash-object", "-w", "--no-filters", "--stdin-paths")
		if err != nil {
			return "", err
		}
		ids := strings.Fields(blobs)
		if len(ids) != len(entries) {
			return "", fmt.Errorf("Git returned %d blob IDs for %d staged build files", len(ids), len(entries))
		}
		for i, entry := range entries {
			fmt.Fprintf(&update, "%s %s\t%s\x00", entry.mode, ids[i], entry.path)
		}
	}
	if update.Len() > 0 {
		if _, err := runBuildTreeGit(ctx, repo, indexPath, strings.NewReader(update.String()),
			"update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	treeOID, err := runBuildTreeGit(ctx, repo, indexPath, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return runBuildTreeGit(ctx, repo, indexPath, nil,
		"commit-tree", "--no-gpg-sign", treeOID, "-p", baseCommit, "-m", message)
}

// runBuildTreeGit applies plumbing operations to the private build index and
// reads stdout separately. Git's diagnostics may include private paths.
func runBuildTreeGit(ctx context.Context, repo, index string, stdin io.Reader, args ...string) (string, error) {
	cmd := gitread.Command(ctx, repo, args...)
	cmd.Env = append(cmd.Env,
		"GIT_INDEX_FILE="+index,
		"GIT_AUTHOR_NAME=Highbay", "GIT_AUTHOR_EMAIL=highbay@example.com",
		"GIT_COMMITTER_NAME=Highbay", "GIT_COMMITTER_EMAIL=highbay@example.com",
	)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	if cause := ctx.Err(); cause != nil {
		return "", fmt.Errorf("prepare the build source tree: %w", cause)
	}
	if err != nil {
		return "", fmt.Errorf("Git %s failed while preparing the build source tree: %w", args[0], buildTreeCause(err))
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// buildTreeCause keeps a filesystem failure's cause without its private path.
func buildTreeCause(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}
