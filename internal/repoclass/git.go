// This file provides bounded, read-only Git tree and status queries for
// repository classification.
package repoclass

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/gitread"
)

type (
	// gitEntry represents one committed entry inside HEAD under the inspected prefix.
	gitEntry struct {
		// RelPath is slash-separated relative to the inspected module directory.
		RelPath string
		// Mode is the raw Git tree mode ("100644", "100755", "120000", "160000").
		Mode string
		// ObjectID is the 40-hex Git blob object ID.
		ObjectID string
	}

	// gitSnapshot holds the committed tree facts read from HEAD.
	gitSnapshot struct {
		// GitRoot is the physical path of the enclosing Git repository root.
		GitRoot string
		// Prefix is the slash-separated relative path of the inspected folder
		// beneath GitRoot (empty at repo root).
		Prefix string
		// Baseline captures repo, HEAD, and working-tree dirtiness facts.
		Baseline GitBaseline
		// Entries holds committed entries under Prefix bounded by Limits.
		Entries []gitEntry
		// ScanComplete is true when ls-tree stayed within Limits.MaxEntries and
		// Limits.MaxDepth.
		ScanComplete bool
		// IncompleteAt names the first relative path exceeding Limits.
		IncompleteAt string
		// AncestorGoWorks holds committed go.work and go.work.sum entries
		// above Prefix, including non-regular entries that still block adoption.
		AncestorGoWorks []gitEntry
		// AncestorGoModDir is the physical directory of the nearest ancestor
		// inside GitRoot holding a committed go.mod, or empty if none exists.
		AncestorGoModDir string
		// AncestorGoModFile is the Git-root-relative path if that manifest is regular.
		AncestorGoModFile string
	}
)

