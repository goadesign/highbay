// This file decides which evaluation diagnostics a person must act on for a
// proposal: documentation requirements scoped to affected services, client
// package naming failures rewritten from their structured fields, and
// unfinished-Flow draft notes removed. The evaluator's raw diagnostics stay
// unchanged for the Architect.
package controlplane

import (
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// studioPersonDiagnostics returns the diagnostics a person must act on for
// one proposal. Documentation requirements are scoped to affected services
// (the services this proposal changes), unfinished-Flow draft notes are
// removed, and client package naming failures are rewritten from their
// structured fields. The evaluator's raw diagnostics stay unchanged for
// the Architect. Input diagnostics is the raw evaluation list; affected
// holds the changed service keys. The evaluation supplies service titles and
// the keys of Flows still being drafted.
func studioPersonDiagnostics(
	diagnostics []*genhighbay.StudioDesignDiagnostic,
	affected map[string]bool,
	evaluation *designeval.SystemEvaluation,
) []*genhighbay.StudioDesignDiagnostic {
	person := make([]*genhighbay.StudioDesignDiagnostic, 0, len(diagnostics))
	unfinishedFlows := unfinishedFlowKeysOf(evaluation)
	for _, diagnostic := range diagnostics {
		if diagnostic == nil {
			continue
		}
		switch diagnostic.Code {
		case "client_package_name":
			person = append(person, personClientPackageDiagnostic(diagnostic))
		case "service_location":
			location := *diagnostic
			service := "this service"
			if evaluation != nil && location.TargetKey != nil {
				for _, contract := range evaluation.ServiceContracts {
					if contract.ServiceKey == *location.TargetKey {
						service = contract.Title
						break
					}
				}
			}
			location.Message = fmt.Sprintf("The Architect needs to confirm where %s runs before Agreement.", service)
			person = append(person, &location)
		case "missing_service_doc":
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

// personClientPackageDiagnostic rewrites one naming failure for the person
// from its structured fields (for example: "The Architect will name the
// client package for Payments Gateway before agreement."). The evaluator's
// message stays with the Architect's evaluation result.
func personClientPackageDiagnostic(
	diagnostic *genhighbay.StudioDesignDiagnostic,
) *genhighbay.StudioDesignDiagnostic {
	person := *diagnostic
	var names []string
	if diagnostic.ClientPackage != nil {
		names = diagnostic.ClientPackage.SystemNames
	}
	switch {
	case len(names) == 0:
		// Every producer sets the structured fields today; if one forgets,
		// fall back to a generic person line rather than leaking the
		// Architect's design-DSL instruction.
		person.Message = "The Architect will name a client package before agreement."
	case len(names) == 1:
		person.Message = fmt.Sprintf(
			"The Architect will name the client package for %s before agreement.",
			names[0],
		)
	case len(names) > 1:
		person.Message = fmt.Sprintf(
			"The Architect will name the client packages for %s before agreement.",
			personNameList(names),
		)
	}
	return &person
}

// personNameList renders system display names as one list for the person:
// "A and B", or "A, B, and C" for a colliding group of three or more.
func personNameList(names []string) string {
	if len(names) == 2 {
		return names[0] + " and " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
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
	affected := make(map[string]bool)
	if baseline.state == baselineNone {
		if proposal != nil {
			for _, service := range proposal.ServiceContracts {
				affected[service.ServiceKey] = true
			}
		}
		return affected
	}
	for _, change := range changes {
		affected[change.ServiceKey] = true
	}
	if baseline.state == baselineAuthored && proposal != nil {
		for _, key := range proposal.NewServiceCode {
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
