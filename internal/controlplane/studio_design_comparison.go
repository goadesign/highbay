// This file selects the stored design Studio compares with a proposal.
package controlplane

import (
	"context"
	"maps"

	"github.com/goadesign/highbay/internal/designeval"
)

// studioComparisonBaseline selects the comparison mode ("none", "base_commit",
// or "confirmed_revision"), optional 40-hex base commit SHA, and baseline
// SystemEvaluation and design commit for targetRev under c.mu so GetStudioSnapshot
// and ConfirmIntent evaluate Agreement and StudioChanges against one baseline.
func (c *ControlPlane) studioComparisonBaseline(
	ctx context.Context,
	record storedChangeCard,
	targetRev storedRevision,
	adopting bool,
) (studioBaseline, error) {
	baseline, err := c.studioDesignComparison(ctx, record, targetRev, adopting)
	if err != nil || record.card == nil || targetRev.card.Status != StatusNeedsConfirmation {
		return baseline, err
	}
	baseline.repairsArchitecture, baseline.repairBlocker, err = c.assessArchitectureRepair(ctx, targetRev)
	return baseline, err
}

// studioDesignComparison locates the stored design and workflow to compare
// with the selected revision, including after a build is dropped.
func (c *ControlPlane) studioDesignComparison(
	ctx context.Context, record storedChangeCard, targetRev storedRevision, adopting bool,
) (studioBaseline, error) {
	migration, err := c.migrationSpecificationScope(targetRev)
	if err != nil {
		return studioBaseline{}, err
	}
	if adopting && record.evaluation.hasEvaluation(record.systemEval) {
		// Recovery compares an unchanged agreed design with the commit the new
		// draft came from. Without a usable baseline, it still compares against
		// the confirmed revision in force.
		if targetRev.madeFrom != nil && targetRev.madeFrom.Start.Dropped != nil &&
			targetRev.baselineCommit != "" &&
			maps.Equal(record.designDeps, targetRev.designDeps) {
			workflow, err := c.cards.agreementWorkflow(targetRev.baselineEval, targetRev.baselineEvaluation)
			if err != nil {
				return studioBaseline{}, err
			}
			usableBaseline := targetRev.baselineDesignCommit == "" ||
				(workflow != nil && workflow.Outcome != designeval.OutcomeFailed)
			if usableBaseline {
				provenance, _, err := c.cards.loadMadeFrom()
				if err != nil {
					return studioBaseline{}, err
				}
				if draftedBeforeDrop(record, provenance) && targetRev.madeFrom.Start.Write == provenance.Start.Write {
					// A refreshed checksum file does not change the authored design,
					// its module requirements, or the separately checked design graph.
					paths, err := c.cards.changedDesignCommitPaths(ctx, record.designCommit, targetRev.designCommit)
					if err != nil {
						return studioBaseline{}, err
					}
					if len(paths) == 0 || len(paths) == 1 && paths[0] == "go.sum" {
						baseline := projectComparisonBaseline(targetRev.baselineEval, targetRev.baselineEvaluation, workflow,
							targetRev.baselineDesignCommit, targetRev.baselineCommit, migration)
						baseline.recoversDroppedAgreement = true
						return baseline, nil
					}
				}
			}
		}
		workflow, err := c.cards.agreementWorkflow(record.systemEval, record.evaluation)
		if err != nil {
			return studioBaseline{}, err
		}
		return studioBaseline{
			state:        baselineStateOf(workflow, record.designCommit),
			comparedWith: "confirmed_revision", evaluation: record.systemEval, binding: record.evaluation,
			workflow: workflow, designCommit: record.designCommit, migration: migration,
		}, nil
	}

	eval := targetRev.baselineEval
	binding := targetRev.baselineEvaluation
	src := targetRev.baselineDesignCommit
	commit := targetRev.baselineCommit
	if !binding.hasEvaluation(eval) && targetRev.madeFrom == nil &&
		record.baselineEvaluation.hasEvaluation(record.baselineEval) {
		eval = record.baselineEval
		binding = record.baselineEvaluation
		src = record.baselineDesignCommit
		commit = record.baselineCommit
	}
	workflow, err := c.cards.agreementWorkflow(eval, binding)
	if err != nil {
		return studioBaseline{}, err
	}
	if commit == "" && workflow != nil {
		if targetRev.madeFrom != nil && targetRev.madeFrom.projectCommit() != "" {
			commit = targetRev.madeFrom.projectCommit()
		} else if targetRev.madeFrom == nil && record.madeFrom != nil && record.madeFrom.projectCommit() != "" {
			commit = record.madeFrom.projectCommit()
		}
	}
	return projectComparisonBaseline(eval, binding, workflow, src, commit, migration), nil
}
