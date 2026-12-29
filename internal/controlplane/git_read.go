// This file reads committed files from the project's git repository without
// running anything the repository could configure: the read-only queries the
// verification plan uses to learn a commit's test layout.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
)

type (
	// cappedBuffer collects one git query's output stream, failing the query
	// once the stream exceeds limit bytes.
	cappedBuffer struct {
		// buf holds the bytes written so far, never more than limit.
		buf bytes.Buffer
		// limit is the most bytes the stream may carry.
		limit int
		// overflow reports that the stream exceeded limit.
		overflow bool
	}

	// gitEntryKind is what a committed path is.
	gitEntryKind int

	// committedTreeEntry records the Git mode and object ID of a listed path.
	committedTreeEntry struct {
		// mode is the 6-digit Git tree mode (for example "100644" or "100755").
		mode string
		// oid identifies the object listed for the path.
		oid string
	}

	// committedLeaf is one exactly named path of a commit with its object size.
	committedLeaf struct {
		committedTreeEntry
		// size is the object's byte size, or -1 for a directory or submodule.
		size int64
	}
)

// errNoRepository is resolveStarterRepo's error for a folder outside any git
// repository.
var errNoRepository = errors.New("not inside a git repository")

// errGitReadOutputLimit marks a read whose standard output could not fit in memory.
var errGitReadOutputLimit = errors.New("printed more output than a layout read allows")

// worktreeStatusArgs includes untracked files and submodule edits even when
// the project's Git settings hide them from ordinary status.
var worktreeStatusArgs = []string{
	"status", "--porcelain", "-z", "--untracked-files=all", "--ignore-submodules=none",
}

const (
	// layoutReadTimeout bounds all the git queries one verification plan or
	// live start makes together, so an unresponsive repository is refused
	// with an error instead of holding the call.
	layoutReadTimeout = 30 * time.Second
	// gitReadMaxOutput bounds the stdout of each git query. The largest is a
	// committed go.mod file; a larger one fails the query.
	gitReadMaxOutput = 1 << 20
	// gitReadMaxStderr bounds the stderr of each git query, which a failed
	// query's error message quotes.
	gitReadMaxStderr = 4 << 10

	// gitMissing is a path the commit does not have.
	gitMissing gitEntryKind = iota
	// gitRegularFile is a committed regular file (mode 100644 or 100755).
	gitRegularFile
	// gitTree is a committed directory.
	gitTree
	// gitOther is anything else at the path: a link, a submodule.
	gitOther
)

// regular reports whether the entry can supply file contents.
func (e committedTreeEntry) regular() bool {
	return e.mode == "100644" || e.mode == "100755"
}

// Write appends p, or records the overflow and fails when p would take the
// stream past limit, so the git command stops instead of producing output
// nobody will read.
func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.limit {
		c.overflow = true
		return 0, errors.New("output limit exceeded")
	}
	return c.buf.Write(p)
}

// resolveStarterRepo resolves dir to its physical path and asks git for its
// repository root and its slash-separated prefix within that repository, such
// as "services/shop/" or "" at the root. A dir outside any git repository is
// errNoRepository.
func resolveStarterRepo(ctx context.Context, dir string) (repoRoot, prefix string, err error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", "", fmt.Errorf("read project %s: %w", dir, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("project %s is not a directory", dir)
	}
	// Resolve from the working directory without cleaning parent components
	// before following symlinks: alias/.. must name the linked directory's parent.
	projectRoot, err := abspath.Eval(dir)
	if err != nil {
		return "", "", fmt.Errorf("resolve project %s: %w", dir, err)
	}
	topOut, err := runGitRead(ctx, projectRoot, "rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return "", "", fmt.Errorf("project %s: %w", dir, errNoRepository)
		}
		return "", "", fmt.Errorf("project %s: find its git repository: %w", dir, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(topOut), "\n"), "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("project %s: git rev-parse printed %q, want the repository root and prefix", dir, topOut)
	}
	return lines[0], lines[1], nil
}

// emptyGitTree returns the empty tree ID in the repository's object format.
func emptyGitTree(ctx context.Context, repo string) (string, error) {
	out, err := runGitRead(ctx, repo, "hash-object", "-t", "tree", "--stdin")
	return strings.TrimSuffix(string(out), "\n"), err
}

