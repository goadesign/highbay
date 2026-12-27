// This file reads Go source navigation from the design already open in the browser.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"golang.org/x/mod/modfile"
)

// GetStudioSourceIndex reads the Go definitions of an exact saved revision or
// the committed project design already addressed by the caller.
func (c *ControlPlane) GetStudioSourceIndex(
	ctx context.Context, p *genhighbay.StudioSourceSelection,
) (_ *genhighbay.StudioSourceIndex, err error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_studio_source_index")
	defer func() {
		if err != nil && !expectedRequestRefusal(err) && !errors.Is(err, context.Canceled) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read saved Go source")
		}
		span.End()
	}()
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()

	var files map[string]string
	var modulePath string
	switch p.Target.Kind() {
	case genhighbay.StudioSourceTargetKindRevision:
		revision, _ := p.Target.AsRevision()
		files, modulePath, err = c.studioRevisionSource(ctx, principal.ID, revision)
	case genhighbay.StudioSourceTargetKindHeadCommit:
		commit, _ := p.Target.AsHeadCommit()
		files, modulePath, err = c.studioHeadSource(ctx, string(commit))
	default:
		return nil, errors.New("Go source index requires a design version")
	}
	if err != nil {
		return nil, err
	}
	return buildStudioSourceIndex(ctx, p.Target, files, modulePath)
}

// studioRevisionSource reads the same authored bytes as the snapshot after
// selecting the requested revision under the card read lock.
func (c *ControlPlane) studioRevisionSource(
	ctx context.Context, owner string, revision *genhighbay.StudioSourceRevision,
) (map[string]string, string, error) {
	c.mu.RLock()
	record, err := c.ownedCardWorkflow(owner, revision.ChangeID)
	if err != nil {
		c.mu.RUnlock()
		return nil, "", err
	}
	selected, err := studioRevisionAt(&record, &revision.RequestRevision)
	c.mu.RUnlock()
	if err != nil {
		return nil, "", err
	}
	commit := selected.revision.designCommit
	if commit == "" {
		return nil, "", nil
	}
	files, err := c.cards.readAuthoredDesign(ctx, commit)
	if err != nil {
		return nil, "", err
	}
	modulePath, err := studioSourceModule(ctx, filepath.Join(c.cards.dir, designRepoName), commit, "go.mod")
	return files, modulePath, err
}

// studioHeadSource pins the project HEAD read before opening any source files.
// A different observed HEAD asks the caller to refresh its design first.
func (c *ControlPlane) studioHeadSource(
	ctx context.Context, wanted string,
) (map[string]string, string, error) {
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	dir, _, _ := c.currentWorkspaceTarget()
	repo, prefix, commit, err := currentProjectCommit(ctx, dir)
	if err != nil {
		return nil, "", err
	}
	if wanted != commit {
		return nil, "", genhighbay.MakeConflict(errors.New("the committed design changed; refresh the source view"))
	}
	files, _, err := committedDesignAt(ctx, dir, repo, prefix, commit)
	if err != nil {
		return nil, "", err
	}
	modulePath, err := studioSourceModule(ctx, repo, commit, prefix+"go.mod")
	return files, modulePath, err
}

// studioSourceModule reads the module declaration from the same commit as the
// source. A design without a module can still link definitions within a package.
func studioSourceModule(ctx context.Context, repo, commit, path string) (string, error) {
	manifest, found, err := readGitBlob(ctx, repo, commit, path)
	if err != nil {
		return "", fmt.Errorf("read the source module: %w", err)
	}
	if !found {
		return "", nil
	}
	return modfile.ModulePath(manifest), nil
}
