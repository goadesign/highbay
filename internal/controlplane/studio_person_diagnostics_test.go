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

// TestScopeRevisionSpecificationsForReview uses the same comparison for
// required documentation and for deciding whether the Skeptic can read a
// freshly evaluated first proposal or amendment.
func TestScopeRevisionSpecificationsForReview(t *testing.T) {
	t.Parallel()
	index := personDiag("missing_service_doc", "index", "missing index")
	intake := personDiag("missing_service_doc", "intake", "missing intake")
	commander := personDiag("missing_service_doc", "commander", "missing commander")
	prior := storedChangeCard{
		card:       &genhighbay.ChangeCard{Status: StatusConfirmed},
		systemEval: personTestEval(nil),
	}
	cp := &ControlPlane{}
	draft := personTestEval([]*genhighbay.StudioDesignDiagnostic{index, intake, commander})
	draft.ServiceContracts[0].Description = new("Receive a revised request.")

	first, err := cp.scopeRevisionSpecifications(
		t.Context(), storedChangeCard{}, storedRevision{systemEval: draft}, false,
	)
	require.NoError(t, err)
	assert.Equal(t, draft.Diagnostics, first.Diagnostics)
	assert.False(t, isCompleteStudioDraft(first))

	amendment, err := cp.scopeRevisionSpecifications(t.Context(), prior, storedRevision{systemEval: draft}, true)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.StudioDesignDiagnostic{index, intake}, amendment.Diagnostics)
	assert.False(t, isCompleteStudioDraft(amendment))
	assert.Equal(t, []*genhighbay.StudioDesignDiagnostic{index, intake, commander}, draft.Diagnostics)

	// A new proposal from a replacement project baseline that has the same
	// service contracts has no missing requirements from this evaluation.
	replacement := personTestEval(nil)
	replacement.ServiceContracts[0].Description = draft.ServiceContracts[0].Description
	againstReplacement, err := cp.scopeRevisionSpecifications(
		t.Context(), storedChangeCard{}, storedRevision{systemEval: draft, baselineEval: replacement}, false,
	)
	require.NoError(t, err)
	assert.Empty(t, againstReplacement.Diagnostics)
	assert.Equal(t, []*genhighbay.StudioDesignDiagnostic{index, intake, commander}, draft.Diagnostics)

	// Once the affected service and index have their documents, the
	// unrelated missing specification cannot block independent review.
	draft.Diagnostics = []*genhighbay.StudioDesignDiagnostic{commander}
	reviewable, err := cp.scopeRevisionSpecifications(t.Context(), prior, storedRevision{systemEval: draft}, true)
	require.NoError(t, err)
	assert.Empty(t, reviewable.Diagnostics)
	assert.Equal(t, designeval.OutcomeSucceeded, reviewable.Outcome)
	assert.True(t, isCompleteStudioDraft(reviewable))
}

func TestStudioPersonDiagnosticsKeepsClientPackageMessage(t *testing.T) {
	single := &genhighbay.StudioDesignDiagnostic{
		Code:    "client_package_name",
		Message: `Use Prop("clientPackage", "package_name") to give the client from "commander" to "Payments Gateway" a Go package name.`,
		ClientPackage: &genhighbay.ClientPackageNaming{
			SystemNames: []string{"Payments Gateway"}, CallingServices: []string{"commander"},
		},
	}
	person := studioPersonDiagnostics([]*genhighbay.StudioDesignDiagnostic{single}, map[string]bool{}, nil)
	require.Len(t, person, 1)
	assert.Equal(t, single.Message, person[0].Message,
		"the snapshot carries the evaluator's text; the UI writes the person's sentence from client_package")

	pair := &genhighbay.StudioDesignDiagnostic{
		Code:    "client_package_name",
		Message: `Client package "deploy_controller" names both "Deploy Controller" and "Deploy  Controller".`,
		ClientPackage: &genhighbay.ClientPackageNaming{
			SystemNames: []string{"Deploy Controller", "Deploy  Controller"}, CallingServices: []string{"commander"},
		},
	}
	person = studioPersonDiagnostics([]*genhighbay.StudioDesignDiagnostic{pair}, map[string]bool{}, nil)
	require.Len(t, person, 1)
	assert.Equal(t, pair.Message, person[0].Message)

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
	assert.Equal(t, triple.Message, person[0].Message)
}

// TestStudioPersonDiagnosticsKeepsEvaluatorMessages scans every surviving
// diagnostic across all naming failure kinds and requires that each keeps
// the evaluator's exact message: filtering and scoping never rewrite text.
func TestStudioPersonDiagnosticsKeepsEvaluatorMessages(t *testing.T) {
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
	person := studioPersonDiagnostics(diagnostics, map[string]bool{"intake": true}, map[string]bool{"draft_flow": true})
	require.Len(t, person, 7, "six naming findings plus the affected service document; the draft note stays out")
	for i, diagnostic := range person {
		assert.Equal(t, diagnostics[i].Message, diagnostic.Message,
			"surviving diagnostic %d keeps the evaluator's exact text", i)
	}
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
	person := studioPersonDiagnostics(diagnostics, map[string]bool{}, map[string]bool{"draft_flow": true})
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
			[]designeval.ServiceChange{{ServiceKey: "intake", CanReuseFlow: true}}),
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
	workflow := agreementWorkflowOf(eval)
	baselineWorkflow := workflowOf(personTestEval(nil))
	_, err := validateStudioAgreementGate(
		base,
		workflow,
		revisionDecisionAssessment{},
		studioBaseline{state: baselineEvaluated, workflow: baselineWorkflow},
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
		"", nil, false,
	)
	require.Error(t, err)
	assert.Equal(t, naming.Message, err.Error(),
		"the first blocker carries the evaluator's text unchanged")
	assert.Contains(t, err.Error(), "Prop(")

	// Readiness over the same filtered list keeps documentation blockers
	// only for the affected service (and the index), never for untouched
	// services.
	affected := affectedServiceKeys(
		studioBaseline{state: baselineEvaluated, evaluation: personTestEval(nil)}, eval,
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
	)
	filtered := studioPersonDiagnostics(eval.Diagnostics, affected, unfinishedFlowKeysOf(eval))
	readiness := computeAgreementFromWorkflow(
		base, workflow, revisionDecisionAssessment{}, baselineWorkflow,
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
		storyRefreshStateSucceeded, filtered, skepticStatusDidNotRun, nil,
	)
	require.Equal(t, "blocked", readiness.State)
	var specTargets []string
	for _, blocker := range readiness.Blockers {
		switch blocker.Kind {
		case "missing_specification":
			specTargets = append(specTargets, derefStr(blocker.TargetKey))
		case "diagnostic":
			assert.Equal(t, naming.Message, blocker.Message,
				"the client-package blocker carries the evaluator's text unchanged")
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
		agreementWorkflowOf(docEval),
		revisionDecisionAssessment{},
		studioBaseline{state: baselineEvaluated, workflow: workflowOf(noFlowBaseline)},
		[]designeval.ServiceChange{{ServiceKey: "intake"}},
		"", nil, false,
	)
	require.Error(t, err)
	assert.Equal(t, `Service "intake" is missing docs/design/intake.md.`, err.Error(),
		"the touched service's missing document blocks; the untouched service stays out")
}
