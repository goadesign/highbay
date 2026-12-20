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

// importMigration finds the active migration for the checked starting commit.
// The caller holds the card lock and matches the separate migration card
// before reading any evidence.
func (c *ControlPlane) importMigration(commit string) (briefRecord, savedAdoption, error) {
	saved, err := c.cards.loadAdoption()
	if err != nil || saved.ServiceImports == nil || saved.Baseline == nil || saved.Baseline.State != "passed" ||
		saved.Baseline.Commit != saved.BaselineTarget.Commit || string(saved.BaselineTarget.Commit) != commit {
		return briefRecord{}, savedAdoption{}, err
	}
	feature, found, err := c.savedRepositoryMigration()
	if err != nil || !found || !briefNeedsMigration(feature) || !c.sameAdoptionTarget(feature.Delivery.Migration.Target, saved.BaselineTarget) {
		return briefRecord{}, savedAdoption{}, err
	}
	return feature, saved, nil
}

// agreementMigrationServices lets the migration use its checked implementation
// changes as work for Agreement. The caller holds the card lock.
func (c *ControlPlane) agreementMigrationServices(
	ctx context.Context, revision storedRevision, commit string,
) ([]string, error) {
	if (revision.systemEval == nil && revision.evaluation.ref == nil) || commit == "" {
		return nil, nil
	}
	feature, saved, err := c.importMigration(commit)
	if err != nil || feature.Delivery == nil || migrationChangeID(feature) != revision.card.ChangeID {
		return nil, err
	}
	migration := feature.Delivery.Migration
	ref, err := existingStarterBranch(ctx, migration.Repo)
	if err != nil || ref != migration.Ref {
		return nil, err
	}
	issues, err := c.migrationEvidence(saved)
	if err != nil {
		return nil, err
	}
	workflow, err := c.cards.agreementWorkflow(revision.systemEval, revision.evaluation)
	if err != nil {
		return nil, err
	}
	return migrationServices(issues, workflow.Services.Keys()), nil
}

// migrationSourceIssues reads the initial check only for the separate migration
// agreement on the owner's original branch, commit and physical module.
func (c *ControlPlane) migrationSourceIssues(
	repo, prefix string, target buildTarget,
) ([]importguard.SourceIssue, error) {
	c.mu.RLock()
	feature, saved, err := c.importMigration(target.ProjectCommit)
	c.mu.RUnlock()
	if err != nil || feature.Delivery == nil {
		return nil, err
	}
	migration := feature.Delivery.Migration
	if migration.Repo != repo || migration.Prefix != strings.TrimSuffix(prefix, "/") ||
		migration.Ref != "refs/heads/"+target.ProjectBranch {
		return nil, nil
	}
	id := migrationChangeID(feature)
	if !slices.ContainsFunc(target.Agreements, func(a buildAgreement) bool { return a.ChangeID == id }) {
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
