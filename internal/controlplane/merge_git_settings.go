// This file resolves the local Git settings a merge can use. The owner
// checks configuration and hook sources before Git reads or writes content.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/modelsettings"
	goa "goa.design/goa/v3/pkg"
)

// repositoryApplyRefusal keeps a Git-settings refusal with the exact check
// the owner tried to apply. The next check has a different operation ID.
type repositoryApplyRefusal struct {
	// CheckOpID is the check bound to the attempted approval.
	CheckOpID string `json:"check_op_id"`
	// Message is the same reason the approval operation returned.
	Message string `json:"message"`
}

// checkMergeGitSettings establishes which Git configuration may participate
// before a command reads the worktree or starts a content merge.
func checkMergeGitSettings(ctx context.Context, repo string, commits []string) error {
	paths, err := runGitRead(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir",
		"--git-path", "config", "--git-path", "config.worktree", "--git-path", "info/attributes")
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimSuffix(string(paths), "\n"), "\n")
	if len(parts) != 4 {
		return errors.New("Git did not return its configuration and attribute paths")
	}
	commonDir := parts[0]
	if err := checkMergeConfig(ctx, repo, commonDir, parts[1:3]); err != nil {
		return err
	}
	if err := checkMergeAttributes(ctx, repo, commonDir, parts[3], commits); err != nil {
		return err
	}
	return checkDefaultMergeDriver(ctx, repo)
}

// refusedRepositoryApply maps a known Git-settings block before the write to
// the conflict declared by the checked repair and cleanup approvals.
func refusedRepositoryApply(err error, checkOpID string) (*repositoryApplyRefusal, error) {
	failure := mergeSettingsConflict(err)
	if failure == nil {
		return nil, err
	}
	refusal := genhighbay.MakeConflict(fmt.Errorf("The checked commit wasn't applied. %s", failure.Message))
	return &repositoryApplyRefusal{CheckOpID: checkOpID, Message: refusal.Message}, refusal
}

// mergeSettingsConflict recognizes the settings guard's named refusal while
// leaving Git read failures to their owning operation.
func mergeSettingsConflict(err error) *goa.ServiceError {
	if failure, ok := requestErrorOwner(err).(*goa.ServiceError); ok && failure.Name == "merge_conflict" {
		return failure
	}
	return nil
}

// forCheck returns the refusal only for the review it stopped.
func (refusal *repositoryApplyRefusal) forCheck(checkOpID string) string {
	if refusal == nil || refusal.CheckOpID != checkOpID {
		return ""
	}
	return refusal.Message
}

// checkMergeConfig rejects command hooks and configuration sources that the
// first merge could change before Git starts the second. Installed hooks from
// a trusted filesystem path and externally owned config includes are usable.
func checkMergeConfig(ctx context.Context, repo, commonDir string, localPaths []string) error {
	global, err := runGitRead(ctx, repo, "var", "GIT_CONFIG_GLOBAL")
	if err != nil {
		return err
	}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(global), "\n"), "\n") {
		if path == "" {
			continue
		}
		if err := checkMergeConfigLocation(repo, commonDir, path); err != nil {
			return err
		}
	}
	hooks, err := readMergeConfig(ctx, repo, "--name-only", "--get-regexp", `^hook\..+\.command$`)
	if err != nil {
		return err
	}
	if key, _, _ := strings.Cut(hooks, "\x00"); key != "" {
		return genhighbay.MakeMergeConflict(fmt.Errorf(
			"Git can run the command hook configured by %q. Highbay requires installed Git hooks outside the working tree.", key,
		))
	}
	includes, err := readMergeConfig(ctx, repo, "--show-origin", "--type=path", "--get-regexp",
		`^(include\.path|includeif\..*\.path)$`)
	if err != nil {
		return err
	}
	for _, path := range localPaths {
		if err := checkMergeConfigLocation(repo, commonDir, path); err != nil {
			return err
		}
	}
	for includes != "" {
		origin, rest, _ := strings.Cut(includes, "\x00")
		entry, remainder, ok := strings.Cut(rest, "\x00")
		file, fromFile := strings.CutPrefix(origin, "file:")
		_, path, hasValue := strings.Cut(entry, "\n")
		if !ok || !fromFile || !hasValue || path == "" {
			return errors.New("Git did not report a file and path for its configuration include")
		}
		if !filepath.IsAbs(path) {
			dir := filepath.Dir(file)
			if !filepath.IsAbs(dir) {
				dir = repo + string(filepath.Separator) + dir
			}
			// Preserve parent components through symlinks, as Git does.
			path = dir + string(filepath.Separator) + path
		}
		if err := checkMergeConfigLocation(repo, commonDir, path); err != nil {
			return err
		}
		includes = remainder
	}
	return nil
}

