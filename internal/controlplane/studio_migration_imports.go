// A migration assigns each service its own repairs. An isolated branch still
// contains every other service's original files until the branches assemble.
package controlplane

import (
	"context"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
)

// studioMigrationScope names the reviewed services that the saved migration
// must document. An active checkout is needed to grant work for those repairs.
type studioMigrationScope struct {
	binding  *repositoryMigration
	services []string
}

// importMigration finds the active migration for the checked starting commit.
// The caller holds the card lock and matches the separate migration card
// before reading any evidence.
func (c *ControlPlane) importMigration(commit string) (migrationAuthorization, savedAdoption, error) {
	saved, err := c.cards.loadAdoption()
	if err != nil || string(saved.BaselineTarget.Commit) != commit {
		return migrationAuthorization{}, savedAdoption{}, err
	}
	start, err := c.migrationForReviewedAdoption(saved)
	return start, saved, err
}

// migrationForReviewedAdoption matches the passing check to the owner's
// saved intent. It reads no live Git state. The caller holds the card lock.
func (c *ControlPlane) migrationForReviewedAdoption(saved savedAdoption) (migrationAuthorization, error) {
	if saved.ServiceImports == nil || saved.Baseline == nil || saved.Baseline.State != "passed" ||
		saved.Baseline.Commit != saved.BaselineTarget.Commit {
		return migrationAuthorization{}, nil
	}
	starts, err := c.migrationAuthorizations()
	if err != nil {
		return migrationAuthorization{}, err
	}
	start, err := activeMigration(starts)
	if err != nil || start.binding == nil || start.feature != nil && !briefNeedsMigration(*start.feature) ||
		!c.sameAdoptionTarget(start.binding.Target, saved.BaselineTarget) {
		return migrationAuthorization{}, err
	}
	return start, nil
}

// migrationSpecificationScope reads requirements for the exact migration card
// from the saved baseline and the reviewed imports. Switching branches cannot
// remove a required service specification. The caller holds the card lock.
func (c *ControlPlane) migrationSpecificationScope(revision storedRevision) (studioMigrationScope, error) {
	if !revision.evaluation.hasEvaluation(revision.systemEval) {
		return studioMigrationScope{}, nil
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return studioMigrationScope{}, err
	}
	start, err := c.migrationForReviewedAdoption(saved)
	if err != nil || start.binding == nil || start.changeID != revision.card.ChangeID {
		return studioMigrationScope{}, err
	}
	issues, err := c.reviewedSourceIssues(saved)
	if err != nil {
		return studioMigrationScope{}, err
	}
	workflow, err := c.cards.agreementWorkflow(revision.systemEval, revision.evaluation)
	if err != nil {
		return studioMigrationScope{}, err
	}
	return studioMigrationScope{
		binding: start.binding, services: migrationServices(issues, workflow.Services.Keys()),
	}, nil
}

// permitsAgreementRepairs checks live checkout authority separately from the
// saved specification requirements. The original branch and commit must both
// be checked out before migration repairs can count as Agreement work.
func (scope studioMigrationScope) permitsAgreementRepairs(ctx context.Context) (bool, error) {
	migration := scope.binding
	if migration == nil || len(scope.services) == 0 {
		return false, nil
	}
	raw, err := runGitRead(ctx, migration.Repo, "for-each-ref", "--format=%(HEAD) %(objectname)", "--", migration.Ref)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(raw)) != "* "+string(migration.Target.Commit) {
		return false, nil
	}
	root, err := openSavedAdoptionRoot(migration.Target)
	if err != nil {
		return false, err
	}
	if err := root.Close(); err != nil {
		return false, err
	}
	return true, nil
}

// migrationSourceIssues reads the initial check only for the separate migration
// agreement on the owner's original branch, commit and physical module.
func (c *ControlPlane) migrationSourceIssues(
	repo, prefix string, target buildTarget,
) ([]importguard.SourceIssue, error) {
	c.mu.RLock()
	start, saved, err := c.importMigration(target.ProjectCommit)
	c.mu.RUnlock()
	if err != nil || start.binding == nil {
		return nil, err
	}
	migration := start.binding
	if migration.Repo != repo || migration.Prefix != strings.TrimSuffix(prefix, "/") ||
		migration.Ref != "refs/heads/"+target.ProjectBranch {
		return nil, nil
	}
	if !slices.ContainsFunc(target.Agreements, func(a buildAgreement) bool { return a.ChangeID == start.changeID }) {
		return nil, nil
	}
	return c.migrationEvidence(saved)
}

// migrationEvidence checks the original directory's identity before using the
// owner's initial scan to request repairs or defer them to a sibling branch.
func (c *ControlPlane) migrationEvidence(saved savedAdoption) ([]importguard.SourceIssue, error) {
	module := saved.BaselineTarget
	root, err := openSavedAdoptionRoot(module)
	if err != nil {
		return nil, err
	}
	if err := root.Close(); err != nil {
		return nil, err
	}
	return c.reviewedSourceIssues(saved)
}

// migrationServices names the affected services still in the design. A file
// with no owner never gives a Builder permission to work outside its service.
func migrationServices(issues []importguard.SourceIssue, serviceKeys []string) []string {
	if len(issues) == 0 || len(serviceKeys) == 0 {
		return nil
	}
	owners := make(map[string]bool)
	for _, issue := range issues {
		owners[issue.Service] = true
	}
	var services []string
	for _, key := range serviceKeys {
		if owners[key] {
			services = append(services, key)
		}
	}
	return services
}

// evaluatedServiceKeys names a live evaluation's services in declaration order.
func evaluatedServiceKeys(design *designeval.SystemEvaluation) []string {
	if design == nil {
		return nil
	}
	keys := make([]string, 0, len(design.ServiceContracts))
	for _, contract := range design.ServiceContracts {
		keys = append(keys, contract.ServiceKey)
	}
	return keys
}

// sliceCheckTarget pairs the published base with its actual assignments.
// A queued successor cannot grant exceptions to a check on this base.
func (build buildFile) sliceCheckTarget() buildTargetTransition {
	target := buildTarget{ProjectCommit: build.Base}
	if n := len(build.Targets); n > 0 {
		target = build.Targets[n-1].buildTarget
	}
	services := make([]string, len(build.Slices))
	for i, slice := range build.Slices {
		services[i] = slice.ServiceKey
	}
	return buildTargetTransition{buildTarget: target, BaseCommit: build.CurrentBaseCommit(), Services: services}
}

// sliceServiceImports defers only exact findings that another assigned Builder
// must repair on a separate branch. The assembled check has no such exception.
func (c *ControlPlane) sliceServiceImports(
	ctx context.Context, repo, prefix string, target buildTargetTransition, service string,
) ([]importguard.SourceIssue, error) {
	issues, err := c.migrationSourceIssues(repo, prefix, target.buildTarget)
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 {
		return c.approvedServiceImports(ctx, repo, prefix, target.ProjectCommit)
	}
	return slices.DeleteFunc(issues, func(issue importguard.SourceIssue) bool {
		return issue.Service == "" || issue.Service == service || !slices.Contains(target.Services, issue.Service)
	}), nil
}
