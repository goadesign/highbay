// This file pins a Studio evaluation's replacement source to its Git commit.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
)

// errCommittedModuleManifestMissing means the selected commit must supply a manifest before Go can select its dependencies.
var errCommittedModuleManifestMissing = errors.New("committed module manifest missing")

// committedModuleFloors checks the exact dependency graph of the module at
// prefix in commit of repo, without staging or evaluating its authored design.
// ev runs Go: the server's evaluator for a repair's direct probes, and the
// check helper's own evaluator for the saved dependency check, so both read
// the same committed manifests and local replacements and apply one policy.
func committedModuleFloors(
	ctx context.Context, ev *designeval.Evaluator, repo, prefix, commit string,
) (_ *genhighbay.DependencyFloorBlock, err error) {
	manifests := make(map[string]string, 2)
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, found, err := readGitBlob(ctx, repo, commit, path.Join(prefix, name))
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: the selected commit has no %s", errCommittedModuleManifestMissing, name)
		}
		manifests[name] = string(raw)
	}
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	defer func() { err = errors.Join(err, source.Close()) }()
	floors, err := ev.InspectModuleFloors(ctx, manifests, source)
	if err != nil {
		return nil, err
	}
	return dependencyFloorBlock(floors), nil
}

// dependencyFloorBlock gives Discover and Current design the same version rows.
func dependencyFloorBlock(floors []designeval.ModuleFloorBlock) *genhighbay.DependencyFloorBlock {
	if len(floors) == 0 {
		return nil
	}
	modules := make([]*genhighbay.ModuleFloorBlock, 0, len(floors))
	for _, floor := range floors {
		modules = append(modules, &genhighbay.ModuleFloorBlock{
			Module: floor.Module, ResolvedVersion: floor.ResolvedVersion, Floor: floor.UpdateVersion,
		})
	}
	return &genhighbay.DependencyFloorBlock{Modules: modules}
}

// evaluateSystemAt evaluates authored files with the replacement source at
// commit. A new project without a commit cannot supply committed replacements.
// The supplied snapshot identifies the selected Goa entry and authored files.
func (c *ControlPlane) evaluateSystemAt(
	ctx context.Context, repo, prefix, commit, capturedDesign string, snapshot designeval.SystemSnapshot,
) (_ *designeval.SystemEvaluation, err error) {
	snapshot, closeSources := c.systemEvaluationSources(ctx, repo, prefix, commit, capturedDesign, snapshot)
	defer func() { err = errors.Join(err, closeSources()) }()
	return c.evaluator.EvaluateSystem(ctx, snapshot)
}

// evaluateSystemPackagePlanAt observes the service rules while the authorized
// draft or original design is already being evaluated at its pinned source.
func (c *ControlPlane) evaluateSystemPackagePlanAt(
	ctx context.Context, repo, prefix, commit, capturedDesign string, snapshot designeval.SystemSnapshot,
) (_ *designeval.SystemEvaluation, _ designeval.ServicePackagePlan, err error) {
	snapshot, closeSources := c.systemEvaluationSources(ctx, repo, prefix, commit, capturedDesign, snapshot)
	defer func() { err = errors.Join(err, closeSources()) }()
	return c.evaluator.EvaluateSystemPackagePlan(ctx, snapshot)
}

// systemEvaluationSources opens replacement and embedded files at the commits
// the evaluator is authorized to read. The caller closes these source readers.
func (c *ControlPlane) systemEvaluationSources(
	ctx context.Context, repo, prefix, commit, capturedDesign string, snapshot designeval.SystemSnapshot,
) (designeval.SystemSnapshot, func() error) {
	var sources []*gitread.ModuleSource
	if commit != "" {
		source := gitread.NewModuleSource(ctx, repo, prefix, commit)
		sources = append(sources, source)
		snapshot.Source = source
	}
	if capturedDesign != "" {
		source := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", capturedDesign)
		sources = append(sources, source)
		snapshot.Embedded = source
	}
	return snapshot, func() error {
		var err error
		for _, source := range sources {
			err = errors.Join(err, source.Close())
		}
		return err
	}
}

// changedEmbeddedDesignPaths compares the selected inputs, including files
// newly matched by an unchanged glob. Only path and content determine changes.
func changedEmbeddedDesignPaths(
	ctx context.Context, before map[string]string, beforeSource designeval.ModuleSource,
	after map[string]string, afterSource designeval.ModuleSource, entryDir string,
) ([]string, error) {
	original, err := embeddedDesignHashes(ctx, before, beforeSource, entryDir)
	if err != nil {
		return nil, err
	}
	current, err := embeddedDesignHashes(ctx, after, afterSource, entryDir)
	if err != nil {
		return nil, err
	}
	var changed []string
	for name, digest := range original {
		if current[name] != digest {
			changed = append(changed, name)
		}
	}
	for name := range current {
		if _, existed := original[name]; !existed {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed, nil
}

// embeddedDesignHashes streams the selected asset bytes and keeps their
// digests for comparison. The source can be a draft or an immutable Git tree.
func embeddedDesignHashes(
	ctx context.Context, authored map[string]string, source designeval.ModuleSource, entryDir string,
) (map[string]string, error) {
	paths, err := designeval.EmbeddedDesignPaths(ctx, authored, source, entryDir)
	if err != nil || len(paths) == 0 {
		return nil, err
	}
	hashes := make(map[string]string, len(paths))
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		digest, err := hashEmbeddedInput(source, name)
		if err != nil {
			return nil, err
		}
		hashes[name] = digest
	}
	return hashes, nil
}

// hashEmbeddedInput records exact file bytes without retaining their contents.
func hashEmbeddedInput(source designeval.ModuleSource, name string) (string, error) {
	file, err := source.OpenFile(name)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, readErr := io.Copy(hash, file)
	if err := errors.Join(readErr, file.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