// readMergeConfig returns the effective Git config values across includes.
// Git exits 1 when the queried key or regular expression has no match.
func readMergeConfig(ctx context.Context, repo string, args ...string) (string, error) {
	out, err := runGitRead(ctx, repo, append([]string{"config", "--null", "--includes"}, args...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return string(out), err
}

// checkMergeConfigLocation rejects both a destination and a mutable path to
// an external destination. Git follows includes on each command invocation.
func checkMergeConfigLocation(repo, commonDir, path string) error {
	inside, err := mergeMutableConfigPath(repo, commonDir, path)
	if err != nil {
		return err
	}
	if inside {
		return genhighbay.MakeMergeConflict(errors.New(
			"Git reads configuration from the project working tree, where a checkout can replace it. " +
				"Highbay requires that configuration and the paths that lead to it to be outside the working tree.",
		))
	}
	return nil
}

// mergeMutableConfigPath checks both the resolved location and a symlink path
// that a commit could replace to point at a new file.
func mergeMutableConfigPath(repo, commonDir, path string) (bool, error) {
	if mergePathWithin(repo, path) && !mergePathWithin(commonDir, path) {
		return true, nil
	}
	return mergeWorktreePath(repo, commonDir, path)
}

// mergePathWithin checks the spelling of a path before following symlinks.
func mergePathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkMergeAttributes ensures that status, merge-tree and checkout can read
// only repository attributes that describe files without selecting commands
// or changing their contents. Callers own any recovery next step.
func checkMergeAttributes(ctx context.Context, repo, commonDir, infoPath string, commits []string) error {
	if err := checkCurrentGitAttributes(ctx, repo, commonDir, infoPath); err != nil {
		return err
	}
	return checkCommitAttributes(ctx, repo, commits)
}

// checkCurrentGitAttributes checks attribute sources already present in Git's
// configuration, index, and working tree before a candidate commit exists.
func checkCurrentGitAttributes(ctx context.Context, repo, commonDir, infoPath string) error {
	if err := checkMergeAttributesFile(infoPath, "Git's local info/attributes file"); err != nil {
		return err
	}
	for _, source := range []struct{ variable, label string }{
		{"GIT_ATTR_GLOBAL", "the global Git attributes file"},
		{"GIT_ATTR_SYSTEM", "the system Git attributes file"},
	} {
		path, err := runGitRead(ctx, repo, "var", source.variable)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(string(path), "\n")
		if name == "" {
			continue
		}
		if strings.Contains(name, "\n") {
			return genhighbay.MakeMergeConflict(fmt.Errorf(
				"Git reported an ambiguous path for %s. Highbay requires one unambiguous location where Git finds no attributes file.",
				source.label,
			))
		}
		if !filepath.IsAbs(name) {
			name = repo + string(filepath.Separator) + name
		}
		owned, err := mergeMutableConfigPath(repo, commonDir, name)
		if err != nil {
			return err
		}
		if owned {
			return genhighbay.MakeMergeConflict(fmt.Errorf(
				"Git looks for %s inside the working tree, where a checkout can change it. "+
					"Highbay requires a location outside the working tree where Git finds no attributes file.", source.label,
			))
		}
		if err := checkMergeAttributesFile(name, source.label); err != nil {
			return err
		}
	}

	return checkWorktreeAttributes(ctx, repo)
}

// checkMergeAttributesFile permits an absent file or Git's explicit no-rules
// file. Highbay refuses checkout with any other file at this source without
// assuming whether the caller can retry in place or must restart.
func checkMergeAttributesFile(path, description string) error {
	if path == "" || path == os.DevNull {
		return nil
	}
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return genhighbay.MakeMergeConflict(fmt.Errorf(
		"Highbay can't check out with %s present, even if it is empty. "+
			"If you don't need its rules, move it out of Git's search path.",
		description,
	))
}

// checkDefaultMergeDriver handles the sole external driver selection that
// needs no attributes. An undefined name falls back to Git's built-in merge.
func checkDefaultMergeDriver(ctx context.Context, repo string) error {
	name, err := readMergeConfig(ctx, repo, "--get", "merge.default")
	if err != nil || name == "" {
		return err
	}
	key := "merge." + strings.TrimSuffix(name, "\x00") + ".driver"
	command, err := readMergeConfig(ctx, repo, "--get", key)
	if err != nil || command == "" {
		return err
	}
	return genhighbay.MakeMergeConflict(fmt.Errorf(
		"Git's merge.default selects the custom driver configured by %q. Highbay requires Git's built-in default merge behavior.",
		key,
	))
}

// mergeHooksPath permits hooks owned by the local Git installation and refuses
// paths the merge itself could replace with worker-authored hook code.
func mergeHooksPath(ctx context.Context, repo string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "--no-optional-locks", "rev-parse",
		"--path-format=absolute", "--git-common-dir", "--git-path", "hooks")
	_, cmd.Env = modelsettings.Split(gitread.Environment())
	cmd.WaitDelay = time.Second
	stdout := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("resolve the project's Git hooks: %w", err)
	}
	commonDir, hooks, ok := strings.Cut(strings.TrimSuffix(stdout.buf.String(), "\n"), "\n")
	if !ok || !filepath.IsAbs(commonDir) || !filepath.IsAbs(hooks) || strings.Contains(hooks, "\n") {
		return "", errors.New("Git did not return absolute paths for its common directory and hooks")
	}
	if err := checkMergeHookPath(repo, commonDir, hooks); err != nil {
		return "", err
	}
	resolved, err := abspath.EvalMissing(hooks)
	if err != nil {
		return "", err
	}
	// A locally installed hook may itself be a symlink into the worktree.
	for _, name := range []string{"pre-merge-commit", "pre-commit", "prepare-commit-msg", "commit-msg",
		"post-merge", "reference-transaction", "post-index-change"} {
		if err := checkMergeHookPath(repo, commonDir, filepath.Join(resolved, name)); err != nil {
			// Git's standard disabled hook path is /dev/null, a regular file.
			if !errors.Is(err, syscall.ENOTDIR) {
				return "", err
			}
		}
	}
	return resolved, nil
}

// checkMergeHookPath distinguishes a resolved hook path inside Git's
// administrative directory from paths the checkout can replace.
func checkMergeHookPath(repo, commonDir, path string) error {
	owned, err := mergeWorktreePath(repo, commonDir, path)
	if err != nil {
		return err
	}
	if owned {
		return genhighbay.MakeMergeConflict(errors.New(
			"A checkout can replace Git hooks stored with the project files. " +
				"Install required hooks outside this working tree, including their symlink targets, then retry.",
		))
	}
	return nil
}

// mergeWorktreePath reports whether the resolved path is in the project
// worktree outside the repository's administrative directory.
func mergeWorktreePath(repo, commonDir, path string) (bool, error) {
	pointsIntoWorktree, err := abspath.Within(repo, path)
	if err != nil || !pointsIntoWorktree {
		return false, err
	}
	pointsIntoAdmin, err := abspath.Within(commonDir, path)
	return !pointsIntoAdmin, err
}
