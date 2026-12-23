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
	if _, err := c.repositoryDocumentReader(ctx, p.Path); err != nil {
		return nil, err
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
	markdown, err := readRepositoryMarkdown(ctx, repo, commit, prefix+p.Path)
	if err != nil {
		return nil, err
	}
	return &genhighbay.GetRepositoryDocumentResult{Markdown: markdown}, nil
}

// GetRevisionRepositoryDocument reads the scoped file from the baseline owned by
// the exact saved revision. ExpectedCommit checks that the reader still has that
// baseline open and cannot authorize reading any other Git object.
func (c *ControlPlane) GetRevisionRepositoryDocument(
	ctx context.Context, p *genhighbay.GetRevisionRepositoryDocumentPayload,
) (_ *genhighbay.GetRevisionRepositoryDocumentResult, err error) {
	reader, err := c.repositoryDocumentReader(ctx, p.Path)
	if err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_revision_repository_document")
	defer func() {
		if err != nil && !expectedRequestRefusal(err) && !errors.Is(err, context.Canceled) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read saved design's repository Markdown")
		}
		span.End()
	}()
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()

	c.initGate.RLock()
	defer c.initGate.RUnlock()
	commit, target, err := c.revisionDocumentBaseline(reader.ID, p.ChangeID, p.RequestRevision)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		return nil, genhighbay.MakeNotFound(errors.New("this design has no committed repository documents"))
	}
	if commit != string(p.ExpectedCommit) {
		return nil, genhighbay.MakeConflict(errors.New("this design now uses a different version of the repository. Reopen the design"))
	}
	repo, prefix, err := c.resolveRevisionRepository(ctx, target, commit)
	if err != nil {
		return nil, err
	}
	markdown, err := readRepositoryMarkdown(ctx, repo, commit, prefix+p.Path)
	if err != nil {
		return nil, err
	}
	return &genhighbay.GetRevisionRepositoryDocumentResult{Markdown: markdown}, nil
}

// resolveRevisionRepository verifies the saved revision's module directory and
// commit before a reader opens any Git source. The caller keeps initGate read-locked.
func (c *ControlPlane) resolveRevisionRepository(
	ctx context.Context, target *adoptionTarget, commit string,
) (repo, prefix string, err error) {
	dir, dev, ino := c.currentWorkspaceTarget()
	physical, observedDev, observedIno, volume, err := openWorkspaceRootAndStat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", genhighbay.MakeNotFound(errors.New("this design's repository folder is unavailable"))
	}
	if err != nil {
		return "", "", err
	}
	if physical != dir || observedDev != dev || observedIno != ino ||
		(target != nil && !target.matchesWorkspace(physical, observedDev, observedIno, volume)) {
		return "", "", genhighbay.MakeNotFound(errors.New("this design's repository folder is unavailable"))
	}
	repo, prefix, err = resolveStarterRepo(ctx, physical)
	if errors.Is(err, errNoRepository) {
		return "", "", genhighbay.MakeNotFound(errors.New("this design's repository is unavailable"))
	}
	if err != nil {
		return "", "", err
	}
	exists, err := commitExists(ctx, repo, commit)
	if err != nil {
		return "", "", err
	}
	if !exists {
		return "", "", genhighbay.MakeNotFound(errors.New("this design's repository commit is unavailable"))
	}
	return repo, prefix, nil
}

// repositoryDocumentReader admits the owner and eligible project-relative
// Markdown paths before either reader accesses a repository.
func (c *ControlPlane) repositoryDocumentReader(ctx context.Context, file string) (Principal, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return Principal{}, genhighbay.MakeForbidden(errors.New("only the project owner can open repository documents"))
	}
	if !repositoryDocumentPath(file) {
		return Principal{}, genhighbay.MakeNotFound(errors.New("this path is outside Repository docs"))
	}
	return principal, nil
}

// revisionDocumentBaseline selects the metadata the saved design reader uses.
// Its repository baseline and any owner-authorized folder are read together.
func (c *ControlPlane) revisionDocumentBaseline(
	owner, changeID, revision string,
) (string, *adoptionTarget, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.ownedCardWorkflow(owner, changeID)
	if err != nil {
		return "", nil, err
	}
	selected, err := studioRevisionAt(&record, &revision)
	if err != nil {
		return "", nil, err
	}
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return "", nil, err
	}
	var target *adoptionTarget
	if found && brief.Delivery != nil {
		target = brief.Delivery.DesignTarget
	}
	return selected.revision.baselineCommit, target, nil
}

// readRepositoryMarkdown reads one regular Git blob and enforces the document
// read limit and text format after the caller has selected its repository scope.
func readRepositoryMarkdown(ctx context.Context, repo, commit, file string) (string, error) {
	text, found, err := readGitBlob(ctx, repo, commit, file)
	if errors.Is(err, errGitReadOutputLimit) {
		return "", genhighbay.MakeUnprocessable(errors.New("the repository document is larger than 1 MiB"))
	}
	if err != nil {
		return "", err
	}
	if !found {
		return "", genhighbay.MakeNotFound(errors.New("this commit has no regular Markdown file at that path"))
	}
	if !utf8.Valid(text) || slices.Contains(text, 0) {
		return "", genhighbay.MakeUnprocessable(errors.New("the repository document must be UTF-8 text"))
	}
	return string(text), nil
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
