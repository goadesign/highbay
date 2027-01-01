// This file decides which evaluation diagnostics a person must act on for
// one proposal: documentation requirements scoped to affected services and
// unfinished-Flow draft notes removed. It never rewrites a diagnostic's
// message: the snapshot carries the evaluator's text for the Architect (the
// Skeptic reads the same snapshot), and the browser UI writes the person's
// sentence from the diagnostic's typed fields (designCheckPersonText).
package controlplane

import (
	"context"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
)

// studioReviewable determines whether the proposal can start a review at save.
// It uses the same specification requirements as Agreement but keeps the raw
// evaluation. Work reads publish only the review that was scheduled here.
func (c *ControlPlane) studioReviewable(
	ctx context.Context, record storedChangeCard, rev storedRevision, adopting bool,
) (bool, error) {
	if rev.evaluation.reviewable(rev.systemEval) {
		return true, nil
	}
	workflow := agreementWorkflowOf(rev.systemEval)
	if workflow == nil {
		return false, nil
	}
	withoutSpecifications := slices.DeleteFunc(slices.Clone(workflow.Diagnostics), isServiceSpecificationDiagnostic)
	if !studioEvaluationReviewable(workflow.Outcome, workflow.Flows, withoutSpecifications) {
		return false, nil
	}
	baseline, err := c.studioDesignComparison(ctx, record, rev, adopting)
	if err != nil {
		return false, err
	}
	changes, _, err := c.authoredAgreementServiceChanges(ctx, baseline, rev, workflow)
	if err != nil {
		return false, err
	}
	diagnostics := agreementDesignDiagnostics(baseline, workflow, changes, workflow.Diagnostics)
	return studioEvaluationReviewable(workflow.Outcome, workflow.Flows, diagnostics), nil
}

// agreementDesignDiagnostics selects the findings required by this comparison.
// The evaluator's saved diagnostics remain available for any later scope.
func agreementDesignDiagnostics(
	baseline studioBaseline, workflow *evaluationWorkflow, changes []designeval.ServiceChange,
	diagnostics []*genhighbay.StudioDesignDiagnostic,
) []*genhighbay.StudioDesignDiagnostic {
	if workflow == nil {
		return diagnostics
	}
	affected := affectedAgreementServices(
		baseline.state, workflow.Services.Keys(), workflow.Services.NewServiceCode, changes,
	)
	for _, service := range baseline.migration.services {
		affected[service] = true
	}
	return studioPersonDiagnostics(diagnostics, affected, uniqueUnfinishedFlowKeys(workflow.Flows))
}

// isServiceSpecificationDiagnostic identifies a requirement for the saved
// proposal's service specification or overview.
func isServiceSpecificationDiagnostic(d *genhighbay.StudioDesignDiagnostic) bool {
	return d != nil && d.Code == designdoc.CodeMissingServiceDoc
}

// studioPersonDiagnostics returns the diagnostics a person must act on for
// one proposal. Documentation requirements are scoped to affected services
// (the services this proposal changes) and unfinished-Flow draft notes are
// removed; every surviving diagnostic keeps the evaluator's message
// unchanged. Input diagnostics is the raw evaluation list; affected holds
// the changed service keys (never nil: an empty set means the view compares
// a design with itself); unfinishedFlows holds the keys of Flows still
// being drafted.
func studioPersonDiagnostics(
	diagnostics []*genhighbay.StudioDesignDiagnostic,
	affected, unfinishedFlows map[string]bool,
) []*genhighbay.StudioDesignDiagnostic {
	person := make([]*genhighbay.StudioDesignDiagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		if diagnostic == nil {
			continue
		}
		switch diagnostic.Code {
		case designdoc.CodeMissingServiceDoc:
			if studioDocDiagnosticApplies(diagnostic, affected) {
				person = append(person, diagnostic)
			}
		default:
			if !isExemptUnfinishedFlowDiagnostic(diagnostic, unfinishedFlows) {
				person = append(person, diagnostic)
			}
		}
	}
	return person
}

// studioDocDiagnosticApplies reports whether a missing_service_doc
// diagnostic concerns an affected service. The top-level index document
// (target "index") is required exactly when some service is affected;
// untouched services keep their missing documentation out of the card.
func studioDocDiagnosticApplies(
	diagnostic *genhighbay.StudioDesignDiagnostic,
	affected map[string]bool,
) bool {
	if diagnostic.TargetKey == nil || *diagnostic.TargetKey == "" {
		return true
	}
	target := *diagnostic.TargetKey
	if target == "index" {
		return len(affected) > 0
	}
	return affected[target]
}

// affectedAgreementServices identifies the services changed by a proposal.
// With no committed design every declared service counts as affected.
// An authored baseline also needs specifications for reserved service keys.
func affectedAgreementServices(
	state studioBaselineState, services, reserved []string, changes []designeval.ServiceChange,
) map[string]bool {
	affected := make(map[string]bool)
	if state == baselineNone {
		for _, service := range services {
			affected[service] = true
		}
		return affected
	}
	for _, change := range changes {
		affected[change.ServiceKey] = true
	}
	if state == baselineAuthored {
		for _, key := range reserved {
			affected[key] = true
		}
	}
	return affected
}

// unfinishedFlowKeysOf reports the unfinished Flow keys of an evaluation
// (nil-safe): draft notes scoped to these Flows stay out of the person's list.
func unfinishedFlowKeysOf(sysEval *designeval.SystemEvaluation) map[string]bool {
	if sysEval == nil {
		return map[string]bool{}
	}
	return uniqueUnfinishedFlowKeys(sysEval.Flows)
}
