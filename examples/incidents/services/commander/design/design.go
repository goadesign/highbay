// Package design declares the Incident Commander internal gRPC service and
// durable Goa-AI Agent gating canary rollbacks behind human Confirmation.
package design

import (
	intakedesign "github.com/goadesign/highbay/examples/incidents/services/intake/design"
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// MitigationOutcome reports the result of a rollback, flag kill-switch, or
// no-mitigation triage decision.
var MitigationOutcome = Type("MitigationOutcome", func() {
	Description("Outcome of executing, rejecting, or concluding incident mitigation.")
	Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
	Field(2, "status", String, "Mitigation state.", func() {
		Enum("awaiting_confirmation", "rolled_back", "flag_pinned", "no_action_needed")
	})
	Field(3, "release", String, "Rolled-back release or pinned flag target.")
	Required("incident_id", "status")
})

// CommanderTools declares the mitigation tools against the Deploy Controller.
var CommanderTools = Toolset("commander-mitigations", func() {
	Description("Mitigation actions against the production deploy controller.")

	Tool("execute_canary_rollback", "Roll back a suspect canary release after human responder confirmation.", func() {
		Args(func() {
			Attribute("responder_id", String, "Authenticated responder identity.", func() { MinLength(1) })
			Attribute("incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Attribute("suspect_release", String, "Canary release tag to roll back.", func() { MinLength(1) })
			Required("responder_id", "incident_id", "suspect_release")
		})
		Return(MitigationOutcome)
		BindTo("commander", "execute_canary_rollback")
		Inject("responder_id")
		Confirmation(func() {
			Title("Confirm canary rollback")
			PromptTemplate(`Roll back release {{ .suspect_release }} for incident {{ .incident_id }}?`)
			DeniedResultTemplate(`{"incident_id":{{ json .incident_id }},"status":"no_action_needed"}`)
		})
	})

	Tool("pin_feature_flag", "Pin a suspect feature flag off in the deploy controller without rolling back a release.", func() {
		Args(func() {
			Attribute("responder_id", String, "Authenticated responder identity.", func() { MinLength(1) })
			Attribute("incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Attribute("flag_key", String, "Feature flag key to pin off.", func() { MinLength(1) })
			Required("responder_id", "incident_id", "flag_key")
		})
		Return(MitigationOutcome)
		BindTo("commander", "pin_feature_flag")
		Inject("responder_id")
	})
})

// CommanderService hosts the durable Incident Commander Goa-AI agent and gRPC triage endpoints.
var CommanderService = Service("commander", func() {
	Description("Runs the durable Incident Commander Goa-AI agent, inspects error spans via intake MCP, and gates production rollbacks on human confirmation.")

	Error("not_found", ErrorResult, "No triage run exists for this incident.")

	GRPC(func() {
		Response("not_found", CodeNotFound)
	})

	Method("triage_incident", func() {
		Description("Start durable AI triage for a correlated incident.")
		Payload(func() {
			Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Field(2, "responder_id", String, "On-call responder identity.", func() { MinLength(1) })
			Required("incident_id", "responder_id")
		})
		Result(MitigationOutcome)
		GRPC(func() {
			Response(CodeOK)
		})
	})

	Method("confirm_mitigation", func() {
		Description("Record the on-call engineer's approval or rejection of a pending rollback.")
		Payload(func() {
			Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Field(2, "approved", Boolean, "True to execute canary rollback; false to pin feature flag instead.")
			Field(3, "responder_id", String, "On-call responder confirming or rejecting the rollback.", func() { MinLength(1) })
			Required("incident_id", "approved", "responder_id")
		})
		Result(MitigationOutcome)
		GRPC(func() {
			Response(CodeOK)
		})
	})

	Method("execute_canary_rollback", func() {
		Description("Internal agent tool target invoking the deploy controller after confirmation.")
		Payload(func() {
			Field(1, "responder_id", String, "Responder identity.", func() { MinLength(1) })
			Field(2, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Field(3, "suspect_release", String, "Release tag to roll back.", func() { MinLength(1) })
			Required("responder_id", "incident_id", "suspect_release")
		})
		Result(MitigationOutcome)
	})

	Method("pin_feature_flag", func() {
		Description("Internal agent tool target pinning a suspect feature flag off in the deploy controller.")
		Payload(func() {
			Field(1, "responder_id", String, "Responder identity.", func() { MinLength(1) })
			Field(2, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Field(3, "flag_key", String, "Feature flag key to pin off.", func() { MinLength(1) })
			Required("responder_id", "incident_id", "flag_key")
		})
		Result(MitigationOutcome)
	})

	Agent("incident-commander", "Investigates correlated incidents and proposes confirmed mitigations.", func() {
		Use(intakedesign.IntakeMCPTools)
		Use(CommanderTools)
		SystemPrompt(`You are the Incident Commander agent.
Inspect bounded error spans via read_error_spans and review the correlation bundle before proposing any mitigation.
Never execute a canary rollback without human responder confirmation.`, func() {
			Description("Core safety and investigation instructions for Incident Commander.")
		})
		RunPolicy(func() {
			DefaultCaps(MaxToolCalls(8), MaxRecoveryTurns(2))
			TimeBudget("2m")
		})
	})
})
