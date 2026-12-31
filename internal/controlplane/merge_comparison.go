// This file prepares the complete merging result without changing the project.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// mergeComparison identifies the exact complete tree the owner can compare
// against the reviewed branch tip. The caller owns the private scratch folder
// that keeps the tree readable.
type mergeComparison struct {
	// repo holds the proposed tree and can read immutable project objects.
	repo string
	// base is the exact destination commit the proposed tree incorporates.
	base string
	// tree is the complete result Highbay expects the merge to write.
	tree string
	// designPath is the review document written into that tree, if any.
	designPath string
}

// prepareMergeComparison combines the accepted commits and generated project
// files in private Git storage. The project checkout, index and refs are only
// read. The caller supplies the resolved inputs of one eligible verification.
func prepareMergeComparison(
	ctx context.Context, repo, prefix, branch, baseCommit, scratch string,
	evidence mergedDesignEvidence, layouts map[string]json.RawMessage,
) (_ mergeComparison, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	if err := checkMergeTip(ctx, repo, branch, baseCommit); err != nil {
		return mergeComparison{}, err
	}
	commits, err := pendingMergeCommits(ctx, repo, baseCommit, evidence.run)
	if err != nil {
		return mergeComparison{}, err
	}
	if err := checkMergeGitSettings(ctx, repo, append([]string{baseCommit}, commits...)); err != nil {
		return mergeComparison{}, featureMergeSettingsRefusal(err)
	}
	return compareMergedProject(ctx, repo, prefix, branch, baseCommit, scratch, commits, evidence, layouts)
}

// featureMergeSettingsRefusal explains the Git option for feature changes in
// both the preview and the merge. Repair and cleanup require their own checks.
func featureMergeSettingsRefusal(err error) error {
	failure := mergeSettingsConflict(err)
	if failure == nil {
		return err
	}
	return genhighbay.MakeMergeConflict(fmt.Errorf(
		"%s You can merge the checked commits with Git yourself. That leaves out the change's saved diagram arrangements and review summary.",
		failure.Message,
	))
}

// compareMergedProject takes the destination and commits already resolved by
// the merge owner. The successful object store belongs to the caller.
func compareMergedProject(
	ctx context.Context, repo, prefix, branch, baseCommit, scratch string, commits []string,
	evidence mergedDesignEvidence, layouts map[string]json.RawMessage,
) (_ mergeComparison, retErr error) {
	objectRepo, err := os.MkdirTemp(scratch, "merge-comparison-")
	if err != nil {
		return mergeComparison{}, fmt.Errorf("create private merge object store: %w", err)
	}
	defer func() {
		if retErr != nil {
			if err := os.RemoveAll(objectRepo); err != nil {
				retErr = errors.Join(retErr, err)
			}
		}
	}()
	if err := initMergeObjectRepository(ctx, repo, objectRepo); err != nil {
		return mergeComparison{}, err
	}
	tip, err := prepareMergeCommits(ctx, repo, objectRepo, branch, baseCommit, commits)
	if err != nil {
		return mergeComparison{}, err
	}
	tree, designPath, err := buildMergedProjectTree(ctx, objectRepo, repo, objectRepo, tip,
		prefix, baseCommit, layouts, evidence)
	if err != nil {
		return mergeComparison{}, err
	}
	if tree == "" {
		out, err := runGitRead(ctx, objectRepo, "rev-parse", "--verify", tip+"^{tree}")
		if err != nil {
			return mergeComparison{}, err
		}
		tree = strings.TrimSpace(string(out))
	}
	if err := checkMergeTip(ctx, repo, branch, baseCommit); err != nil {
		return mergeComparison{}, err
	}
	return mergeComparison{repo: objectRepo, base: baseCommit, tree: tree, designPath: designPath}, nil
}

