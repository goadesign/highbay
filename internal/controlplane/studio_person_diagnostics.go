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

// scopeRevisionSpecifications binds an evaluated draft's service requirements
// to the baseline Agreement will use for this proposal. It returns a distinct
// evaluation when the scope changes, leaving the refresh's original evidence
// available to another proposal. The caller holds the card lock and supplies
// the freshly evaluated revision and its recorded design commit.
func (c *ControlPlane) scopeRevisionSpecifications(
	ctx context.Context, record storedChangeCard, revision storedRevision, adopting bool,
) (*designeval.SystemEvaluation, error) {
	eval := revision.systemEval
	if eval == nil || !slices.ContainsFunc(eval.Diagnostics, isServiceSpecificationDiagnostic) {
		return eval, nil
	}
	baseline, err := c.studioComparisonBaseline(ctx, record, revision, adopting)
	if err != nil {
		return nil, err
	}
	workflow := agreementWorkflowOf(eval)
	changes, err := c.agreementServiceChanges(ctx, baseline, revision, workflow)
	if err != nil {
		return nil, err
	}
	affected := affectedAgreementServices(
		baseline.state, workflow.Services.Keys(), workflow.Services.NewServiceCode, changes,
	)
	bound := *eval
	bound.Diagnostics = slices.DeleteFunc(slices.Clone(eval.Diagnostics),
		func(d *genhighbay.StudioDesignDiagnostic) bool {
			return isServiceSpecificationDiagnostic(d) && !studioDocDiagnosticApplies(d, affected)
		},
	)
	if len(bound.Diagnostics) == 0 && bound.Outcome == designeval.OutcomeSucceededWithDiagnostics {
		bound.Outcome = designeval.OutcomeSucceeded
	}
	return &bound, nil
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

// affectedServiceKeys returns the service keys a proposal changes relative
// to its baseline, following the baseline state fixed at construction: with
// no committed design (a new project) every proposed service is affected;
// with an evaluated or authored baseline exactly the changed services from
// the comparison are affected, whatever their Flow state. The returned set
// is never nil.
func affectedServiceKeys(
	baseline studioBaseline,
	proposal *designeval.SystemEvaluation,
	changes []designeval.ServiceChange,
) map[string]bool {
	var reserved []string
	if proposal != nil {
		reserved = proposal.NewServiceCode
	}
	return affectedAgreementServices(baseline.state, evaluatedServiceKeys(proposal), reserved, changes)
}

// affectedAgreementServices applies the same diagnostic scope to saved declaration
// identities and live evaluation results.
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
