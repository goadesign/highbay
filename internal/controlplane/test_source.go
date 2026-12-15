// This file selects the tests a Build can run from its pinned inputs.
package controlplane

import (
	"context"
	"errors"
	"path"
	"path/filepath"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/scaffold"
)

type testSource string

const (
	// testSourceStoredEvaluator selects the configured operator-run evaluator.
	testSourceStoredEvaluator testSource = "stored_evaluator"
	// testSourceStarterLayout selects the eval/ module in the exact Build base.
	testSourceStarterLayout testSource = "starter_layout"
	// maxLayoutFileBytes bounds individual authored module files.
	maxLayoutFileBytes = 1 << 20
)

// buildTestSource checks the pinned project and agreed design before accepting
// Build work. An existing project suite takes precedence over the draft seed.
func (c *ControlPlane) buildTestSource(
	ctx context.Context, repo, prefix, projectCommit, designCommit string,
) (testSource, error) {
	if c.storedEvaluator() {
		return testSourceStoredEvaluator, nil
	}
	if _, err := starterLayoutAt(ctx, repo, projectCommit, prefix, path.Join(prefix, scaffold.SuiteDir), testWriterActs); err == nil {
		return testSourceStarterLayout, nil
	} else if !isLayoutRefusal(err) {
		return "", err
	}
	kind, err := gitEntry(ctx, repo, projectCommit, path.Join(prefix, scaffold.SuiteDir))
	if err != nil {
		return "", err
	}
	if kind != gitMissing {
		return "", genhighbay.MakeNoTestLayout(errors.New(draftSuiteConflict))
	}
	if designCommit != "" {
		designRepo := filepath.Join(c.cards.dir, designRepoName)
		if _, err := starterLayoutAt(ctx, designRepo, designCommit, ".", scaffold.SuiteDir, testWriterActs); err == nil {
			return testSourceStarterLayout, nil
		} else if !isLayoutRefusal(err) {
			return "", err
		}
	}
	return "", genhighbay.MakeNoTestLayout(errors.New("This project has neither stored verification settings nor Highbay's test layout. Refresh the draft and agree to the updated design, or configure an evaluator with highbay verification set, then build again."))
}

// buildSuiteLayout reads a published Build base for both preparing and checking
// Tester work. The owner's checkout only locates the repository.
func (c *ControlPlane) buildSuiteLayout(
	ctx context.Context, base string,
) (scaffold.Layout, string, error) {
	workspace, repo, prefix, err := c.boundBuildRepository(ctx)
	if err != nil {
		return scaffold.Layout{}, workspace, err
	}
	layout, err := starterLayoutAt(ctx, repo, base, prefix, path.Join(prefix, scaffold.SuiteDir), testWriterActs)
	return layout, workspace, err
}

// boundBuildRepository locates project Git objects after verifying the
// still-bound directory identity. A replacement checkout cannot supply a base.
func (c *ControlPlane) boundBuildRepository(ctx context.Context) (workspace, repo, prefix string, retErr error) {
	workspace, dev, ino := c.currentWorkspaceTarget()
	_, root, err := openModuleRootWithIdentity(workspace, dev, ino)
	if err != nil {
		return workspace, "", "", err
	}
	repo, prefix, err = resolveStarterRepo(ctx, workspace)
	return workspace, repo, prefix, errors.Join(err, root.Close())
}

// isLayoutRefusal recognizes a commit that cannot supply a Highbay suite.
func isLayoutRefusal(err error) bool {
	var refusal *layoutRefusal
	return errors.As(err, &refusal)
}

// storedEvaluator reports the configured evaluator without reading
// any file: this control plane verifies every change with the evaluator the
// operator stored with `highbay verification set` (Options.Verification). The
// project server binds that exactly when the project has stored verification
// settings. Reads of a build use it to show that no test writer is used.
func (c *ControlPlane) storedEvaluator() bool {
	_, ok := c.verifier.(storedVerification)
	return ok
}