// commitExists reports whether repoRoot holds commit. git rev-parse --verify
// --quiet exits 1, printing nothing, only when the commit is missing; any
// other failure is an error.
func commitExists(ctx context.Context, repoRoot, commit string) (bool, error) {
	_, err := runGitRead(ctx, repoRoot, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// savedCommitInHistory reports whether tip contains commit. Both come from
// saved records, so repoRoot may no longer hold them. A missing commit is not
// contained.
func savedCommitInHistory(ctx context.Context, repoRoot, commit, tip string) (bool, error) {
	for _, saved := range []string{commit, tip} {
		exists, err := commitExists(ctx, repoRoot, saved)
		if err != nil || !exists {
			return false, err
		}
	}
	return buildCommitInHistory(ctx, repoRoot, commit, tip)
}

// mergeBaseCommit returns a best common ancestor of a and b in repoRoot.
// git merge-base exits 1, printing nothing, only when the commits share no
// common ancestor; any other failure is an error.
func mergeBaseCommit(ctx context.Context, repoRoot, a, b string) (base string, found bool, err error) {
	out, err := runGitRead(ctx, repoRoot, "merge-base", a, b)
	if err == nil {
		base = strings.TrimSpace(string(out))
		return base, base != "", nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false, nil
	}
	return "", false, err
}

// changedTestModuleFiles lists the Tester's paths changed by the candidate,
// preserving Git's order and names. The common ancestor proves which existing
// files can be regenerated. Only the accepted tests can vouch for a new file,
// and only when the candidate took that exact file.
func changedTestModuleFiles(
	ctx context.Context, repoRoot, baseCommit, testsCommit, candidateCommit, testModule string,
) (_ []string, retErr error) {
	out, err := runGitRead(
		ctx, repoRoot,
		"diff-tree", "-r", "-z", "--raw", "--abbrev", "--no-renames", "--ignore-submodules=none",
		baseCommit, candidateCommit, "--", testModule,
	)
	if err != nil {
		return nil, fmt.Errorf("compare %s between %s and %s: %w", testModule, baseCommit, candidateCommit, err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("git diff-tree returned an incomplete test module change")
	}
	var changed []string
	var differsFromTests map[string]bool
	outputs := make(map[string]genpublish.Outputs)
	for i := 0; i < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 {
			return nil, errors.New("git diff-tree returned an invalid test module change")
		}
		before, after := committedTreeEntry{mode: meta[0]}, committedTreeEntry{mode: meta[1]}
		filename := fields[i+1]
		name := strings.TrimPrefix(filename, testModule+"/")
		if before.mode != "000000" && !before.regular() || after.mode != "000000" && !after.regular() {
			changed = append(changed, filename)
			continue
		}
		switch name {
		case "AGENTS_QUICKSTART.md", genpublish.PendingManifestPath, genpublish.ManifestPath, genpublish.OutputsPath:
			continue
		}
		if !strings.HasPrefix(name, "gen/") {
			changed = append(changed, filename)
			continue
		}

		trusted := baseCommit
		if before.mode == "000000" {
			if differsFromTests == nil && testsCommit != baseCommit {
				differsFromTests, err = differingTestOutputs(ctx, repoRoot, testsCommit, candidateCommit, testModule)
				if err != nil {
					return nil, err
				}
			}
			if testsCommit == baseCommit || differsFromTests[filename] {
				changed = append(changed, filename)
				continue
			}
			trusted = testsCommit
		}

		// Only open the two trusted trees if a changed path needs their records.
		record, ok := outputs[trusted]
		if !ok {
			source := gitread.NewModuleSource(ctx, repoRoot, testModule, trusted)
			defer func() { retErr = errors.Join(retErr, source.Close()) }()
			record, err = genpublish.ReadOutputs(source)
			if err != nil {
				return nil, fmt.Errorf("read %s outputs at %s: %w", testModule, trusted, err)
			}
			outputs[trusted] = record
		}
		owned, err := record.Owns(name)
		if err != nil {
			return nil, fmt.Errorf("check generated file %s at %s: %w", filename, trusted, err)
		}
		if !owned {
			changed = append(changed, filename)
		}
	}
	return changed, nil
}

// readWorktreeStatus includes all untracked files and submodule edits,
// even when the project's Git settings hide them from ordinary status.
func readWorktreeStatus(ctx context.Context, repo string) ([]byte, error) {
	return runGitRead(ctx, repo, worktreeStatusArgs...)
}

// differingTestOutputs compares all additions with the accepted tests in
// one Git query. Matching files have identical modes and blob IDs. No file
// in the candidate, including its output record, can grant ownership.
func differingTestOutputs(
	ctx context.Context, repoRoot, testsCommit, candidateCommit, testModule string,
) (map[string]bool, error) {
	diff, err := runGitRead(ctx, repoRoot, "diff-tree", "-r", "-z", "--name-only",
		"--no-renames", "--ignore-submodules=none", testsCommit, candidateCommit, "--", testModule+"/gen")
	if err != nil {
		return nil, fmt.Errorf("compare evaluator outputs with accepted tests %s: %w", testsCommit, err)
	}
	files := make(map[string]bool)
	for file := range strings.SplitSeq(string(diff), "\x00") {
		if file != "" {
			files[file] = true
		}
	}
	return files, nil
}

// readGitBlob reads the committed regular file at <commit>:<treePath> in
// repoRoot. It returns found false when the commit has no regular file there
// (no such path, a link, a directory or a submodule).
func readGitBlob(ctx context.Context, repoRoot, commit, treePath string) (content []byte, found bool, err error) {
	kind, err := gitEntry(ctx, repoRoot, commit, treePath)
	if err != nil || kind != gitRegularFile {
		return nil, false, err
	}
	content, err = runGitRead(ctx, repoRoot, "cat-file", "blob", commit+":"+treePath)
	if err != nil {
		return nil, false, fmt.Errorf("read committed %s at %s: %w (Highbay never downloads objects; if this is a partial clone,"+
			" check out that commit there first so git fetches them)", treePath, commit, err)
	}
	return content, true, nil
}

// readGitBlobByID reads an object already selected as a regular file by a
// tree walk. If the read fails or overflows, the caller closes the batch.
func readGitBlobByID(reader *gitread.BlobReader, oid string) ([]byte, error) {
	blob, err := reader.Open(oid)
	if err != nil {
		return nil, err
	}
	data := &cappedBuffer{limit: gitReadMaxOutput}
	if _, err := io.Copy(data, blob); err != nil {
		if data.overflow {
			return nil, errGitReadOutputLimit
		}
		return nil, err
	}
	if err := blob.Close(); err != nil {
		return nil, err
	}
	return data.buf.Bytes(), nil
}

// parseCommittedTreeEntries keeps the mode and blob or submodule ID from a
// NUL-delimited ls-tree response. Only paths below prefix belong to the result.
func parseCommittedTreeEntries(out []byte, prefix string) (map[string]committedTreeEntry, error) {
	entries := make(map[string]committedTreeEntry)
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		if !ok {
			return nil, errors.New("git ls-tree returned an invalid tree entry")
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return nil, errors.New("git ls-tree returned an incomplete tree entry")
		}
		if rel, ok := strings.CutPrefix(name, prefix); ok {
			entries[rel] = committedTreeEntry{mode: fields[0], oid: fields[2]}
		}
	}
	return entries, nil
}

// readCommittedLeaf looks up exactly one path in commit and returns its mode,
// object ID and size without opening the object, so a caller can refuse a
// file too large to show before Git reads it. A path the commit does not hold
// returns found false.
func readCommittedLeaf(ctx context.Context, repo, commit, name string) (leaf committedLeaf, found bool, err error) {
	raw, err := runGitRead(ctx, repo, "ls-tree", "-l", "-z", "--full-tree", commit, "--", name)
	if err != nil {
		return committedLeaf{}, false, err
	}
	for rec := range strings.SplitSeq(string(raw), "\x00") {
		meta, entryName, ok := strings.Cut(rec, "\t")
		if !ok || entryName != name {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 4 {
			return committedLeaf{}, false, errors.New("git ls-tree returned an incomplete sized entry")
		}
		leaf = committedLeaf{committedTreeEntry: committedTreeEntry{mode: fields[0], oid: fields[2]}, size: -1}
		if fields[3] != "-" {
			if leaf.size, err = strconv.ParseInt(fields[3], 10, 64); err != nil || leaf.size < 0 {
				return committedLeaf{}, false, errors.New("git ls-tree returned an invalid object size")
			}
		}
		return leaf, true, nil
	}
	return committedLeaf{}, false, nil
}

// readCommittedText returns a regular leaf's bytes when they are at most limit
// bytes of UTF-8 text without NUL. Otherwise it names why there is no text,
// checking the size before the blob is opened. limit is at most
// gitReadMaxOutput, the most one Git read returns; a leaf that is not a
// regular file is an error, because its caller listed it as a file.
func readCommittedText(ctx context.Context, repo string, leaf committedLeaf, limit int64) (
	text []byte, omitted genhighbay.SourceTextOmission, err error,
) {
	if !leaf.regular() {
		return nil, "", fmt.Errorf("committed object %s is not a regular file", leaf.oid)
	}
	if leaf.size > limit {
		return nil, "too_large", nil
	}
	raw, err := runGitRead(ctx, repo, "cat-file", "blob", leaf.oid)
	if err != nil {
		return nil, "", err
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return nil, "non_text", nil
	}
	return raw, "", nil
}

// gitEntry returns what <commit>:<treePath> is in repoRoot. An error means
// git itself failed.
func gitEntry(ctx context.Context, repoRoot, commit, treePath string) (gitEntryKind, error) {
	out, err := runGitRead(ctx, repoRoot, "ls-tree", commit, "--", treePath)
	if err != nil {
		return gitMissing, fmt.Errorf("list committed %s at %s: %w", treePath, commit, err)
	}
	fields := strings.Fields(string(out))
	switch {
	case len(fields) < 2:
		return gitMissing, nil
	case fields[1] == "tree":
		return gitTree, nil
	case fields[1] == "blob" && (fields[0] == "100644" || fields[0] == "100755"):
		return gitRegularFile, nil
	default:
		return gitOther, nil
	}
}

// runGitRead runs one read-only git query in dir and returns its stdout. It
// removes every inherited GIT_* variable, so dir alone selects the repository;
// ignores replace refs, so a commit ID names its real content; disables a
// configured file-system monitor and hooks, and never fetches objects missing
// from a partial clone, so no repository program or network access runs;
// takes no optional locks; and stops when ctx ends. Output past
// gitReadMaxOutput on stdout or gitReadMaxStderr on stderr fails the query.
func runGitRead(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return runGitReadInput(ctx, dir, nil, args...)
}

// runGitReadInput applies the same read limits to queries that accept an
// explicit list of objects on standard input.
func runGitReadInput(ctx context.Context, dir string, input io.Reader, args ...string) ([]byte, error) {
	output, _, err := runGitReadWithDiagnostics(ctx, dir, input, args...)
	return output, err
}

// runGitReadWithDiagnostics also returns diagnostics on success, for queries
// where Git can omit an unreadable result and still exit successfully.
func runGitReadWithDiagnostics(
	ctx context.Context, dir string, input io.Reader, args ...string,
) ([]byte, string, error) {
	cmd := gitread.Command(ctx, dir, args...)
	cmd.Stdin = input
	stdout := &cappedBuffer{limit: gitReadMaxOutput}
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if strings.Contains(stderr.buf.String(), "unknown option: --no-lazy-fetch") {
		return nil, "", errors.New("Highbay needs Git 2.45 or newer (for --no-lazy-fetch, so its reads never download objects)")
	}
	if stdout.overflow {
		return nil, "", fmt.Errorf("git %s %w", args[0], errGitReadOutputLimit)
	}
	if stderr.overflow {
		return nil, "", fmt.Errorf("git %s printed more diagnostics than a layout read allows", args[0])
	}
	diagnostics := strings.TrimSpace(stderr.buf.String())
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			subcmd := "git"
			if len(args) > 0 {
				subcmd = "git " + args[0]
			}
			return nil, "", fmt.Errorf("%s: %w", subcmd, ctxErr)
		}
		if diagnostics != "" {
			return nil, "", fmt.Errorf("%s: %w", diagnostics, err)
		}
		return nil, "", err
	}
	return stdout.buf.Bytes(), diagnostics, nil
}
