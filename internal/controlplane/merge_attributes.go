// This file checks repository attributes before Git reads or writes a checkout.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// repositoryAttributeName is the filename Git reads in each directory.
const repositoryAttributeName = ".gitattributes"

// repositoryAttributeFiles selects nested attribute paths without excluding
// ignored files. The case-insensitive match also covers case-insensitive disks.
const repositoryAttributeFiles = ":(glob,icase)**/" + repositoryAttributeName

// metadataAttributeRule accepts plain patterns followed by documented GitHub
// Linguist attributes. These attributes label files without changing Git's
// checkout or merge behavior.
var metadataAttributeRule = regexp.MustCompile(
	`^[[:graph:]]+(?:[ \t]+[!-]?linguist-(?:generated|vendored|documentation|detectable|language)(?:=[A-Za-z0-9._+/-]+)?)+$`,
)

// checkWorktreeAttributes checks staged and on-disk files independently.
// Git can fall back to the index when a tracked attribute file is absent.
func checkWorktreeAttributes(ctx context.Context, repo string) (retErr error) {
	others, err := runMergeGit(ctx, repo, os.DevNull, "", "ls-files", "--others", "-z", "--", repositoryAttributeFiles)
	if err != nil {
		return err
	}
	if name, _, _ := strings.Cut(others, "\x00"); name != "" {
		return genhighbay.MakeMergeConflict(fmt.Errorf(
			"Git can read the untracked attributes file %q. Highbay allows only tracked attributes files with supported GitHub Linguist labels.",
			name,
		))
	}
	index, err := runMergeGit(ctx, repo, os.DevNull, "", "ls-files", "--stage", "-z", "--", repositoryAttributeFiles)
	if err != nil || index == "" {
		return err
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	for record := range strings.SplitSeq(strings.TrimSuffix(index, "\x00"), "\x00") {
		meta, name, _ := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		source := fmt.Sprintf("the index's %q", name)
		if len(fields) != 3 || name == "" || fields[2] != "0" || !commitIDPattern.MatchString(fields[1]) {
			return refuseRepositoryAttributes(source)
		}
		entry := committedTreeEntry{mode: fields[0], oid: fields[1]}
		if !entry.regular() {
			return refuseRepositoryAttributes(source)
		}
		data, err := runGitRead(ctx, repo, "cat-file", "blob", entry.oid)
		if err != nil {
			return err
		}
		if !metadataAttributes(string(data)) {
			return refuseRepositoryAttributes(source)
		}
		if err := checkLiveAttributes(root, name); err != nil {
			return err
		}
	}
	return nil
}

// checkLiveAttributes reads a tracked regular file under the project root.
// Missing files are allowed here because the index was checked first.
func checkLiveAttributes(root *os.Root, name string) (retErr error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	refusal := fmt.Sprintf("the worktree's %q", name)
	if !info.Mode().IsRegular() {
		return refuseRepositoryAttributes(refusal)
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return refuseRepositoryAttributes(refusal)
	}
	data, err := io.ReadAll(io.LimitReader(file, gitReadMaxOutput+1))
	if err != nil {
		return err
	}
	if len(data) > gitReadMaxOutput || !metadataAttributes(string(data)) {
		return refuseRepositoryAttributes(refusal)
	}
	return nil
}

// checkCommitAttributes checks every candidate copy before Git changes the
// worktree, even when the file does not exist in the current checkout.
func checkCommitAttributes(ctx context.Context, repo string, commits []string) error {
	empty, err := emptyGitTree(ctx, repo)
	if err != nil {
		return err
	}
	for _, commit := range commits {
		paths, err := runMergeGit(ctx, repo, os.DevNull, "", "diff-tree", "-r", "--no-commit-id", "--no-ext-diff", "--no-textconv",
			"--ignore-submodules=none", "--name-only", "-z", empty, commit, "--", repositoryAttributeFiles)
		if err != nil {
			return err
		}
		for name := range strings.SplitSeq(strings.TrimSuffix(paths, "\x00"), "\x00") {
			if name == "" {
				continue
			}
			supported, err := supportedCommittedAttributeFile(ctx, repo, commit, name)
			if err != nil {
				return err
			}
			if !supported {
				return refuseRepositoryAttributes(fmt.Sprintf("%q in commit %s", name, commit))
			}
		}
	}
	return nil
}

// supportedCommittedAttributeFile checks the exact tree entry of an attribute
// file a candidate contains. A link, submodule, or unsupported rule is refused.
func supportedCommittedAttributeFile(ctx context.Context, repo, commit, name string) (bool, error) {
	data, regular, err := readGitBlob(ctx, repo, commit, name)
	return regular && metadataAttributes(string(data)), err
}

// refuseRepositoryAttributes identifies the copy Git can read and describes
// the tracked attribute files Highbay accepts without returning their contents.
func refuseRepositoryAttributes(source string) error {
	return genhighbay.MakeMergeConflict(fmt.Errorf(
		"Highbay could not verify %s. It requires a resolved, regular attributes file with only supported GitHub Linguist labels.",
		source,
	))
}

// metadataAttributes accepts only a subset of Git's attribute syntax. Git
// interprets the patterns. Quoted or escaped fields and macros are refused.
func metadataAttributes(data string) bool {
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.Trim(line, " \t\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") || strings.ContainsAny(line, "\"\\") || !metadataAttributeRule.MatchString(line) {
			return false
		}
	}
	return true
}
