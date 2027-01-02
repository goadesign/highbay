// This file stores evaluated design files in the account's card store.
package controlplane

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/renameat"
)

// preparedDesignCommit names a tree and a commit containing the same files.
// Objects are prepared outside the card lock. The ref that protects a commit
// is created only after the caller rechecks the card revision under the lock.
type preparedDesignCommit struct {
	// tree identifies the evaluated contents and names the ref for this design.
	tree string
	// commit is the unpublished candidate for that ref.
	commit string
}

// embeddedDesignInputs binds the paths selected from one source. The card
// store writes the original bytes into the same tree as the authored files.
type embeddedDesignInputs struct {
	names  []string
	source designeval.ModuleSource
}

// designRepoName is the repository reserved for authored revisions in a card store.
const designRepoName = "designs.git"

// prepareDesignCommit writes the exact evaluated files to the design store.
// The resulting objects are private to this account and have no project branch.
func (s *cardStore) prepareDesignCommit(
	ctx context.Context, files map[string]string, entryDir string,
) (_ preparedDesignCommit, retErr error) {
	return s.prepareDesignTree(ctx, files, entryDir, embeddedDesignInputs{})
}

// prepareDesignTree writes authored Go and documents plus any exact assets.
func (s *cardStore) prepareDesignTree(
	ctx context.Context, files map[string]string, entryDir string, embedded embeddedDesignInputs,
) (_ preparedDesignCommit, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	for file := range files {
		if file != "go.mod" && file != "go.sum" && !validScopedProvenancePath(file, entryDir) && !isDraftSuitePath(file) {
			return preparedDesignCommit{}, fmt.Errorf("cannot record %q as a design file", file)
		}
	}
	if len(files) == 0 {
		return preparedDesignCommit{}, errors.New("cannot prepare an empty design commit")
	}

	repo, err := s.ensureDesignRepository(ctx)
	if err != nil {
		return preparedDesignCommit{}, err
	}
	tmp, err := os.MkdirTemp(s.dir, ".design-index-*")
	if err != nil {
		return preparedDesignCommit{}, fmt.Errorf("create design index directory: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(tmp)) }()
	index := filepath.Join(tmp, "index")
	if _, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "read-tree", "--empty"); err != nil {
		return preparedDesignCommit{}, err
	}
	names := append(slices.Collect(maps.Keys(files)), embedded.names...)
	slices.Sort(names)
	if err := writeDesignIndex(ctx, repo, index, slices.Compact(names), func(file string) (io.ReadCloser, error) {
		if _, selected := slices.BinarySearch(embedded.names, file); selected {
			return embedded.source.OpenFile(file)
		}
		return io.NopCloser(strings.NewReader(files[file])), nil
	}); err != nil {
		return preparedDesignCommit{}, err
	}
	tree, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "write-tree")
	if err != nil {
		return preparedDesignCommit{}, err
	}
	// The card owns who agreed and when. Fixed Git headers give the same
	// evaluated files the same identity across retries and project stores.
	commitBytes := []byte("tree " + tree + "\n" +
		"author Highbay <highbay@example.com> 946684800 +0000\n" +
		"committer Highbay <highbay@example.com> 946684800 +0000\n\n" +
		"Record evaluated Highbay design\n")
	commit, err := runGitPlumbingWithStdin(ctx, repo, index, commitBytes, "hash-object", "-w", "-t", "commit", "--stdin")
	if err != nil {
		return preparedDesignCommit{}, err
	}
	return preparedDesignCommit{tree: tree, commit: commit}, nil
}

// anchorDesignCommit makes the commit durable before a card references it.
// If a previous attempt already recorded the same tree, the card uses that
// commit. With no prepared design it records nothing. The caller holds the
// card write lock and has checked its revision.
func (s *cardStore) anchorDesignCommit(ctx context.Context, prepared preparedDesignCommit) (string, error) {
	if s.files.Closed() {
		return "", records.ErrClosed
	}
	if prepared == (preparedDesignCommit{}) {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo := filepath.Join(s.dir, designRepoName)
	ref := "refs/highbay/design/" + prepared.tree
	existing, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err == nil {
		commit := strings.TrimSpace(string(existing))
		actual, err := runGitRead(ctx, repo, "rev-parse", "--verify", commit+"^{tree}")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(actual)) != prepared.tree {
			return "", errors.New("saved design ref points to a different tree")
		}
		return commit, nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "", err
	}
	zero := strings.Repeat("0", len(prepared.commit))
	if _, err := runGitPlumbingWithStdin(ctx, repo, "", nil, "update-ref", ref, prepared.commit, zero); err != nil {
		return "", fmt.Errorf("protect design commit: %w", err)
	}
	return prepared.commit, nil
}

