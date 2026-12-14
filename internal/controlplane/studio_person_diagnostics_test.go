// This file verifies which evaluation diagnostics a person sees: missing
// service documentation is scoped to the services a proposal changes, client
// package naming failures are rewritten from their structured fields without
// design-DSL instructions, and unfinished-Flow draft notes stay out of the
// person's list while remaining in the Architect's evaluation result.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// personDiag builds one diagnostic with an optional target key.
func personDiag(code, target, message string) *genhighbay.StudioDesignDiagnostic {
	diagnostic := &genhighbay.StudioDesignDiagnostic{Code: code, Message: message}
	if target != "" {
		diagnostic.TargetKey = &target
	}
	return diagnostic
}

// personTestEval builds a minimal complete evaluation for predicate tests.
func personTestEval(diagnostics []*genhighbay.StudioDesignDiagnostic) *designeval.SystemEvaluation {
	return &designeval.SystemEvaluation{
		Outcome: designeval.OutcomeSucceededWithDiagnostics,
		ServiceContracts: []*genhighbay.StudioServiceContract{
			{ServiceKey: "intake"}, {ServiceKey: "commander"},
		},
		Flows:       []*genhighbay.StudioFlow{{Key: "f1", Complete: true}},
		Diagnostics: diagnostics,
	}
}

func TestStudioPersonDiagnosticsScopesServiceDocs(t *testing.T) {
	diagnostics := []*genhighbay.StudioDesignDiagnostic{
		personDiag("missing_service_doc", "index", "missing index"),
		personDiag("missing_service_doc", "intake", "missing intake"),
		personDiag("missing_service_doc", "commander", "missing commander"),
		personDiag("missing_service_doc", "correlator", "missing correlator"),
		personDiag("missing_service_doc", "", "missing untargeted"),
	}
	targets := func(person []*genhighbay.StudioDesignDiagnostic) []string {
		var out []string
		for _, d := range person {
			out = append(out, derefStr(d.TargetKey))
		}
		return out
	}

	assert.Equal(t, []string{"index", "intake", ""},
		targets(studioPersonDiagnostics(diagnostics, map[string]bool{"intake": true}, nil)),
		"only the affected service and the index stay visible")
	assert.Empty(t, targets(studioPersonDiagnostics(diagnostics[:4], map[string]bool{}, nil)),
		"with nothing affected, no documentation requirement is visible")
	assert.Equal(t, []string{"index", "intake", "commander"},
		targets(studioPersonDiagnostics(diagnostics[:4], map[string]bool{"intake": true, "commander": true}, nil)))
}

func TestStudioPersonDiagnosticsRewritesClientPackageName(t *testing.T) {
	single := &genhighbay.StudioDesignDiagnostic{
		Code:    "client_package_name",
		Message: `Use Prop("clientPackage", "package_name") to give the client from "commander" to "Payments Gateway" a Go package name.`,
		ClientPackage: &genhighbay.ClientPackageNaming{
			SystemNames: []string{"Payments Gateway"}, CallingServices: []string{"commander"},
		},
	}
	person := studioPersonDiagnostics([]*genhighbay.StudioDesignDiagnostic{single}, map[string]bool{}, nil)
	require.Len(t, person, 1)
	assert.Equal(t, "The Architect will name the client package for Payments Gateway before agreement.", person[0].Message)
	assert.NotContains(t, person[0].Message, "Prop(")
	assert.Contains(t, single.Message, "Prop(",
		"the Architect's stored diagnostic keeps the design-DSL instruction")

	pair := &genhighbay.StudioDesignDiagnostic{
		Code:    "client_package_name",
		Message: `Client package "deploy_controller" names both "Deploy Controller" and "Deploy  Controller".`,
		ClientPackage: &genhighbay.ClientPackageNaming{
			SystemNames: []string{"Deploy Controller", "Deploy  Controller"}, CallingServices: []string{"commander"},
		},
	}
	person = studioPersonDiagnostics([]*genhighbay.StudioDesignDiagnostic{pair}, map[string]bool{}, nil)
	require.Len(t, person, 1)
	assert.Equal(t,
		"The Architect will name the client packages for Deploy Controller and Deploy  Controller before agreement.",
		person[0].Message)

	triple := &genhighbay.StudioDesignDiagnostic{
		Code:    "client_package_name",
		Message: `Client package "deploy_controller" names "Deploy Controller", "Deploy  Controller", "Deploy   Controller".`,
		ClientPackage: &genhighbay.ClientPackageNaming{
			SystemNames:     []string{"Deploy   Controller", "Deploy  Controller", "Deploy Controller"},
			CallingServices: []string{"commander"},
		},
	}
	person = studioPersonDiagnostics([]*genhighbay.StudioDesignDiagnostic{triple}, map[string]bool{}, nil)
	require.Len(t, person, 1)
	assert.Equal(t,
		"The Architect will name the client packages for Deploy   Controller, Deploy  Controller, and Deploy Controller before agreement.",
		person[0].Message)
}

