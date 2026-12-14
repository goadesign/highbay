// This file serves committed repository Markdown independently of design evaluation.
package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const (
	// Brief limits apply to model-visible JSON arrays, including separators.
	briefDocumentPaths       = 40
	briefDocumentPathBytes   = 4 << 10
	briefDocumentFolders     = 20
	briefDocumentFolderBytes = 2 << 10
)

// GetRepositoryDocument opens a regular Markdown reference for the browser.
// A moved HEAD is a conflict, and a path outside the catalog is not found.
func (c *ControlPlane) GetRepositoryDocument(
	ctx context.Context, p *genhighbay.GetRepositoryDocumentPayload,
) (_ *genhighbay.GetRepositoryDocumentResult, err error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner can open repository documents"))
	}
	if !repositoryDocumentPath(p.Path) {
		return nil, genhighbay.MakeNotFound(errors.New("this path is outside Repository docs"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_repository_document")
	defer func() {
		if err != nil && !expectedRequestRefusal(err) && !errors.Is(err, context.Canceled) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read committed Markdown")
		}
		span.End()
	}()
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()

	c.initGate.RLock()
	defer c.initGate.RUnlock()
	dir, _, _ := c.currentWorkspaceTarget()
	repo, prefix, commit, err := currentProjectCommit(ctx, dir)
	if err != nil {
		return nil, err
	}
	if string(p.Commit) != commit {
		return nil, genhighbay.MakeConflict(errors.New("the committed design changed; refresh Current design"))
	}
	text, found, err := readGitBlob(ctx, repo, commit, prefix+p.Path)
	if errors.Is(err, errGitReadOutputLimit) {
		return nil, genhighbay.MakeUnprocessable(errors.New("the repository document is larger than 1 MiB"))
	}
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, genhighbay.MakeNotFound(errors.New("this commit has no regular Markdown file at that path"))
	}
	if !utf8.Valid(text) || slices.Contains(text, 0) {
		return nil, genhighbay.MakeUnprocessable(errors.New("the repository document must be UTF-8 text"))
	}
	return &genhighbay.GetRepositoryDocumentResult{Markdown: string(text)}, nil
}

// studioRepositoryDocuments lists references at the same commit as Current design.
func (c *ControlPlane) studioRepositoryDocuments(
	ctx context.Context, repo, prefix, commit string,
) *genhighbay.RepositoryDocumentCatalog {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.list_repository_documents")
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	catalog, err := repositoryDocumentCatalog(ctx, repo, prefix, commit)
	if err != nil && !errors.Is(err, context.Canceled) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "list committed Markdown")
	}
	return catalog
}

// briefRepositoryDocuments uses the commit the owner authorized for the brief,
// or observes the repository HEAD when the brief carries no saved scope.
func (c *ControlPlane) briefRepositoryDocuments(
	ctx context.Context, dir string, scope *genhighbay.RepositoryScope,
) (*genhighbay.RepositoryDocumentWindow, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.list_repository_documents")
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()

	var repo, prefix, commit string
	var err error
	if scope == nil {
		repo, prefix, commit, err = currentProjectCommit(ctx, dir)
		if err == nil && commit == "" {
			return nil, nil
		}
	} else {
		commit = string(scope.Commit)
		repo, prefix, err = resolveStarterRepo(ctx, dir)
	}
	var catalog *genhighbay.RepositoryDocumentCatalog
	if err == nil {
		catalog, err = repositoryDocumentCatalog(ctx, repo, prefix, commit)
	} else {
		catalog = unavailableRepositoryDocuments(commit)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "list committed Markdown for the Architect")
	}
	return repositoryDocumentWindow(catalog)
}

