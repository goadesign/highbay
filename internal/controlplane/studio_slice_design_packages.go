// This file checks package inputs the agreed design reads before Studio
// records evidence from Builder checks or carried work.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
)

// designPackageSliceRefusal compares changed paths to the exact Go and embed
// inputs read by the agreed design. Clean checks inspect the immutable slice
// commit. Dirty checks inspect the module the Builder is asking to check.
func (c *ControlPlane) designPackageSliceRefusal(
	ctx context.Context, ready builderReadyCopy, prefix, baseCommit, headCommit string,
	dirty bool, changed []string,
) (_ string, retErr error) {
	if len(designeval.ReadOnlyDesignPackages(ready.build.file.DesignDeps, ready.sliceServiceKey)) == 0 {
		return "", nil
	}
	base := gitread.NewModuleSource(ctx, ready.repo, prefix, baseCommit)
	defer func() { retErr = errors.Join(retErr, base.Close()) }()
	var candidate designeval.ModuleSource
	if dirty {
		root, err := os.OpenRoot(ready.folder)
		if err != nil {
			return "", err
		}
		defer func() { retErr = errors.Join(retErr, root.Close()) }()
		candidate = designeval.SourceFromRoot(root)
	} else {
		source := gitread.NewModuleSource(ctx, ready.repo, prefix, headCommit)
		defer func() { retErr = errors.Join(retErr, source.Close()) }()
		candidate = source
	}
	return c.changedSliceDesignPackage(ctx, base, candidate, ready.build.file.DesignDeps, ready.sliceServiceKey, changed)
}

// changedSliceDesignPackage applies the same edit rule to an active check and
// to checked work transferred onto another agreed build base.
func (c *ControlPlane) changedSliceDesignPackage(
	ctx context.Context, base, candidate designeval.ModuleSource, deps map[string]string, service string, changed []string,
) (string, error) {
	edit, err := designeval.ChangedDesignPackage(ctx, c.cards.dir, base, candidate,
		deps, service, changed)
	if err != nil || edit == nil {
		return "", err
	}
	return fmt.Sprintf(
		"%s: %s is read-only because the agreed design imports it. Report this to the Architect as a Design update.",
		edit.File, edit.Package,
	), nil
}