// probeGit checks whether physDir lies inside a Git repository, resolves HEAD,
// lists committed entries under physDir's prefix when HEAD exists, checks
// ancestor go.work files up to the Git root, and inspects working-tree dirt.
func probeGit(ctx context.Context, physDir string, limits Limits) (gitSnapshot, error) {
	topRaw, ok, err := gitStdout(ctx, physDir, limits.GitTimeout, "rev-parse", "--show-toplevel")
	if err != nil {
		return gitSnapshot{}, err
	}
	if !ok {
		return gitSnapshot{ScanComplete: true}, nil
	}
	gitRoot, err := abspath.Stored(strings.TrimSpace(topRaw))
	if err != nil {
		return gitSnapshot{}, fmt.Errorf("resolve git root %q: %w", strings.TrimSpace(topRaw), err)
	}
	rel, err := filepath.Rel(gitRoot, physDir)
	if err != nil {
		return gitSnapshot{}, fmt.Errorf("resolve relative path inside git root %s: %w", gitRoot, err)
	}
	prefix := ""
	if rel != "." {
		prefix = filepath.ToSlash(rel)
	}

	snap := gitSnapshot{
		GitRoot:      gitRoot,
		Prefix:       prefix,
		Baseline:     GitBaseline{HasRepo: true},
		ScanComplete: true,
	}

	headRaw, hasHead, err := gitStdout(ctx, gitRoot, limits.GitTimeout, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return gitSnapshot{}, err
	}
	if !hasHead {
		if prefix == "" {
			snap.Baseline.Dirty, err = unbornIndexHasChanges(ctx, gitRoot, limits.GitTimeout)
			if err != nil {
				return gitSnapshot{}, err
			}
		}
		return snap, nil
	}
	snap.Baseline.HasHead = true
	snap.Baseline.HeadCommit = strings.TrimSpace(headRaw)

	// Check working-tree dirtiness across the repository and specifically for
	// an uncommitted or modified go.mod at the inspected directory.
	statusOut, statusOK, err := gitStdout(ctx, gitRoot, limits.GitTimeout, "status", "--porcelain", "-z", "--branch",
		"--no-renames", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return gitSnapshot{}, err
	}
	if !statusOK {
		return gitSnapshot{}, fmt.Errorf("git status failed in %s, cannot determine whether the working tree is clean", gitRoot)
	}
	if len(statusOut) > 0 {
		for rec := range strings.SplitSeq(statusOut, "\x00") {
			if header, ok := strings.CutPrefix(rec, "## "); ok {
				branch, _, _ := strings.Cut(header, "...")
				if branch != "HEAD (no branch)" {
					snap.Baseline.Branch = branch
				}
				continue
			}
			if len(rec) < 4 {
				continue
			}
			snap.Baseline.Dirty = true
			// Porcelain -z format: "XY <path>".
			p := rec[3:]
			if prefix != "" {
				var inside bool
				p, inside = strings.CutPrefix(p, prefix+"/")
				if !inside {
					continue
				}
			}
			snap.Baseline.ChangedPaths = append(snap.Baseline.ChangedPaths, p)
			if p == "go.mod" {
				snap.Baseline.UncommittedGoMod = true
			}
		}
	}

	// Check ancestor directories up to GitRoot for committed go.work, go.work.sum,
	// and enclosing go.mod files in one bounded ls-tree call.
	if prefix != "" {
		ancDirs := gitAncestorDirs(prefix)
		ancChecks := make([]string, 0, len(ancDirs)*3)
		for _, anc := range ancDirs {
			if anc == "" {
				ancChecks = append(ancChecks, "go.work", "go.work.sum", "go.mod")
			} else {
				ancChecks = append(ancChecks, anc+"/go.work", anc+"/go.work.sum", anc+"/go.mod")
			}
		}
		if len(ancChecks) > 0 {
			args := append([]string{"ls-tree", "-z", snap.Baseline.HeadCommit, "--"}, ancChecks...)
			ancOut, ancOK, ancErr := gitStdout(ctx, gitRoot, limits.GitTimeout, args...)
			if ancErr != nil {
				return gitSnapshot{}, ancErr
			}
			if ancOK {
				ancGoModDirs := make(map[string]gitEntry)
				for _, entry := range parseLsTreeZ(ancOut) {
					base := path.Base(entry.RelPath)
					if base == "go.mod" {
						d := path.Dir(entry.RelPath)
						if d == "." {
							d = ""
						}
						ancGoModDirs[d] = entry
						continue
					}
					snap.AncestorGoWorks = append(snap.AncestorGoWorks, entry)
				}
				for _, anc := range ancDirs {
					if entry, found := ancGoModDirs[anc]; found {
						if entry.regular() {
							snap.AncestorGoModFile = entry.RelPath
						}
						if anc == "" {
							snap.AncestorGoModDir = gitRoot
						} else {
							snap.AncestorGoModDir = filepath.Join(gitRoot, filepath.FromSlash(anc))
						}
						break
					}
				}
			}
		}
	}

	// List committed entries under prefix, bounded by limits.MaxEntries.
	lsArgs := []string{"ls-tree", "-r", "-z", snap.Baseline.HeadCommit}
	if prefix != "" {
		lsArgs = append(lsArgs, "--", prefix)
	}
	lsOut, lsOK, err := gitStdout(ctx, gitRoot, limits.GitTimeout, lsArgs...)
	if err != nil {
		return gitSnapshot{}, err
	}
	if !lsOK {
		return snap, nil
	}
	rawEntries := parseLsTreeZ(lsOut)
	prefixSlash := ""
	if prefix != "" {
		prefixSlash = prefix + "/"
	}
	for _, e := range rawEntries {
		relPath := e.RelPath
		if prefixSlash != "" {
			if !strings.HasPrefix(relPath, prefixSlash) {
				continue
			}
			relPath = strings.TrimPrefix(relPath, prefixSlash)
		}
		if shouldSkipRelPath(relPath) {
			continue
		}
		if depthOfRelPath(relPath) > limits.MaxDepth {
			snap.ScanComplete = false
			if snap.IncompleteAt == "" {
				snap.IncompleteAt = relPath
			}
			continue
		}
		if len(snap.Entries) >= limits.MaxEntries {
			snap.ScanComplete = false
			if snap.IncompleteAt == "" {
				snap.IncompleteAt = relPath
			}
			break
		}
		e.RelPath = relPath
		snap.Entries = append(snap.Entries, e)
	}
	return snap, nil
}

// unbornIndexHasChanges detects staged paths before the first commit without
// reading the working tree or treating the person's untracked notes as edits.
func unbornIndexHasChanges(ctx context.Context, gitRoot string, timeout time.Duration) (bool, error) {
	gitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := gitread.Command(gitCtx, gitRoot,
		"diff", "--cached", "--quiet", "--ignore-submodules=none", "--no-ext-diff", "--no-textconv", "--").CombinedOutput()
	if err == nil {
		return false, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return true, nil
	}
	return false, fmt.Errorf("inspect staged files before the first commit: %w (%s)", err, out)
}