// initMergeObjectRepository keeps preview-only Git objects outside the project.
// An alternate gives Git read access to existing objects without copying them
// or allowing later lookups to read files from the working tree.
func initMergeObjectRepository(ctx context.Context, repo, objectRepo string) error {
	objects, err := runGitRead(ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	format, err := runGitRead(ctx, repo, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	if _, err := runGitRead(ctx, objectRepo, "init", "--bare", "--template=",
		"--object-format="+strings.TrimSpace(string(format))); err != nil {
		return err
	}
	if _, err := runGitRead(ctx, objectRepo, "config", "--local", "core.hooksPath", os.DevNull); err != nil {
		return err
	}
	// Use a private relative entry so separators and newlines in the project
	// path never become syntax in Git's line-based alternates file.
	projectObjects := strings.TrimSuffix(string(objects), "\n")
	if err := os.Symlink(projectObjects, filepath.Join(objectRepo, "project-objects")); err != nil {
		return fmt.Errorf("link existing project objects for comparison: %w", err)
	}
	if err := os.WriteFile(filepath.Join(objectRepo, "objects", "info", "alternates"),
		[]byte("../project-objects\n"), 0o600); err != nil {
		return fmt.Errorf("set read-only project object lookup: %w", err)
	}
	return nil
}

// prepareMergeCommits keeps the merge parents needed by the next step.
// Git reads the project's merge preferences and history, but only writes new
// objects in objectRepo. These unsigned commits never become branch tips.
func prepareMergeCommits(
	ctx context.Context, repo, objectRepo, branch, base string, commits []string,
) (string, error) {
	if len(commits) == 0 {
		return base, nil
	}
	ff, err := readMergeConfig(ctx, repo, "--get", "merge.ff")
	if err != nil {
		return "", err
	}
	if ff != "" && ff != "only\x00" {
		if _, err := readMergeConfig(ctx, repo, "--type=bool", "--get", "merge.ff"); err != nil {
			return "", err
		}
	}
	objects := "GIT_OBJECT_DIRECTORY=" + filepath.Join(objectRepo, "objects")
	tip := base
	for _, commit := range commits {
		command := mergeGitCommand(ctx, repo, os.DevNull, branch, "merge-base", tip, commit)
		command.Env = append(command.Env, objects)
		common, err := runMergeCommand(command, "merge-base")
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 && !errors.Is(err, errMergeGitProcessActive) {
				return "", genhighbay.MakeMergeConflict(errors.New("The branch and verified commit have unrelated histories."))
			}
			return "", err
		}
		switch strings.TrimSpace(common) {
		case commit:
			continue
		case tip:
			tip = commit
			continue
		}
		if ff == "only\x00" {
			return "", genhighbay.MakeMergeConflict(errors.New("Git is configured to allow only fast-forward merges."))
		}
		command = mergeGitCommand(ctx, repo, os.DevNull, branch,
			"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", tip, commit)
		command.Env = append(command.Env, objects)
		out, err := runMergeCommand(command, "merge-tree")
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 && !errors.Is(err, errMergeGitProcessActive) {
				_, conflicts, _ := strings.Cut(out, "\x00")
				if first, _, _ := strings.Cut(conflicts, "\x00"); first != "" {
					return "", genhighbay.MakeMergeConflict(fmt.Errorf(
						"Git cannot combine the verified commit %s with the branch. Resolve the conflict in %q.",
						commit, first))
				}
				return "", genhighbay.MakeMergeConflict(fmt.Errorf("Git cannot combine the verified commit %s with the branch.", commit))
			}
			return "", err
		}
		tree, _, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\x00")
		if !commitIDPattern.MatchString(tree) {
			return "", errors.New("Git did not return a complete comparison tree")
		}
		tip, err = runGitPlumbingWithStdin(ctx, objectRepo, "", nil, "commit-tree", tree,
			"-p", tip, "-p", commit, "--no-gpg-sign", "-m", "Prepare the reviewed integration")
		if err != nil {
			return "", err
		}
	}
	return tip, nil
}

// files lets Validate read the two prepared versions through the shared file
// reader. Its patch inputs stay inside the private object store.
func (c mergeComparison) files() committedFileComparison {
	return committedFileComparison{repo: c.repo, scratch: c.repo, before: c.base, after: c.tree}
}