// TestStudioPersonDiagnosticsNoDSLInstructions scans every person-visible
// diagnostic across all naming failure kinds and requires that none carries
// a design-DSL instruction, while the Architect's originals keep theirs.
func TestStudioPersonDiagnosticsNoDSLInstructions(t *testing.T) {
	draftKey := "draft_flow"
	attempted := "deploy_controller"
	naming := func(message string, names []string, attemptedPackage *string) *genhighbay.StudioDesignDiagnostic {
		return &genhighbay.StudioDesignDiagnostic{
			Code: "client_package_name", Message: message,
			ClientPackage: &genhighbay.ClientPackageNaming{
				SystemNames: names, CallingServices: []string{"commander"}, AttemptedPackage: attemptedPackage,
			},
		}
	}
	diagnostics := []*genhighbay.StudioDesignDiagnostic{
		naming(`Prop("clientPackage", "...") on the relationship from "commander" to "Payments Gateway" needs a Go package name.`,
			[]string{"Payments Gateway"}, nil),
		naming(`Client package "deploy_controller" in "commander" names distinct targets or transports. Give each its own clientPackage.`,
			[]string{"Deploy Controller"}, &attempted),
		naming(`Use Prop("clientPackage", "package_name") to give the client from "commander" to "123 Deploy Controller" a valid Go package name: "123_deploy_controller" is not a valid Go identifier.`,
			[]string{"123 Deploy Controller"}, &attempted),
		naming(`Client package "deploy_controller" names "Deploy Controller", "Deploy  Controller", "Deploy   Controller" (called by "commander"). Rename one system or set Prop("clientPackage", "...") on one relationship.`,
			[]string{"Deploy   Controller", "Deploy  Controller", "Deploy Controller"}, &attempted),
		{Code: "client_package_name", Message: `Use Prop("clientPackage", "package_name") to give the client a name.`},
		{
			Code:    "client_package_name",
			Message: `Use Prop("clientPackage", "package_name") to give the client a name.`,
			ClientPackage: &genhighbay.ClientPackageNaming{
				CallingServices: []string{"commander"},
			},
		},
		personDiag("missing_service_doc", "intake", "missing intake"),
		{Code: "unresolved_key", FlowKey: &draftKey, Message: "draft note"},
	}
	person := studioPersonDiagnostics(diagnostics, map[string]bool{"intake": true}, &designeval.SystemEvaluation{Flows: []*genhighbay.StudioFlow{{Key: "draft_flow"}}})
	require.Len(t, person, 7, "six naming findings plus the affected service document; the draft note stays out")
	for _, diagnostic := range person {
		assert.NotContains(t, diagnostic.Message, "Prop(",
			"no person-visible diagnostic carries a design-DSL instruction: %s", diagnostic.Message)
	}
	assert.Equal(t, "The Architect will name a client package before agreement.", person[4].Message,
		"a missing structured field falls back to the generic person line")
	assert.Equal(t, "The Architect will name a client package before agreement.", person[5].Message)
	assert.Contains(t, diagnostics[0].Message, "Prop(",
		"the Architect's stored diagnostic keeps its instruction")
}

func TestStudioPersonDiagnosticsDropsUnfinishedFlowNotes(t *testing.T) {
	draftKey := "draft_flow"
	doneKey := "done_flow"
	diagnostics := []*genhighbay.StudioDesignDiagnostic{
		{Code: "unresolved_key", FlowKey: &draftKey, Message: "draft note"},
		{Code: "missing_c4_edge", FlowKey: &draftKey, Message: "draft edge"},
		{Code: "unresolved_key", FlowKey: &doneKey, Message: "finished note"},
		{Code: "unresolved_key", Message: "untargeted note"},
	}
	person := studioPersonDiagnostics(diagnostics, map[string]bool{}, &designeval.SystemEvaluation{Flows: []*genhighbay.StudioFlow{{Key: "draft_flow"}}})
	require.Len(t, person, 2)
	assert.Equal(t, "finished note", person[0].Message)
	assert.Equal(t, "untargeted note", person[1].Message)
}

