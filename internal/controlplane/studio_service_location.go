// This file reads service locations and package ownership from the exact
// commit used by a Build.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
)

// verifiedServiceLocations records the accepted base paths for the services
// that passed their slice checks. Repair can read late diagnostics after the
// build advances without interpreting them against newer service directories.
func verifiedServiceLocations(
	ctx context.Context, workspace string, build buildFile,
) (map[string]importguard.ServiceLocation, error) {
	services := build.checkedServiceKeys()
	if !build.StudioBuild || len(services) == 0 {
		return nil, nil
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, err
	}
	_, inventory, err := readStudioImportInventory(work, repo, prefix, build.CurrentBaseCommit())
	if err != nil {
		return nil, err
	}
	locations := make(map[string]importguard.ServiceLocation, len(services))
	for _, key := range services {
		service, found := inventory[key]
		if !found {
			return nil, fmt.Errorf("%s does not declare checked service %q", importguard.InventoryPath, key)
		}
		locations[key] = service.ServiceLocation
	}
	return locations, nil
}

// readStudioServiceLocation returns one service's implementation and
// composition from the base selected for its working copy.
func readStudioServiceLocation(
	ctx context.Context, repo, prefix, baseCommit, serviceKey string,
) (importguard.ServiceLocation, error) {
	_, inventory, err := readStudioImportInventory(ctx, repo, prefix, baseCommit)
	if err != nil {
		return importguard.ServiceLocation{}, err
	}
	service, found := inventory[serviceKey]
	if !found {
		return importguard.ServiceLocation{}, fmt.Errorf("%s does not declare service %q", importguard.InventoryPath, serviceKey)
	}
	return service.ServiceLocation, nil
}

// readStudioBaseCheckInputs reads immutable gen/highbay_imports.json and go.mod
// from baseCommit and verifies that serviceKey is declared in the inventory.
func readStudioBaseCheckInputs(
	ctx context.Context, repo, prefix, baseCommit, serviceKey string,
) (invBytes, goModBytes []byte, baseModules []string, location importguard.ServiceLocation, err error) {
	invBytes, inventory, err := readStudioImportInventory(ctx, repo, prefix, baseCommit)
	if err != nil {
		return nil, nil, nil, location, err
	}
	service, found := inventory[serviceKey]
	if !found {
		return nil, nil, nil, location, fmt.Errorf("%s does not declare service %q", importguard.InventoryPath, serviceKey)
	}
	cleanPrefix := strings.Trim(filepath.ToSlash(prefix), "/")
	goModPath := path.Join(cleanPrefix, "go.mod")
	goModBytes, hasGoMod, err := readGitBlob(ctx, repo, baseCommit, goModPath)
	if err != nil {
		return nil, nil, nil, location, err
	}
	if !hasGoMod {
		return nil, nil, nil, location, fmt.Errorf("Studio base commit %s is missing go.mod", baseCommit[:min(12, len(baseCommit))])
	}
	files, err := lsCommittedTreeEntries(ctx, repo, baseCommit, cleanPrefix)
	if err != nil {
		return nil, nil, nil, location, err
	}
	return invBytes, goModBytes, nestedModuleDirs(files), service.ServiceLocation, nil
}

// readStudioImportInventory decodes the authority for a build's paths and
// returns the pinned encoding for the containerized import check.
func readStudioImportInventory(
	ctx context.Context, repo, prefix, baseCommit string,
) ([]byte, importguard.Inventory, error) {
	if baseCommit == "" {
		return nil, nil, errors.New("Studio build is missing base commit")
	}
	invPath := path.Join(strings.Trim(filepath.ToSlash(prefix), "/"), importguard.InventoryPath)
	invBytes, found, err := readGitBlob(ctx, repo, baseCommit, invPath)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, fmt.Errorf("Studio base commit %.12s is missing %s", baseCommit, invPath)
	}
	inventory, err := importguard.ParseInventory(invBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse Studio base %s: %w", invPath, err)
	}
	return invBytes, inventory, nil
}

// generateAtProjectCommit checks an updated design using the service packages
// in the exact workspace commit on which the design was made.
func (c *ControlPlane) generateAtProjectCommit(
	ctx context.Context, repo, prefix, commit string, module designeval.ModuleSnapshot,
) (_ map[string][]byte, retErr error) {
	scratch, err := os.MkdirTemp(c.cards.dir, "design-generation-")
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(scratch)) }()
	tree := filepath.Join(scratch, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return nil, err
	}
	if err := exportCommitToDir(ctx, repo, commit, filepath.Join(scratch, "index"), tree); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Join(tree, filepath.FromSlash(prefix)))
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	return c.evaluator.GenerateRepository(ctx, root, module)
}

// buildNeedsServiceLocations reports the previous inventory format, whose
// published commit can only be repaired by preparing a new base.
func buildNeedsServiceLocations(
	ctx context.Context, repo, prefix string, saved buildFile,
) bool {
	if !saved.StudioBuild || saved.CurrentBaseCommit() == "" ||
		len(saved.PendingTargets) != 0 || saved.PendingBaseGen != nil {
		return false
	}
	_, _, err := readStudioImportInventory(ctx, repo, prefix, saved.CurrentBaseCommit())
	return errors.Is(err, importguard.ErrServiceLocationsMissing)
}
