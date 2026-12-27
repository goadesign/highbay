// This file reads the project source and manifests that supply the draft.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
)

// draftProjectRevision identifies the selected commit and its Go module
// inside the repository, including projects that occupy a subdirectory.
type draftProjectRevision struct {
	repo   string
	prefix string
	commit string
}

// readStartedDraftManifests reads the manifests from the same authorized
// revision as the design source, with the draft's usual manifest size limit.
func readStartedDraftManifests(source *gitread.ModuleSource) (map[string]string, error) {
	files := make(map[string]string, 2)
	for _, name := range [...]string{"go.mod", "go.sum"} {
		data, err := readStartedDraftManifest(source, name)
		if name == "go.sum" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[name] = data
	}
	return files, designeval.ValidateUTF8Snapshot(files)
}

// readStartedDraftManifest bounds a regular manifest in the authorized Git
// tree before materializing it or comparing it with the guide's draft.
func readStartedDraftManifest(source *gitread.ModuleSource, name string) (string, error) {
	file, err := source.OpenFile(name)
	if err != nil {
		return "", fmt.Errorf("read %s from the project's started commit: %w", name, err)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxLayoutFileBytes+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return "", fmt.Errorf("read %s from the project's started commit: %w", name, err)
	}
	if len(data) > maxLayoutFileBytes {
		return "", fmt.Errorf("read %s from the project's started commit: %w", name, designeval.ErrFileTooLarge)
	}
	return string(data), nil
}

// committedDesign reads the selected commit with the same source walk used by
// generation. The draft uses that commit for both the package and its files.
func (w draftWorkspace) committedDesign(
	ctx context.Context,
) (draftProjectRevision, string, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	revision, err := w.projectRevision(ctx)
	if err != nil || revision.commit == "" {
		return revision, repoclass.StandardDesignDir, nil, err
	}
	design, entryDir, err := committedDesignAt(ctx, w.directory, revision.repo, revision.prefix, revision.commit)
	return revision, entryDir, design, err
}

// projectRevision resolves the Git object supplying outside draft inputs.
// At first use the person's Start supplies the object, independently of HEAD.
func (w draftWorkspace) projectRevision(ctx context.Context) (draftProjectRevision, error) {
	if w.started != "" {
		repo, prefix, err := resolveStarterRepo(ctx, w.directory)
		return draftProjectRevision{repo: repo, prefix: prefix, commit: w.started}, err
	}
	repo, prefix, commit, err := currentProjectCommit(ctx, w.directory)
	return draftProjectRevision{repo: repo, prefix: prefix, commit: commit}, err
}