// repositoryDocumentCatalog lists file names only. Two Git queries bound the
// scan to the project folder and its docs tree, with the normal Git output limit
// on each. A failed scan never looks like a complete or empty listing.
func repositoryDocumentCatalog(
	ctx context.Context, repo, prefix, commit string,
) (*genhighbay.RepositoryDocumentCatalog, error) {
	catalog := unavailableRepositoryDocuments(commit)
	tree := commit
	if prefix != "" {
		tree += ":" + strings.TrimSuffix(prefix, "/")
	}
	root, err := runGitRead(ctx, repo, "ls-tree", "-z", "--full-tree", tree)
	if err != nil {
		return catalog, err
	}
	docs, err := runGitRead(ctx, repo, "ls-tree", "-rz", "--full-tree", tree, "--", "docs")
	if err != nil {
		return catalog, err
	}
	paths := []string{}
	for _, listing := range [][]byte{root, docs} {
		for entry := range strings.SplitSeq(string(listing), "\x00") {
			if entry == "" {
				continue
			}
			meta, name, ok := strings.Cut(entry, "\t")
			if !ok {
				return catalog, errors.New("git ls-tree returned an invalid repository document entry")
			}
			if (strings.HasPrefix(meta, "100644 blob ") || strings.HasPrefix(meta, "100755 blob ")) &&
				repositoryDocumentPath(name) {
				paths = append(paths, name)
			}
		}
	}
	slices.SortFunc(paths, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")), strings.Compare(a, b))
	})
	catalog.Paths = paths
	catalog.State = "listed"
	return catalog, nil
}

// unavailableRepositoryDocuments preserves incomplete listings as an explicit
// outcome instead of reporting that the commit contains zero Markdown files.
func unavailableRepositoryDocuments(commit string) *genhighbay.RepositoryDocumentCatalog {
	catalog := &genhighbay.RepositoryDocumentCatalog{State: "unavailable", Paths: []string{}}
	if commit != "" {
		value := genhighbay.RepositoryCommit(commit)
		catalog.Commit = &value
	}
	return catalog
}

// repositoryDocumentPath admits only unambiguous top-level and docs/ Markdown
// paths. The catalog and file read both refuse managed specifications.
func repositoryDocumentPath(file string) bool {
	if file == "." || !fs.ValidPath(file) || strings.ContainsRune(file, '\\') ||
		strings.ContainsFunc(file, unicode.IsControl) || path.Ext(file) != ".md" {
		return false
	}
	return !strings.ContainsRune(file, '/') ||
		strings.HasPrefix(file, "docs/") && !strings.HasPrefix(file, "docs/design/")
}

// repositoryDocumentWindow describes the omitted paths by their immediate folder
// while keeping both of the Architect's arrays within their own JSON budgets.
func repositoryDocumentWindow(
	full *genhighbay.RepositoryDocumentCatalog,
) (*genhighbay.RepositoryDocumentWindow, error) {
	paths := full.Paths
	shown, err := repositoryDocumentJSONPrefix(paths, briefDocumentPaths, briefDocumentPathBytes)
	if err != nil {
		return nil, err
	}
	remainder := paths[len(shown):]
	counts := make(map[string]int)
	for _, file := range remainder {
		counts[path.Dir(file)]++
	}
	folders := make([]*genhighbay.RepositoryDocumentFolder, 0, len(counts))
	for _, folder := range slices.Sorted(maps.Keys(counts)) {
		folders = append(folders, &genhighbay.RepositoryDocumentFolder{Folder: folder, Count: counts[folder]})
	}
	groups, err := repositoryDocumentJSONPrefix(folders, briefDocumentFolders, briefDocumentFolderBytes)
	if err != nil {
		return nil, err
	}
	catalog := *full
	catalog.Paths = shown
	return &genhighbay.RepositoryDocumentWindow{
		Catalog: &catalog, Remaining: len(remainder), Folders: groups, RemainingFolders: len(folders) - len(groups),
	}, nil
}

// repositoryDocumentJSONPrefix keeps an ordered prefix that fits both the
// item limit and the encoded byte limit of a model-visible JSON array.
func repositoryDocumentJSONPrefix[T any](items []T, countLimit, byteLimit int) ([]T, error) {
	total := len("[]")
	for i, item := range items[:min(len(items), countLimit)] {
		data, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			total++
		}
		total += len(data)
		if total > byteLimit {
			return items[:i], nil
		}
	}
	return items[:min(len(items), countLimit)], nil
}
