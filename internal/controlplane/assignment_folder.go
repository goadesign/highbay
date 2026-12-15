// This file resolves the builder's working folder within its copy.
package controlplane

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/goadesign/highbay/internal/abspath"
)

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
