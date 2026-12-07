// This file stores evaluated design files in the account's card store.
package controlplane

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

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

// designRepoName is the repository reserved for authored revisions in a card store.
const designRepoName = "designs.git"

// prepareDesignCommit writes the exact evaluated files to the design store.
// The resulting objects are private to this account and have no project branch.
func (s *cardStore) prepareDesignCommit(
	ctx context.Context, files map[string]string,
) (_ preparedDesignCommit, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	for file := range files {
		if file != "go.mod" && file != "go.sum" && !validProvenancePath(file) {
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
	for _, file := range slices.Sorted(maps.Keys(files)) {
		blob, err := runGitPlumbingWithStdin(ctx, repo, index, []byte(files[file]), "hash-object", "-w", "--stdin")
		if err != nil {
			return preparedDesignCommit{}, fmt.Errorf("record design file %q: %w", file, err)
		}
		cacheEntry := "100644," + blob + "," + file
		if _, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "update-index", "--add", "--cacheinfo", cacheEntry); err != nil {
			return preparedDesignCommit{}, fmt.Errorf("index design file %q: %w", file, err)
		}
	}
	tree, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "write-tree")
	if err != nil {
		return preparedDesignCommit{}, err
	}
	commit, err := runGitPlumbingWithStdin(
		ctx, repo, index, nil, "commit-tree", "--no-gpg-sign", tree, "-m", "Record evaluated Highbay design",
	)
	if err != nil {
		return preparedDesignCommit{}, err
	}
	return preparedDesignCommit{tree: tree, commit: commit}, nil
}

// anchorDesignCommit makes the commit durable before a card references it.
// If a previous attempt already recorded the same tree, the card uses that
// commit. The caller holds the card write lock and has checked its revision.
func (s *cardStore) anchorDesignCommit(ctx context.Context, prepared preparedDesignCommit) (string, error) {
	if s.lock == nil {
		return "", errCardsClosed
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
func (s *cardStore) readDesignCommit(ctx context.Context, commit string) (map[string]string, error) {
	parsed, err := hex.DecodeString(commit)
	if err != nil || len(parsed) != 20 || strings.ToLower(commit) != commit {
		return nil, fmt.Errorf("invalid design commit ID %q", commit)
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo := filepath.Join(s.dir, designRepoName)
	files, err := committedDesignFiles(ctx, repo, repo, "", commit)
	if err != nil {
		return nil, fmt.Errorf("read recorded design commit: %w", err)
	}
	for _, file := range []string{"go.mod", "go.sum"} {
		content, found, err := readGitBlob(ctx, repo, commit, file)
		if err != nil {
			return nil, fmt.Errorf("read %s at design commit: %w", file, err)
		}
		if found {
			files[file] = string(content)
		}
	}
	return files, nil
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