// readGitBlobs reads the requested regular Git blob objects in one batched
// `git cat-file --batch` call. Full-read blobs exceeding maxBytes are skipped
// and recorded in oversized; headerOnly blobs read only up to headerBytes so
// large generated files can still be checked for generated headers without
// failing the scan.
func readGitBlobs(
	ctx context.Context, gitRoot string, timeout time.Duration,
	objectIDs []string, maxBytes int64, headerOnly map[string]bool, headerBytes int64,
) (blobs map[string][]byte, oversized map[string]bool, err error) {
	blobs = make(map[string][]byte, len(objectIDs))
	oversized = make(map[string]bool)
	if len(objectIDs) == 0 {
		return blobs, oversized, nil
	}

	// Deduplicate requested object IDs in stable order.
	seen := make(map[string]bool, len(objectIDs))
	unique := make([]string, 0, len(objectIDs))
	for _, id := range objectIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}

	gitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := gitread.Command(gitCtx, gitRoot, "cat-file", "--batch")
	var stdin bytes.Buffer
	for _, id := range unique {
		stdin.WriteString(id)
		stdin.WriteByte('\n')
	}
	cmd.Stdin = &stdin
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open git cat-file stdout: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start git cat-file: %w", err)
	}

	reader := bufio.NewReader(stdoutPipe)
	var parseErr error
	for _, requested := range unique {
		header, err := reader.ReadString('\n')
		if err != nil {
			parseErr = fmt.Errorf("read git blob header for %s: %w", requested, err)
			break
		}
		fields := strings.Fields(strings.TrimSpace(header))
		if len(fields) < 2 || fields[1] == "missing" {
			continue
		}
		if len(fields) < 3 {
			parseErr = fmt.Errorf("unexpected git cat-file header %q", strings.TrimSpace(header))
			break
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			parseErr = fmt.Errorf("parse git blob size in %q: %w", strings.TrimSpace(header), err)
			break
		}
		if headerOnly[fields[0]] {
			keep := min(size, headerBytes)
			data := make([]byte, keep)
			if _, err := io.ReadFull(reader, data); err != nil {
				parseErr = fmt.Errorf("read git blob header prefix %s: %w", fields[0], err)
				break
			}
			if _, err := io.CopyN(io.Discard, reader, size-keep+1); err != nil {
				parseErr = fmt.Errorf("skip git blob remainder %s: %w", fields[0], err)
				break
			}
			blobs[fields[0]] = data
			continue
		}
		if size > maxBytes {
			oversized[fields[0]] = true
			if _, err := io.CopyN(io.Discard, reader, size+1); err != nil {
				parseErr = fmt.Errorf("skip oversized git blob %s: %w", fields[0], err)
				break
			}
			continue
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(reader, data); err != nil {
			parseErr = fmt.Errorf("read git blob %s: %w", fields[0], err)
			break
		}
		// Consume the trailing newline git cat-file writes after each object.
		if _, err := reader.ReadByte(); err != nil {
			parseErr = fmt.Errorf("read git blob delimiter for %s: %w", fields[0], err)
			break
		}
		blobs[fields[0]] = data
	}

	waitErr := cmd.Wait()
	if gitCtx.Err() != nil {
		return nil, nil, fmt.Errorf("git cat-file --batch: %w", gitCtx.Err())
	}
	if parseErr != nil {
		return nil, nil, parseErr
	}
	if waitErr != nil {
		return nil, nil, fmt.Errorf("git cat-file --batch: %w (%s)", waitErr, strings.TrimSpace(stderr.String()))
	}
	return blobs, oversized, nil
}

// gitStdout runs a single read-only Git command, returning (output, true, nil)
// on exit 0, ("", false, nil) on a normal non-zero Git probe result, or an
// error on timeout, cancellation, or missing git binary.
func gitStdout(
	ctx context.Context, dir string, timeout time.Duration, args ...string,
) (string, bool, error) {
	gitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := gitread.Command(gitCtx, dir, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), true, nil
	}
	if gitCtx.Err() != nil {
		return "", false, fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), dir, gitCtx.Err())
	}
	if strings.Contains(stderr.String(), "unknown option: --no-lazy-fetch") {
		return "", false, errors.New("Highbay needs Git 2.45 or newer (for --no-lazy-fetch, so its reads never download objects)")
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return "", false, nil
	}
	return "", false, fmt.Errorf("run git %s in %s: %w", strings.Join(args, " "), dir, err)
}

// parseLsTreeZ decodes NUL-delimited `git ls-tree -z` records into gitEntry values.
func parseLsTreeZ(raw string) []gitEntry {
	if raw == "" {
		return nil
	}
	records := strings.Split(raw, "\x00")
	entries := make([]gitEntry, 0, len(records))
	for _, rec := range records {
		if rec == "" {
			continue
		}
		meta, relPath, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		parts := strings.Fields(meta)
		if len(parts) < 3 {
			continue
		}
		entries = append(entries, gitEntry{
			RelPath:  path.Clean(relPath),
			Mode:     parts[0],
			ObjectID: parts[2],
		})
	}
	return entries
}

// gitAncestorDirs returns ancestor directories strictly above prefix up to the
// repository root (represented as "").
func gitAncestorDirs(prefix string) []string {
	clean := path.Clean(strings.Trim(prefix, "/"))
	if clean == "" || clean == "." {
		return nil
	}
	var out []string
	for cur := path.Dir(clean); ; cur = path.Dir(cur) {
		if cur == "." || cur == "/" || cur == "" {
			out = append(out, "")
			break
		}
		out = append(out, cur)
	}
	return out
}

// regular reports whether Git holds an ordinary file rather than a symlink or submodule.
func (entry gitEntry) regular() bool {
	return entry.Mode == "100644" || entry.Mode == "100755"
}
