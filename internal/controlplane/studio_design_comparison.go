// This file selects the stored design Studio compares with a proposal.
package controlplane

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/goadesign/highbay/internal/designeval"
)

// studioComparisonBaseline selects the saved comparison for Agreement and
// records any distinct Changes view before the card can be updated. It also
// checks whether the proposal qualifies for Flow reuse after a repair or a
// source-only refresh. The caller holds c.mu.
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
	selected := targetRev.madeFrom.reviewedProjectCommit()
	if adopting && baseline.comparedWith == "confirmed_revision" && selected != "" && record.madeFrom != nil &&
		selected != record.madeFrom.projectCommit() &&
		slices.Equal(changeRevisions(record.card.BasedOn), changeRevisions(targetRev.card.BasedOn)) {
		baseline.refreshPreservesRequest = samePublishedBehavior(record.revisionInForce(), targetRev)
	}
	baseline.repairsArchitecture, baseline.repairBlocker, err = c.assessArchitectureRepair(ctx, targetRev)
	return baseline, err
}

// studioDesignComparison selects the baseline for Agreement's checks. If the
// saved proposal reconciles the earlier Agreement with landed predecessors,
// coverage compares the proposal with that committed design. The Changes view
// and waived reviews still compare the same proposal with the prior Agreement.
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
		confirmed := studioBaseline{
			state:        baselineStateOf(workflow, record.designCommit),
			comparedWith: "confirmed_revision", evaluation: record.systemEval, binding: record.evaluation,
			workflow: workflow, designCommit: record.designCommit, migration: migration,
		}
		agreed := record.agreedRevision()
		if agreed != "" && targetRev.madeFrom != nil && targetRev.madeFrom.ReconcilesAgreement == agreed &&
			samePublishedBehavior(record.revisionInForce(), targetRev) {
			projectWorkflow, err := c.cards.agreementWorkflow(targetRev.baselineEval, targetRev.baselineEvaluation)
			if err != nil {
				return studioBaseline{}, err
			}
			if !workflowHasCompleteFlow(projectWorkflow) {
				return studioBaseline{}, errors.New("the reconciled proposal is missing its evaluated project baseline")
			}
			project := projectComparisonBaseline(targetRev.baselineEval, targetRev.baselineEvaluation, projectWorkflow,
				targetRev.baselineDesignCommit, targetRev.baselineCommit, migration)
			project.changesFrom = &confirmed
			return project, nil
		}
		return confirmed, nil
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

// forDesignChanges returns the saved comparison the owner saw on the proposal.
func (baseline studioBaseline) forDesignChanges() studioBaseline {
	if baseline.changesFrom != nil {
		return *baseline.changesFrom
	}
	return baseline
}