// readDesignCommit reads authored files and the evaluated module manifests from
// one exact commit. It accepts the commit recorded by the card or build owner.
func (s *cardStore) readDesignCommit(ctx context.Context, commit string) (map[string]string, string, error) {
	if commit == "" {
		return nil, "design", nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	files, entryDir, err := s.readAuthoredDesignInputs(ctx, commit)
	if err != nil {
		return nil, "", err
	}
	manifests, err := readDependencyManifests(
		ctx, filepath.Join(s.dir, designRepoName), "", commit, dependencyFiles[:],
	)
	if err != nil {
		return nil, "", err
	}
	maps.Copy(files, manifests)
	return files, entryDir, nil
}

// readAuthoredDesign reads user-authored files from a recorded design. An
// empty commit represents an intent saved before any design was evaluated.
func (s *cardStore) readAuthoredDesign(ctx context.Context, commit string) (map[string]string, error) {
	files, _, err := s.readAuthoredDesignInputs(ctx, commit)
	return files, err
}

// readAuthoredDesignInputs returns the authored files and Goa package from
// the same saved revision. An unevaluated revision has no authored files.
func (s *cardStore) readAuthoredDesignInputs(
	ctx context.Context, commit string,
) (map[string]string, string, error) {
	if commit == "" {
		return nil, "design", nil
	}
	if !isDesignCommit(commit) {
		return nil, "", fmt.Errorf("invalid design commit ID %q", commit)
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo := filepath.Join(s.dir, designRepoName)
	files, entryDir, err := committedDesignInputs(ctx, repo, "", commit)
	if err != nil {
		return nil, "", fmt.Errorf("read recorded design commit: %w", err)
	}
	return files, entryDir, nil
}

// changedDesignPaths names the authored files that differ between revisions,
// including changes to or from an intent with no evaluated design.
func (s *cardStore) changedDesignPaths(ctx context.Context, before, after string) ([]string, error) {
	paths, err := s.changedDesignCommitPaths(ctx, before, after)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(paths, func(path string) bool { return isModuleManifest(path) || isDraftSuitePath(path) }), nil
}

// isModuleManifest identifies the Go module files stored with an evaluated design.
func isModuleManifest(path string) bool {
	return path == "go.mod" || path == "go.sum"
}

// changedDesignCommitPaths lists every changed file in the recorded snapshots,
// including module manifests. Callers decide which inputs define their read.
func (s *cardStore) changedDesignCommitPaths(ctx context.Context, before, after string) ([]string, error) {
	if before == after {
		return []string{}, nil
	}
	args := []string{"diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z"}
	if before == "" || after == "" {
		args = append(args, "--root")
	}
	for _, commit := range []string{before, after} {
		if commit == "" {
			continue
		}
		if !isDesignCommit(commit) {
			return nil, fmt.Errorf("invalid design commit ID %q", commit)
		}
		args = append(args, commit)
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo := filepath.Join(s.dir, designRepoName)
	paths, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return nil, fmt.Errorf("compare recorded designs: %w", err)
	}
	changed := make([]string, 0)
	for path := range strings.SplitSeq(string(paths), "\x00") {
		if path != "" {
			changed = append(changed, path)
		}
	}
	slices.Sort(changed)
	return changed, nil
}

// isDesignCommit checks the full object ID of the card store's SHA-1 Git format.
func isDesignCommit(commit string) bool {
	parsed, err := hex.DecodeString(commit)
	return err == nil && len(parsed) == 20 && strings.ToLower(commit) == commit
}

// ensureDesignRepository installs the complete repository on first use and
// serializes that installation with other preparations in this process.
func (s *cardStore) ensureDesignRepository(ctx context.Context) (_ string, retErr error) {
	s.designInitMu.Lock()
	defer s.designInitMu.Unlock()
	repo := filepath.Join(s.dir, designRepoName)
	info, err := os.Lstat(repo)
	if err == nil {
		if !info.IsDir() {
			return "", errors.New("the design repository is not a real directory")
		}
		return repo, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("locate design repository: %w", err)
	}
	tmp, err := os.MkdirTemp(s.dir, ".design-repo-*")
	if err != nil {
		return "", fmt.Errorf("prepare design repository directory: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(tmp)) }()
	if _, err := runGitPlumbingWithStdin(ctx, tmp, "", nil, "init", "--bare", "--template=", "--object-format=sha1"); err != nil {
		return "", err
	}
	if _, err := runGitPlumbingWithStdin(ctx, tmp, "", nil, "config", "core.fsync", "loose-object,reference"); err != nil {
		return "", err
	}
	if err := syncDir(tmp); err != nil {
		return "", fmt.Errorf("sync prepared design repository: %w", err)
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return "", fmt.Errorf("open design repository parent: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	if err := renameat.NoReplace(int(dir.Fd()), filepath.Base(tmp), int(dir.Fd()), designRepoName); err != nil {
		return "", fmt.Errorf("install design repository: %w", err)
	}
	if err := dir.Sync(); err != nil {
		return "", fmt.Errorf("sync installed design repository: %w", err)
	}
	return repo, nil
}