func TestAffectedServiceKeys(t *testing.T) {
	proposal := personTestEval(nil)
	evaluatedBaseline := studioBaseline{state: baselineEvaluated, evaluation: personTestEval(nil)}

	assert.Equal(t, map[string]bool{"intake": true, "commander": true},
		affectedServiceKeys(studioBaseline{state: baselineNone}, proposal, nil),
		"no committed design (a new project) affects every proposed service")
	assert.Equal(t, map[string]bool{"commander": true},
		affectedServiceKeys(evaluatedBaseline, proposal, []designeval.ServiceChange{{ServiceKey: "commander"}}),
		"an evaluated baseline affects exactly the compared changes")
	assert.Equal(t, map[string]bool{"intake": true},
		affectedServiceKeys(studioBaseline{state: baselineAuthored}, proposal,
			[]designeval.ServiceChange{{ServiceKey: "intake", SpecificationOnly: true}}),
		"an authored baseline affects exactly the services whose files changed")
	unchanged := affectedServiceKeys(evaluatedBaseline, proposal, nil)
	assert.NotNil(t, unchanged)
	assert.Empty(t, unchanged, "an unchanged adopted design affects no service")
}

func TestStudioAgreementGatePersonDiagnostics(t *testing.T) {
	naming := &genhighbay.StudioDesignDiagnostic{
		Code:    "client_package_name",
		Message: `Use Prop("clientPackage", "package_name") to give the client from "commander" to "Payments Gateway" a Go package name.`,
		ClientPackage: &genhighbay.ClientPackageNaming{
			SystemNames: []string{"Payments Gateway"}, CallingServices: []string{"commander"},
		},
	}
	eval := personTestEval([]*genhighbay.StudioDesignDiagnostic{
		naming,
		personDiag("missing_service_doc", "commander", `Service "commander" is missing docs/design/commander.md.`),
		personDiag("missing_service_doc", "index", "missing index"),
		personDiag("missing_service_doc", "intake", "missing intake"),
	})
	base := storedRevision{systemEval: eval}
	_, err := validateStudioAgreementGate(
		base,
		revisionDecisionAssessment{},
		studioBaseline{state: baselineEvaluated, evaluation: personTestEval(nil)},
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
		"", "", false,
	)
	require.Error(t, err)
	assert.Equal(t, "The Architect will name the client package for Payments Gateway before agreement.", err.Error(),
		"the first blocker is the person-worded naming failure")
	assert.NotContains(t, err.Error(), "Prop(")

	// Readiness over the same filtered list keeps documentation blockers
	// only for the affected service (and the index), never for untouched
	// services.
	affected := affectedServiceKeys(
		studioBaseline{state: baselineEvaluated, evaluation: personTestEval(nil)}, eval,
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
	)
	filtered := studioPersonDiagnostics(eval.Diagnostics, affected, eval)
	readiness := computeStudioAgreementReadiness(
		base, revisionDecisionAssessment{}, personTestEval(nil),
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
		storyRefreshStateSucceeded, filtered, skepticStatusDidNotRun, nil,
	)
	require.Equal(t, "blocked", readiness.State)
	var specTargets []string
	for _, blocker := range readiness.Blockers {
		assert.NotContains(t, blocker.Message, "Prop(")
		if blocker.Kind == "missing_specification" {
			specTargets = append(specTargets, derefStr(blocker.TargetKey))
		}
	}
	assert.Equal(t, []string{"index", "intake"}, specTargets)

	// An evaluated baseline with services but no Flows still scopes
	// documentation to the compared changes: the touched service blocks.
	noFlowBaseline := personTestEval(nil)
	noFlowBaseline.Flows = nil
	docEval := personTestEval([]*genhighbay.StudioDesignDiagnostic{
		personDiag("missing_service_doc", "intake", `Service "intake" is missing docs/design/intake.md.`),
		personDiag("missing_service_doc", "commander", `Service "commander" is missing docs/design/commander.md.`),
	})
	_, err = validateStudioAgreementGate(
		storedRevision{systemEval: docEval},
		revisionDecisionAssessment{},
		studioBaseline{state: baselineEvaluated, evaluation: noFlowBaseline},
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
		"", "", false,
	)
	require.Error(t, err)
	assert.Equal(t, `Service "intake" is missing docs/design/intake.md.`, err.Error(),
		"the touched service's missing document blocks; the untouched service stays out")
}
