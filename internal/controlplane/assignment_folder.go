// This file resolves the builder's working folder within its copy.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/testwriter"
)

// builderCopyFolder resolves the project repository root, the builder's
// working folder inside .highbay-build (<workspace>/.highbay-build/<prefix>), and
// the copy root (<workspace>/.highbay-build).
func builderCopyFolder(
	ctx context.Context, workspace string,
) (repo, folder, copyRoot string, err error) {
	if workspace == "" {
		return "", "", "", errors.New("no builder working folder is bound")
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return "", "", "", err
	}
	copyRoot = filepath.Join(workspace, testwriter.BuilderRole.Folder)
	folder = filepath.Join(copyRoot, filepath.FromSlash(prefix))
	return repo, folder, copyRoot, nil
}

// validateBuilderFolder verifies the physical module remains in the builder's
// copy. Callers hold workspaceMu and establish ownership before the read.
func validateBuilderFolder(folder, root string) error {
	if folder == "" {
		return errors.New("no builder working folder is bound")
	}
	physicalRoot, err := abspath.Eval(root)
	if err != nil {
		return fmt.Errorf("resolve builder copy: %w", err)
	}
	physicalFolder, err := abspath.Eval(folder)
	if err != nil {
		return fmt.Errorf("resolve builder module: %w", err)
	}
	if rel, err := filepath.Rel(physicalRoot, physicalFolder); err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("module directory %s is outside source directory %s", physicalFolder, physicalRoot)
	}
	return nil
}
