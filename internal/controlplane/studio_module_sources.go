// This file pins a Studio evaluation's replacement source to its Git commit.
package controlplane

import (
	"context"
	"errors"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
)

// evaluateSystemAt evaluates authored files with the replacement source at
// commit. A new project without a commit cannot supply committed replacements.
func (c *ControlPlane) evaluateSystemAt(
	ctx context.Context, repo, prefix, commit string, authored, manifests map[string]string,
) (_ *designeval.SystemEvaluation, err error) {
	snapshot := designeval.SystemSnapshot{Authored: authored, Manifests: manifests}
	if commit != "" {
		source := gitread.NewModuleSource(ctx, repo, prefix, commit)
		defer func() { err = errors.Join(err, source.Close()) }()
		snapshot.Source = source
	}
	return c.evaluator.EvaluateSystem(ctx, snapshot)
}
