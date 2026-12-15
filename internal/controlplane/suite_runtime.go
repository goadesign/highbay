// This file reads the Highbay runtime required by a build's generated suite.
package controlplane

import (
	"context"
	"errors"
	"path"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/buildversion"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// errSuiteRebuildRequired tells the owner to start a Build with a Tester.
var errSuiteRebuildRequired = errors.New(verifyrun.RebuildOutdatedSuite)

// suiteRuntimeUpdateAt checks the pinned suite manifest before assigning work.
// The suite's executable independently declares the version it runs with.
func (c *ControlPlane) suiteRuntimeUpdateAt(
	ctx context.Context, repo, prefix, commit string,
) (*verify.SuiteRuntimeUpdate, error) {
	if c.highbayVersion == "" || c.storedEvaluator() {
		return nil, nil
	}
	name := path.Join(prefix, scaffold.SuiteDir, "go.mod")
	content, found, err := readGitBlob(ctx, repo, commit, name)
	if err != nil || !found {
		return nil, err
	}
	manifest, err := modfile.ParseLax(name, content, nil)
	if err != nil {
		return nil, err
	}
	current := ""
	for _, require := range manifest.Require {
		if require.Mod.Path == buildversion.Module {
			current = require.Mod.Version
			break
		}
	}
	required := current
	for _, replacement := range manifest.Replace {
		if replacement.Old.Path != buildversion.Module ||
			(replacement.Old.Version != "" && replacement.Old.Version != required) {
			continue
		}
		current = ""
		if replacement.New.Path == buildversion.Module {
			current = replacement.New.Version
		}
		if replacement.Old.Version != "" {
			break
		}
	}
	if current != "" && semver.Compare(current, c.highbayVersion) >= 0 {
		return nil, nil
	}
	return &verify.SuiteRuntimeUpdate{Current: current, Required: c.highbayVersion}, nil
}

// suiteRuntimeUpdateResult exposes the same versions in work and run results.
func suiteRuntimeUpdateResult(
	update *verify.SuiteRuntimeUpdate, usesExistingSuite bool,
) *genhighbay.SuiteRuntimeUpdate {
	if update == nil {
		return nil
	}
	result := &genhighbay.SuiteRuntimeUpdate{Recovery: "update_suite"}
	if usesExistingSuite {
		result.Recovery = "rebuild"
	}
	if update.Current != "" {
		result.Current = new(update.Current)
	}
	if update.Required != "" {
		result.Required = new(update.Required)
	}
	return result
}
