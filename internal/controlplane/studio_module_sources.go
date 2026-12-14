// This file pins a Studio evaluation's replacement source to its Git commit.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"slices"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
)

// evaluateSystemAt evaluates authored files with the replacement source at
// commit. A new project without a commit cannot supply committed replacements.
func (c *ControlPlane) evaluateSystemAt(
	ctx context.Context, repo, prefix, commit, capturedDesign string, authored, manifests map[string]string,
) (_ *designeval.SystemEvaluation, err error) {
	snapshot := designeval.SystemSnapshot{Authored: authored, Manifests: manifests}
	if commit != "" {
		source := gitread.NewModuleSource(ctx, repo, prefix, commit)
		defer func() { err = errors.Join(err, source.Close()) }()
		snapshot.Source = source
	}
	if capturedDesign != "" {
		source := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", capturedDesign)
		defer func() { err = errors.Join(err, source.Close()) }()
		snapshot.Embedded = source
	}
	return c.evaluator.EvaluateSystem(ctx, snapshot)
}

// changedEmbeddedDesignPaths compares the selected inputs, including files
// newly matched by an unchanged glob. Only path and content determine changes.
func changedEmbeddedDesignPaths(
	ctx context.Context, before map[string]string, beforeSource designeval.ModuleSource,
	after map[string]string, afterSource designeval.ModuleSource,
) ([]string, error) {
	original, err := embeddedDesignHashes(ctx, before, beforeSource)
	if err != nil {
		return nil, err
	}
	current, err := embeddedDesignHashes(ctx, after, afterSource)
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
	ctx context.Context, authored map[string]string, source designeval.ModuleSource,
) (map[string]string, error) {
	paths, err := designeval.EmbeddedDesignPaths(ctx, authored, source)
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
