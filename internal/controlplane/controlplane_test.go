// Package controlplane tests Checkpoints 1, 2, 3 and 5 of the Highbay MCP
// software factory control plane.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"golang.org/x/mod/modfile"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/goldenpath"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestCP1AmbiguityResolutionStrictValidationOwnershipAndRevisionLock verifies
// that a control plane with no model configured saves the caller's analysis
// as a Change Card with code-owned question and check IDs, keeps the caller's
// text verbatim, binds the card to the authenticated owner, and locks
// confirmation to the current request_revision.
func TestCP1AmbiguityResolutionStrictValidationOwnershipAndRevisionLock(t *testing.T) {
	t.Parallel()
	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	bobCtx := WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "bob@example.com", Kind: CallerUser})

	ambiguousAnalysis := &genhighbay.CP1Analysis{
		Summary: "  Auto-approve refunds under $50 and route larger refunds to manager approval.\n",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{
			{
				Question: "  Does the $50 threshold apply to item subtotal or total order amount including tax? ",
				Options:  []string{"item_subtotal_cents", "total_order_cents"},
			},
			{
				Question: "Should an exact $50.00 refund auto-approve or require manager approval?",
				Options:  []string{"auto_approve_lte_5000", "require_manager_at_5000"},
			},
		},
		Examples: []*genhighbay.CP1AnalysisExample{
			{
				Scenario:         "  Refund under $50 auto-approves  ",
				InputSummary:     "Order subtotal $48.00, tax $4.32 ($52.32 total)",
				ExpectedOutcome:  "Auto-approved immediately via payments provider",
				VerificationKind: "deterministic",
			},
			{
				Scenario:         "Exact $50.00 boundary",
				InputSummary:     "Order subtotal $50.00",
				ExpectedOutcome:  "Requires manager approval before payment execution",
				VerificationKind: "deterministic",
			},
			{
				Scenario:         "Polite customer explanation",
				InputSummary:     "Customer asks why $50.00 refund is pending",
				ExpectedOutcome:  "Agent explains manager review policy clearly",
				VerificationKind: "model_judged",
			},
		},
		PreservedBehaviors: []string{
			"  Cross-tenant order lookups return 404 Not Found.  ",
			"Customer principals cannot call approve_refund.",
		},
	}

	// No Live or model configuration: proposing needs none.
	workspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, "design"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "design", "design.go"), []byte("package design // orders service"), 0o644))
	cp := newControlPlane(t, Options{WorkspaceDir: workspace})
	designSrc := "" // Intent before initialization does not inspect project design files.
	if _, err := proposeWithBriefFixture(t, cp, context.Background(), "Refunds under $50 should be automatic, otherwise ask a manager.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-refund-50",

		Analysis: ambiguousAnalysis,
	}); err == nil {
		t.Fatal("expected unauthenticated ProposeChange to fail")
	}

	proposed, err := proposeWithBriefFixture(t, cp, aliceCtx, "Refunds under $50 should be automatic, otherwise ask a manager.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-refund-50",

		Analysis: ambiguousAnalysis,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusNeedsConfirmation, proposed.Status)
	require.Len(t, proposed.Ambiguities, 2)
	assert.Equal(t, "chg-refund-50-ambiguity-01", proposed.Ambiguities[0].ID)
	assert.Equal(t, "chg-refund-50-ambiguity-02", proposed.Ambiguities[1].ID)
	ids := make([]string, 0, len(proposed.Examples))
	for _, ex := range proposed.Examples {
		ids = append(ids, ex.ID)
	}
	assert.Equal(t, []string{"check_01", "check_02", "check_03"}, ids)
	assert.Nil(t, proposed.ConfirmedBy, "a card with open questions is not confirmed")
	assert.Equal(t, ambiguousAnalysis.Summary, proposed.Summary, "accepted text is kept verbatim, without trimming")
	assert.Equal(t, ambiguousAnalysis.Ambiguities[0].Question, proposed.Ambiguities[0].Question)
	assert.Equal(t, ambiguousAnalysis.Examples[0].Scenario, proposed.Examples[0].Scenario)
	assert.Equal(t, ambiguousAnalysis.PreservedBehaviors, proposed.PreservedBehaviors)
	stored, ok, err := cp.cards.load("chg-refund-50")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, designSrc, stored.designCommit)

	// A different owner cannot use the saved brief to replace or discover the change.
	_, err = proposeWithBriefFixture(t, cp, bobCtx, "Attempt to clobber Alice's change_id", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-refund-50",
		Analysis: refundAnalysis("Clobber"),
	})
	assertServiceError(t, err, "not_found")

	answers := map[string]string{
		"chg-refund-50-ambiguity-01": "item_subtotal_cents",
		"chg-refund-50-ambiguity-02": "require_manager_at_5000",
	}
	// Non-owner principal cannot confirm Alice's Change Card.
	_, err = cp.ConfirmIntent(bobCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg-refund-50", RequestRevision: proposed.RequestRevision, Answers: answers, Examples: proposed.Examples,
	})
	assertServiceError(t, err, "forbidden")

	// Stale request_revision must be rejected.
	_, err = cp.ConfirmIntent(aliceCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg-refund-50", RequestRevision: "stale-revision", Answers: answers, Examples: proposed.Examples,
	})
	assertServiceError(t, err, "conflict")

	confirmed, err := cp.ConfirmIntent(aliceCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg-refund-50", RequestRevision: proposed.RequestRevision, Answers: answers, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, confirmed.Status)
	assert.Len(t, confirmed.Ambiguities, 2, "ambiguities are retained for audit")
	assert.Equal(t, answers, confirmed.Answers)
	require.NotNil(t, confirmed.ConfirmedBy)
	assert.Equal(t, "alice@example.com", *confirmed.ConfirmedBy)
	assert.NotEqual(t, proposed.RequestRevision, confirmed.RequestRevision)
}

// TestProposeChangeWaitsForUserWithoutQuestions verifies that an
// analysis with no open questions still waits for confirmation. Before a
// module is initialized, a proposal keeps intent without reading design files.
func TestProposeChangeWaitsForUserWithoutQuestions(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	ws := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "design"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "design", "design.go"), []byte("package design // refunds\n"), 0o644))
	cp := newControlPlane(t, Options{CardsDir: t.TempDir(), WorkspaceDir: ws})

	card, err := proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-instant",
		Analysis: refundAnalysis("Refunds up to $50 are instant."),
	})
	require.NoError(t, err)
	assert.Equal(t, StatusNeedsConfirmation, card.Status)
	assert.Nil(t, card.ConfirmedBy)
	assert.Empty(t, card.Ambiguities)
	assert.Empty(t, card.Answers)
	stored, ok, err := cp.cards.load("chg-instant")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, stored.designCommit)
}

// TestProposeChangeRecordsTheDesignSourceItWasMadeAgainst verifies the design
// source is absent before initialization, including when uninitialized
// design files exist. Only an explicit refresh can supply evaluated source.
func TestProposeChangeRecordsTheDesignSourceItWasMadeAgainst(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	emptyWorkspace := t.TempDir()
	designWorkspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(designWorkspace, "design"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(designWorkspace, "design", "design.go"), []byte("package design // a < b && c > d\n"), 0o644))
	for _, tc := range []struct {
		name       string
		workspace  string
		wantSource string
	}{
		{"workspace without design files", emptyWorkspace, ""},
		{"workspace design before a module exists is not read", designWorkspace, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := newControlPlane(t, Options{CardsDir: t.TempDir(), WorkspaceDir: tc.workspace})
			card, err := proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
				ChangeID: "chg",
				Analysis: refundAnalysis("Refunds up to $50 are instant."),
			})
			require.NoError(t, err)
			stored, ok, err := cp.cards.load("chg")
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, tc.wantSource, stored.designCommit)
			rev, err := computeCanonicalRevision(stored.card, "alice@example.com", tc.wantSource)
			require.NoError(t, err)
			assert.Equal(t, rev, card.RequestRevision, "request_revision covers the recorded design source")
			blocked, err := cp.cards.hasWorkspaceCardsWithFiles()
			require.NoError(t, err)
			assert.False(t, blocked, "intent before initialization has no saved evaluated design")

		})
	}
}

// TestChangeAnalysisIsRejectedAtTheBoundary verifies that the MCP and HTTP
// entries reject an analysis that breaks a structural rule (a missing
// analysis, a blank or missing required field, a null list or list element,
// too few options, or an unknown verification_kind) or that carries a field
// the contract does not declare (such as a caller-chosen ambiguity ID) before
// the service runs, and that the service rejects cross-field and context-
// dependent rules (repeated options and legacy empty examples) as
// unprocessable. No rejected case saves a card.
func TestChangeAnalysisIsRejectedAtTheBoundary(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	cp := newControlPlane(t, Options{})
	adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"alice-token": {ID: "alice@example.com"}})))
	t.Cleanup(srv.Close)

	const example = `{"scenario":"Refund at the limit","input_summary":"Order total $50.00","expected_outcome":"Instant store credit","verification_kind":"deterministic"}`
	analysis := func(fields string) string {
		return `{"change_id":"chg","outcomes_revision":0,"analysis":{` + fields + `}}`
	}
	valid := `"summary":"Refunds up to $50 are instant.","ambiguities":[],"examples":[` + example + `],"preserved_behaviors":[]`
	structural := []struct {
		name, payload, want string
	}{
		{"missing analysis", `{"change_id":"chg","outcomes_revision":0}`, "analysis"},
		{"blank summary", analysis(strings.Replace(valid, `"summary":"Refunds up to $50 are instant."`, `"summary":" \n\t"`, 1)), "summary"},
		{"missing summary", analysis(strings.Replace(valid, `"summary":"Refunds up to $50 are instant.",`, ``, 1)), "summary"},
		{"missing ambiguities", analysis(strings.Replace(valid, `"ambiguities":[],`, ``, 1)), "ambiguities"},
		{"missing preserved_behaviors", analysis(strings.Replace(valid, `,"preserved_behaviors":[]`, ``, 1)), "preserved_behaviors"},
		{"missing examples", analysis(strings.Replace(valid, `"examples":[`+example+`],`, ``, 1)), "examples"},
		{"null examples", analysis(strings.Replace(valid, `[`+example+`]`, `null`, 1)), "examples"},
		{"blank expected_outcome", analysis(strings.Replace(valid, `"expected_outcome":"Instant store credit"`, `"expected_outcome":"  "`, 1)), "expected_outcome"},
		{"invalid verification_kind", analysis(strings.Replace(valid, `"deterministic"`, `"bogus_kind"`, 1)), "verification_kind"},
		{"null example", analysis(strings.Replace(valid, `[`+example+`]`, `[null]`, 1)), "examples"},
		{"blank preserved behavior", analysis(strings.Replace(valid, `"preserved_behaviors":[]`, `"preserved_behaviors":[" "]`, 1)), "preserved_behaviors"},
		{"single option", analysis(strings.Replace(valid, `"ambiguities":[]`, `"ambiguities":[{"question":"Is $50.00 itself instant?","options":["instant"]}]`, 1)), "options"},
		{"blank question", analysis(strings.Replace(valid, `"ambiguities":[]`, `"ambiguities":[{"question":"","options":["instant","manager"]}]`, 1)), "question"},
	}
	undeclared := []struct {
		name, payload, want string
	}{
		{"caller-written prompt", strings.Replace(analysis(valid), `"analysis":`, `"prompt":"Different words.","analysis":`, 1), "prompt"},
		{"caller-chosen ambiguity id", analysis(strings.Replace(valid, `"ambiguities":[]`, `"ambiguities":[{"id":"m1","question":"Is $50.00 itself instant?","options":["instant","manager"]}]`, 1)), "id"},
		{"unknown analysis field", analysis(valid + `,"unexpected":true`), "unexpected"},
	}
	for _, tc := range append(structural, undeclared...) {
		t.Run("mcp "+tc.name, func(t *testing.T) {
			res, err := adapter.ToolsCall(alice, &genmcpadapter.ToolsCallPayload{Name: "propose_change", Arguments: json.RawMessage(tc.payload)})
			require.NoError(t, err)
			complete, ok := res.Outcome.AsComplete()
			require.True(t, ok)
			require.NotNil(t, complete.IsError)
			assert.True(t, *complete.IsError)
			require.NotEmpty(t, complete.Content)
			require.NotNil(t, complete.Content[0].Text)
			assert.Contains(t, *complete.Content[0].Text, "invalid arguments")
			assert.Contains(t, *complete.Content[0].Text, tc.want)
		})
	}
	for _, tc := range structural {
		t.Run("http "+tc.name, func(t *testing.T) {
			status, body := postJSON(t, srv.URL+"/changes/propose", "alice-token", tc.payload)
			assert.Equal(t, http.StatusBadRequest, status, body)
			assert.Contains(t, body, tc.want)
		})
	}
	for _, tc := range undeclared {
		t.Run("http refuses "+tc.name, func(t *testing.T) {
			status, body := postJSON(t, srv.URL+"/changes/propose", "alice-token", tc.payload)
			assert.Equal(t, http.StatusBadRequest, status, body)
			var refusal struct {
				Name    string `json:"name"`
				Message string `json:"message"`
				Fault   bool   `json:"fault"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &refusal), body)
			assert.Equal(t, "decode_payload", refusal.Name)
			assert.Equal(t, `json: unknown field "`+tc.want+`"`, refusal.Message)
			assert.False(t, refusal.Fault)
		})
	}

	// A repeated option is a rule across list elements: the service rejects
	// it as unprocessable over both transports.
	saveBriefFixture(t, cp, "alice@example.com", "chg", "Refunds up to $50 are instant.")
	duplicate := analysis(strings.Replace(valid, `"ambiguities":[]`, `"ambiguities":[{"question":"Is $50.00 itself instant?","options":["instant"," instant "]}]`, 1))
	res, err := adapter.ToolsCall(alice, &genmcpadapter.ToolsCallPayload{Name: "propose_change", Arguments: json.RawMessage(duplicate)})
	require.NoError(t, err)
	complete, ok := res.Outcome.AsComplete()
	require.True(t, ok)
	require.NotNil(t, complete.IsError)
	assert.True(t, *complete.IsError)
	require.NotNil(t, complete.Content[0].Text)
	assert.Contains(t, *complete.Content[0].Text, `invalid analysis: ambiguity "chg-ambiguity-01" (ambiguities[0]) has duplicate option at options[1]`)
	status, body := postJSON(t, srv.URL+"/changes/propose", "alice-token", duplicate)
	assert.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, "duplicate option")

	// Empty examples: [] is allowed on Studio proposals backed by Story flow
	// examples, so non-Studio proposals reject it at the service layer as
	// unprocessable over both transports.
	noExamples := analysis(strings.Replace(valid, `[`+example+`]`, `[]`, 1))
	res, err = adapter.ToolsCall(alice, &genmcpadapter.ToolsCallPayload{Name: "propose_change", Arguments: json.RawMessage(noExamples)})
	require.NoError(t, err)
	complete, ok = res.Outcome.AsComplete()
	require.True(t, ok)
	require.NotNil(t, complete.IsError)
	assert.True(t, *complete.IsError)
	require.NotNil(t, complete.Content[0].Text)
	assert.Contains(t, *complete.Content[0].Text, "invalid analysis: examples: at least one example is required")
	status, body = postJSON(t, srv.URL+"/changes/propose", "alice-token", noExamples)
	assert.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, "at least one example is required")

	_, saved, err := cp.cards.load("chg")
	require.NoError(t, err)
	assert.False(t, saved, "no rejected analysis saves a card")

	// The same complete analysis is accepted over both transports.
	saveBriefFixture(t, cp, "alice@example.com", "chg-http", "Refunds up to $50 are instant.")
	res, err = adapter.ToolsCall(alice, &genmcpadapter.ToolsCallPayload{Name: "propose_change", Arguments: json.RawMessage(analysis(valid))})
	require.NoError(t, err)
	complete, ok = res.Outcome.AsComplete()
	require.True(t, ok)
	require.False(t, complete.IsError != nil && *complete.IsError)
	status, body = postJSON(t, srv.URL+"/changes/propose", "alice-token", strings.Replace(analysis(valid), `"change_id":"chg"`, `"change_id":"chg-http"`, 1))
	assert.Equal(t, http.StatusOK, status, body)
}

// TestHTTPRoutesRefuseUndeclaredJSONFields verifies that strict JSON decoding
// covers every HTTP route that reads a JSON body, not only the analysis
// routes: a configure_model body with a field the design does not declare is
// refused with 400 decode_payload before the service runs, while the same
// body without it reaches the service, which accepts it.
func TestHTTPRoutesRefuseUndeclaredJSONFields(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"alice-token": {ID: "alice@example.com"}})))
	t.Cleanup(srv.Close)

	status, body := postJSON(t, srv.URL+"/cp1/model", "alice-token", `{"gateway_addr":"127.0.0.1:9090","timeout":"5s"}`)
	assert.Equal(t, http.StatusBadRequest, status, body)
	var refusal struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &refusal), body)
	assert.Equal(t, "decode_payload", refusal.Name)
	assert.Equal(t, `json: unknown field "timeout"`, refusal.Message)

	status, body = postJSON(t, srv.URL+"/cp1/model", "alice-token", `{"gateway_addr":"127.0.0.1:9090"}`)
	assert.Equal(t, http.StatusOK, status, body)
}

// TestGoCallersGetTheDesignRules verifies that a Go caller of ProposeChange
// or ReviseChange, which bypasses the HTTP and MCP decoders, is held to the
// same structural rules: a blank summary, no examples, a null question, an
// unknown verification_kind, a missing analysis or a change_id that is not
// valid UTF-8 is refused as unprocessable and saves nothing.
func TestGoCallersGetTheDesignRules(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	cp := newControlPlane(t, Options{})
	atLimit := strings.Repeat("é", 280)
	saved := mustPropose(t, cp, alice, "chg", "Refunds up to $50 are instant.", refundAnalysis(atLimit))
	assert.Equal(t, atLimit, saved.Summary)

	blankSummary := refundAnalysis(" \n\t")
	noExamples := refundAnalysis("Refunds up to $50 are instant.")
	noExamples.Examples = []*genhighbay.CP1AnalysisExample{}
	nilExamples := refundAnalysis("Refunds up to $50 are instant.")
	nilExamples.Examples = nil
	nullQuestion := refundAnalysis("Refunds up to $50 are instant.", nil)
	unknownKind := refundAnalysis("Refunds up to $50 are instant.")
	unknownKind.Examples[0].VerificationKind = "eyeballed"
	for _, tc := range []struct {
		name     string
		changeID string
		analysis *genhighbay.CP1Analysis
		want     string
	}{
		{"blank summary", "chg-blank", blankSummary, "summary"},
		{"summary exceeds 280 characters", "chg-long", refundAnalysis(atLimit + "é"), "summary"},
		{"no examples", "chg-none", noExamples, "examples"},
		{"nil examples", "chg-nil", nilExamples, "examples"},
		{"null question", "chg-null", nullQuestion, "ambiguities"},
		{"unknown verification_kind", "chg-kind", unknownKind, "verification_kind"},
		{"missing analysis", "chg-missing", nil, "analysis"},
		{"change_id not valid UTF-8", "chg\xff", refundAnalysis("Refunds up to $50 are instant."), "invalid UTF-8"},
	} {
		t.Run("propose "+tc.name, func(t *testing.T) {
			_, err := proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{ChangeID: tc.changeID, Analysis: tc.analysis})
			assertServiceError(t, err, "unprocessable")
			assert.ErrorContains(t, err, tc.want)
			_, ok, err := cp.cards.load(tc.changeID)
			require.NoError(t, err)
			assert.False(t, ok, "a refused proposal saves nothing")
		})
	}

	check01 := "check_01"
	for _, summary := range []string{"", atLimit + "é"} {
		_, err := cp.ReviseChange(alice, &genhighbay.ReviseChangePayload{
			ChangeID: "chg", RequestRevision: saved.RequestRevision, Prompt: "Refunds up to $60 are instant.",
			RevisionNote: "Revise the change.",
			Analysis: &genhighbay.CP1RevisionAnalysis{
				Summary:       summary,
				QuestionEdits: []*genhighbay.AmbiguityEdit{},
				Examples: []*genhighbay.CP1RevisionAnalysisExample{{
					PriorID: &check01, Scenario: "Refund at the limit", InputSummary: "Order total $60.00",
					ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
				}},
				RemovedExampleIds:  []string{},
				PreservedBehaviors: []string{},
			},
		})
		assertServiceError(t, err, "unprocessable")
		assert.ErrorContains(t, err, "summary")
	}
	current, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, saved.RequestRevision, current.RequestRevision, "a refused revision leaves the card unchanged")
}

// TestChangeAuthoringToolSchemasUsePlainLanguage checks the input descriptions
// the Architect and Skeptic see when they write a proposal or a review.
func TestChangeAuthoringToolSchemasUsePlainLanguage(t *testing.T) {
	t.Parallel()

	cp := newControlPlane(t, Options{})
	adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)
	tools, err := adapter.ToolsList(asCaller("alice@example.com", CallerUser), &genmcpadapter.ToolsListPayload{})
	require.NoError(t, err)

	expected := map[string][]string{
		"propose_change": {
			"short proposal headline", "define each open choice as a Decision",
			"Keep Highbay runner flags and repository file paths out of Change Card fields.",
		},
		"revise_change": {
			"short proposal headline", "put open choices in Story Decisions", "Name each saved question at most once",
			"Keep Highbay runner flags and repository file paths out of Change Card fields.",
		},
		"submit_design_review": {"title that names the consequence", "what it means for the user"},
	}
	var checked []string
	for _, tool := range tools.Tools {
		want, ok := expected[tool.Name]
		if !ok {
			continue
		}
		checked = append(checked, tool.Name)
		schema := string(tool.InputSchema)
		for _, phrase := range want {
			assert.Contains(t, schema, phrase, tool.Name)
		}
		if tool.Name == "propose_change" || tool.Name == "revise_change" {
			assert.Regexp(t, `"maxLength"\s*:\s*280`, schema, tool.Name)
		}
		for _, phrase := range []string{"2–4 sentences", "pin open choices", "Decision Pin"} {
			assert.NotContains(t, schema, phrase, tool.Name)
		}
	}
	assert.ElementsMatch(t, []string{"propose_change", "revise_change", "submit_design_review"}, checked)
}

// TestEvaluatedArchitecturePreviewFastDraftAndAuthenticatedHTTP verifies
// CP2 design evaluation, Golden Path MCP resource serving, the CP3 refusal of
// a prompt draft with no live target running, and bearer-token
// authentication.
func TestEvaluatedArchitecturePreviewFastDraftAndAuthenticatedHTTP(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	for name, value := range map[string]string{
		"GOPROXY": "off", "GOSUMDB": "off", "GONOPROXY": "none",
		"GOENV": "off", "GOTOOLCHAIN": "local",
	} {
		t.Setenv(name, value)
	}
	ctx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	clearAnalysis := &genhighbay.CP1Analysis{
		Summary:     "Refunds with item_subtotal_cents < 5000 auto-approve; >= 5000 require manager approval.",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
		Examples: []*genhighbay.CP1AnalysisExample{
			{
				Scenario:         "Subtotal 4999 cents auto-approves",
				InputSummary:     "item_subtotal_cents=4999",
				ExpectedOutcome:  "Auto-approved",
				VerificationKind: "deterministic",
			},
		},
		PreservedBehaviors: []string{"Idempotency key refund/<tenant>/<order>"},
	}

	workspace := t.TempDir()
	cp := newControlPlane(t, Options{WorkspaceDir: workspace})

	candidateDesign := `package design

import (
	. "goa.design/goa/v3/dsl"
	. "goa.design/goa-ai/dsl"
)

var _ = API("orders", func() {})

var RefundTools = Toolset("refund_tools", func() {
	Description("Order lookup and payment refund tools")
	Tool("issue_refund", "Issue a payment refund", func() {
		Args(func() {
			Attribute("tenant_id", String)
			Attribute("order_id", String)
			Required("tenant_id", "order_id")
		})
		Return(func() {
			Attribute("status", String)
			Required("status")
		})
		Inject("tenant_id")
		Confirmation(func() {
			Title("Approve refund")
			PromptTemplate("Approve {{ .order_id }}?")
			DeniedResultTemplate(` + "`{\"status\":\"denied\"}`" + `)
		})
	})
})

var _ = Service("orders", func() {
	Description("Public Orders HTTP and MCP service")
	Agent("refund_agent", "Executes durable order refund workflows", func() {
		Use(RefundTools)
		RunPolicy(func() {
			DefaultCaps(MaxToolCalls(6), MaxRecoveryTurns(2))
			TimeBudget("2m")
			History(func() {
				CompressAtTurns(20)
				KeepMaxTurns(6)
			})
			Cache(func() {
				AfterSystem()
				AfterTools()
			})
		})
	})
})
`
	files := goaGoaAIDSLFixture(t, candidateDesign)
	writeWorkspaceFiles(t, workspace, files)
	for _, args := range [][]string{
		{"list", "-mod=readonly", "-deps", "./design/..."},
		{"list", "-mod=readonly", "-m", "all"},
	} {
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = workspace
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture input incomplete: prepare the Goa and Goa-AI DSL profile with GOPROXY=off: %v\n%s", err, output)
		}
	}
	card := mustProposeFromRefresh(t, cp, ctx, "chg-clear",
		"Auto-approve when item_subtotal_cents < 5000; require manager when item_subtotal_cents >= 5000.", clearAnalysis)
	require.Equal(t, StatusNeedsConfirmation, card.Status)

	// Preview reads the architecture of a proposal before the user agrees.
	preview, err := cp.PreviewArchitecture(ctx, &genhighbay.PreviewArchitecturePayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	if err != nil {
		t.Fatalf("PreviewArchitecture failed: %v", err)
	}
	if preview.SystemName != "orders" || len(preview.Containers) != 3 || len(preview.Edges) != 2 {
		t.Fatalf("unexpected CP2 topology: system=%q containers=%d edges=%d", preview.SystemName, len(preview.Containers), len(preview.Edges))
	}
	if len(preview.AgentPolicies) != 1 {
		t.Fatalf("expected 1 agent policy, got %d", len(preview.AgentPolicies))
	}
	pol := preview.AgentPolicies[0]
	if pol.MaxExecutionSeconds != 120 || pol.MaxToolCalls != 6 || pol.MaxRecoveryTurns != 2 || pol.CompressAtTurns != 20 || pol.KeepRecentTurns != 6 || !pol.CacheAfterSystem || !pol.CacheAfterTools {
		t.Fatalf("unexpected evaluated AgentPolicy: %+v", pol)
	}
	if len(preview.Tools) != 1 || !preview.Tools[0].RequiresConfirmation || len(preview.Tools[0].InjectedFields) != 1 || preview.Tools[0].InjectedFields[0] != "tenant_id" {
		t.Fatalf("unexpected evaluated ToolContract: %+v", preview.Tools)
	}

	// CP3: Highbay changes prompts only in a live target it runs; with none
	// running, a prompt draft is refused with the declared no_live_target
	// error. live_test.go covers drafts on a running live target.
	promptID := "orders.refund.system"
	_, err = cp.DraftOverride(ctx, &genhighbay.DraftOverridePayload{
		PromptID:   promptID,
		NewContent: "You are a concise, empathetic refund specialist.",
	})
	assert.Equal(t, "no_live_target", goaErrorName(err))

	// Verified bearer-token authenticator rejects unauthenticated HTTP requests and accepts valid bearer token.
	auth := workflowAuthenticator(map[string]Principal{
		"secret-token-alice": {ID: "alice@example.com"},
	})
	srv := httptest.NewServer(NewHTTPHandler(cp, auth))
	defer srv.Close()

	unauthResp, err := http.Get(srv.URL + "/golden-path")
	if err != nil {
		t.Fatalf("GET /golden-path failed: %v", err)
	}
	if closeErr := unauthResp.Body.Close(); closeErr != nil {
		t.Fatalf("close unauthResp: %v", closeErr)
	}
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without bearer token, got %d", unauthResp.StatusCode)
	}

	authReq, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/golden-path", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	authReq.Header.Set("Authorization", "Bearer secret-token-alice")
	authResp, err := http.DefaultClient.Do(authReq)
	if err != nil {
		t.Fatalf("authenticated GET /golden-path failed: %v", err)
	}
	if closeErr := authResp.Body.Close(); closeErr != nil {
		t.Fatalf("close authResp: %v", closeErr)
	}
	if authResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK with valid bearer token, got %d", authResp.StatusCode)
	}

	// MCP Adapter ToolsList and ResourcesRead.
	adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)
	toolsRes, err := adapter.ToolsList(ctx, &genmcpadapter.ToolsListPayload{})
	if err != nil {
		t.Fatalf("ToolsList: %v", err)
	}
	toolNames := make([]string, 0, len(toolsRes.Tools))
	for _, tool := range toolsRes.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	assert.ElementsMatch(t, []string{
		"begin_change", "begin_migration_change", "get_brief", "record_brief_outcomes",
		"record_brief_source_reads", "address_brief_correction",
		"propose_change", "revise_change", "confirm_intent", "get_change", "configure_model", "init_project", "generate_code", "preview_architecture", "draft_override", "approve_merge", "diff",
		"start_live_target", "stop_live_target", "get_live_target", "open_views",
		"verify_change", "get_verification", "review_verification", "list_verifications",
		"check_project", "update_dependencies", "read_check_output",
		"get_test_repair_assignment", "check_test_repair",
		"get_legacy_cleanup_assignment", "check_legacy_cleanup",
		"list_traces", "refresh_story", "get_story_refresh", "update_draft", "list_changes", "decline_revision",
		"get_build", "get_builder_assignment",
		"get_test_writer_assignment", "report_tests_finished", "propose_service_startup",
		"get_studio_snapshot", "read_design_detail", "get_skeptic_assignment", "submit_design_review", "record_dissent_response",
		"take_design_update", "read_assigned_overlap_input", "refresh_design_update", "refresh_drawing_review", "report_design_update_attention", "report_progress",
		"ask_person", "withdraw_question",
	}, toolNames)
	// The views page reads the server directly; no tool asks a client to
	// embed a page for its result.
	for _, tool := range toolsRes.Tools {
		if strings.Contains(string(tool.Meta), "resourceUri") {
			t.Fatalf("tool %q links a UI resource: _meta=%s", tool.Name, tool.Meta)
		}
	}
	resources, err := adapter.ResourcesList(ctx, &genmcpadapter.ResourcesListPayload{})
	if err != nil {
		t.Fatalf("ResourcesList: %v", err)
	}
	resourceURIs := make([]string, 0, len(resources.Resources))
	for _, resource := range resources.Resources {
		resourceURIs = append(resourceURIs, resource.URI)
	}
	assert.ElementsMatch(t, []string{goldenpath.ResourceURI, "highbay://model-diagram-writing"}, resourceURIs)

	goldenRes, err := adapter.ResourcesRead(ctx, &genmcpadapter.ResourcesReadPayload{URI: goldenpath.ResourceURI})
	if err != nil {
		t.Fatalf("ResourcesRead(%s) failed: %v", goldenpath.ResourceURI, err)
	}
	goldenComplete, ok := goldenRes.Outcome.AsComplete()
	if !ok || len(goldenComplete.Contents) != 1 || goldenComplete.Contents[0].Text == nil || *goldenComplete.Contents[0].Text != goldenpath.ResourceMarkdown() {
		t.Fatalf("unexpected highbay://golden-path content: %+v", goldenRes)
	}

	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(name)))
		require.NoError(t, err)
		assert.Equal(t, want, string(got), "evaluation preserves the fixture input")
	}

	// Pin the cheap consumer fixture to the real evaluator's complete output
	// for its exact design, which omits this journey's extra history/cache policy.
	writeWorkspaceFiles(t, filepath.Join(workspace, draftFolderName),
		goaGoaAIDSLFixture(t, architectureTestDesign))
	fixtureCard := mustProposeFromRefresh(t, cp, ctx, "chg-architecture-fixture",
		"Preserve the architecture fixture.", clearAnalysis)
	actual := loadMetadataRecord(t, cp, fixtureCard.ChangeID).latest().architecture
	require.NotNil(t, actual)
	assert.Equal(t, architectureSnapshotForTest(actual.DesignDigest, "orders"), actual,
		"the saved consumer fixture must match its real evaluated design")
}

// goaGoaAIDSLFixture returns private workspace values for the committed
// target graph. Root versions must match before the evaluator runs.
func goaGoaAIDSLFixture(t *testing.T, design string) map[string]string {
	t.Helper()
	profileDir := filepath.Join("..", "testmodule", "testdata", "goa-goaai-dsl")
	files := map[string]string{"design/design.go": design}
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(profileDir, name))
		require.NoError(t, err, "fixture input incomplete: read committed Goa and Goa-AI DSL profile")
		files[name] = string(data)
	}
	mod, err := modfile.Parse("go.mod", []byte(files["go.mod"]), nil)
	require.NoError(t, err)
	for _, path := range []string{"goa.design/goa/v3", "goa.design/goa-ai"} {
		found := false
		for _, dependency := range mod.Require {
			if dependency.Mod.Path == path {
				found = true
				require.Equal(t, testmodule.HighbayVersion(t, path), dependency.Mod.Version,
					"fixture input incomplete: update the profile after changing root requirements")
			}
		}
		require.True(t, found, "fixture input incomplete: profile must require %s", path)
	}
	return files
}

// TestConfirmIntentRefinesNeedsConfirmationAndConfirmedCards verifies that the
// owner can confirm a card and later refine its answers or examples against
// the current request_revision, that unchanged submissions return the card as
// it is, and that stale revisions, other principals and previews bound to an
// earlier revision are refused.
func TestConfirmIntentRefinesNeedsConfirmationAndConfirmedCards(t *testing.T) {
	t.Parallel()
	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	bobCtx := WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "bob@example.com", Kind: CallerUser})
	ambiguous := refundAnalysis("Refunds up to $50 are instant.", &genhighbay.CP1AnalysisAmbiguity{
		Question: "Is $50.00 itself instant?", Options: []string{"instant", "manager"},
	})
	unambiguous := refundAnalysis("Refunds up to $50 are instant.")
	propose := func(t *testing.T, analysis *genhighbay.CP1Analysis) (*ControlPlane, *genhighbay.ChangeCard) {
		t.Helper()
		cp := newControlPlane(t, Options{})
		return cp, mustPropose(t, cp, aliceCtx, "chg", "Refunds up to $50 are instant.", analysis)
	}
	confirm := func(ctx context.Context, cp *ControlPlane, rev string, answers map[string]string, examples []*genhighbay.AcceptanceExample) (*genhighbay.ChangeCard, error) {
		return cp.ConfirmIntent(ctx, &genhighbay.ConfirmIntentPayload{ChangeID: "chg", RequestRevision: rev, Answers: answers, Examples: examples})
	}
	edited := func(card *genhighbay.ChangeCard, outcome string) []*genhighbay.AcceptanceExample {
		ex := *card.Examples[0]
		ex.ExpectedOutcome = outcome
		return []*genhighbay.AcceptanceExample{&ex}
	}

	t.Run("needs_confirmation card is confirmed, then refined", func(t *testing.T) {
		cp, proposed := propose(t, ambiguous)
		if proposed.Status != StatusNeedsConfirmation {
			t.Fatalf("status = %q, want %q", proposed.Status, StatusNeedsConfirmation)
		}
		instant := map[string]string{"chg-ambiguity-01": "instant"}
		first, err := confirm(aliceCtx, cp, proposed.RequestRevision, instant, proposed.Examples)
		if err != nil {
			t.Fatalf("first confirm: %v", err)
		}
		if first.Status != StatusConfirmed || first.RequestRevision == proposed.RequestRevision {
			t.Fatalf("first confirm = %q at %q, want confirmed at a new revision", first.Status, first.RequestRevision)
		}

		same, err := confirm(aliceCtx, cp, first.RequestRevision, map[string]string{"chg-ambiguity-01": "instant"}, edited(first, first.Examples[0].ExpectedOutcome))
		if err != nil {
			t.Fatalf("unchanged confirm: %v", err)
		}
		if same.RequestRevision != first.RequestRevision {
			t.Fatalf("unchanged answers and examples moved the revision from %q to %q", first.RequestRevision, same.RequestRevision)
		}

		manager, err := confirm(aliceCtx, cp, first.RequestRevision, map[string]string{"chg-ambiguity-01": "manager"}, first.Examples)
		if err != nil {
			t.Fatalf("changed answer: %v", err)
		}
		if manager.RequestRevision == first.RequestRevision || manager.Answers["chg-ambiguity-01"] != "manager" {
			t.Fatalf("changed answer kept revision %q or answer %v", manager.RequestRevision, manager.Answers)
		}
		if manager.Summary != first.Summary || manager.Prompt != first.Prompt {
			t.Fatal("refinement changed the prompt or summary")
		}

		if _, err := confirm(aliceCtx, cp, first.RequestRevision, instant, first.Examples); err == nil || !strings.Contains(err.Error(), "request_revision mismatch") {
			t.Fatalf("stale revision err = %v, want request_revision mismatch", err)
		}
		if _, err := confirm(bobCtx, cp, manager.RequestRevision, instant, manager.Examples); err == nil || !strings.Contains(err.Error(), "is not the owner") {
			t.Fatalf("other principal err = %v, want owner refusal", err)
		}
		if _, err := confirm(aliceCtx, cp, manager.RequestRevision, map[string]string{}, manager.Examples); err == nil || !strings.Contains(err.Error(), "missing confirmation answer") {
			t.Fatalf("missing answer err = %v, want missing confirmation answer", err)
		}

		_, err = cp.PreviewArchitecture(aliceCtx, &genhighbay.PreviewArchitecturePayload{
			ChangeID: "chg", RequestRevision: first.RequestRevision,
		})
		if err == nil || !strings.Contains(err.Error(), "neither the revision in force nor the proposed revision") {
			t.Fatalf("preview bound to the earlier revision err = %v, want refusal of a replaced revision", err)
		}
	})

	t.Run("a user-confirmed card is refined later", func(t *testing.T) {
		cp, proposed := propose(t, unambiguous)
		proposed = mustConfirmNoop(t, cp, aliceCtx, proposed)
		if proposed.Status != StatusConfirmed {
			t.Fatalf("status = %q, want %q", proposed.Status, StatusConfirmed)
		}
		same, err := confirm(aliceCtx, cp, proposed.RequestRevision, map[string]string{}, proposed.Examples)
		if err != nil {
			t.Fatalf("unchanged confirm: %v", err)
		}
		if same.RequestRevision != proposed.RequestRevision {
			t.Fatalf("unchanged submission moved the revision from %q to %q", proposed.RequestRevision, same.RequestRevision)
		}

		refined, err := confirm(aliceCtx, cp, proposed.RequestRevision, map[string]string{}, edited(proposed, "Waits for a manager"))
		if err != nil {
			t.Fatalf("changed example: %v", err)
		}
		if refined.RequestRevision == proposed.RequestRevision || refined.Examples[0].ExpectedOutcome != "Waits for a manager" {
			t.Fatalf("changed example kept revision %q or outcome %q", refined.RequestRevision, refined.Examples[0].ExpectedOutcome)
		}
		if refined.ConfirmedBy == nil || *refined.ConfirmedBy != "alice@example.com" {
			t.Fatalf("confirmed_by = %v, want alice@example.com", refined.ConfirmedBy)
		}
	})
}

// TestGetChangeLetsAStaleEditorRecover verifies the stale-edit recovery path:
// two editors start from the same card, the second saves first, the first is
// refused for its stale revision, reads the current card with get_change, and
// succeeds only when it resubmits against that card's revision. It also checks
// that get_change is owner-only, fails for an unknown change_id, never changes
// the card, and is served at GET /changes/{change_id}.
func TestGetChangeLetsAStaleEditorRecover(t *testing.T) {
	t.Parallel()
	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	bobCtx := WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "bob@example.com", Kind: CallerUser})
	cp := newControlPlane(t, Options{})
	start := mustPropose(t, cp, aliceCtx, "chg", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	withOutcome := func(card *genhighbay.ChangeCard, outcome string) []*genhighbay.AcceptanceExample {
		ex := *card.Examples[0]
		ex.ExpectedOutcome = outcome
		return []*genhighbay.AcceptanceExample{&ex}
	}

	// Editor B saves first; editor A then submits against the revision both started from.
	saved, err := cp.ConfirmIntent(aliceCtx, &genhighbay.ConfirmIntentPayload{ChangeID: "chg", RequestRevision: start.RequestRevision, Answers: map[string]string{}, Examples: withOutcome(start, "Waits for a manager")})
	if err != nil {
		t.Fatalf("editor B confirm: %v", err)
	}
	_, err = cp.ConfirmIntent(aliceCtx, &genhighbay.ConfirmIntentPayload{ChangeID: "chg", RequestRevision: start.RequestRevision, Answers: map[string]string{}, Examples: withOutcome(start, "Store credit within a day")})
	if err == nil || !strings.Contains(err.Error(), "request_revision mismatch") {
		t.Fatalf("editor A stale submit err = %v, want request_revision mismatch", err)
	}

	current, err := cp.GetChange(aliceCtx, &genhighbay.GetChangePayload{ChangeID: "chg"})
	if err != nil {
		t.Fatalf("GetChange: %v", err)
	}
	if current.RequestRevision != saved.RequestRevision || current.Examples[0].ExpectedOutcome != "Waits for a manager" {
		t.Fatalf("GetChange = revision %q outcome %q, want editor B's saved card", current.RequestRevision, current.Examples[0].ExpectedOutcome)
	}
	again, err := cp.GetChange(aliceCtx, &genhighbay.GetChangePayload{ChangeID: "chg"})
	if err != nil || again.RequestRevision != current.RequestRevision {
		t.Fatalf("second GetChange = %v, %v; reading must not change the card", again, err)
	}

	resubmitted, err := cp.ConfirmIntent(aliceCtx, &genhighbay.ConfirmIntentPayload{ChangeID: "chg", RequestRevision: current.RequestRevision, Answers: map[string]string{}, Examples: withOutcome(current, "Store credit within a day")})
	if err != nil {
		t.Fatalf("editor A resubmit after reading: %v", err)
	}
	if resubmitted.RequestRevision == current.RequestRevision {
		t.Fatal("editor A's reviewed change kept the revision")
	}

	if _, err := cp.GetChange(bobCtx, &genhighbay.GetChangePayload{ChangeID: "chg"}); err == nil || !strings.Contains(err.Error(), "is not the owner") {
		t.Fatalf("other principal GetChange err = %v, want owner refusal", err)
	}
	if _, err := cp.GetChange(aliceCtx, &genhighbay.GetChangePayload{ChangeID: "missing"}); err == nil || !strings.Contains(err.Error(), `unknown change_id "missing"`) {
		t.Fatalf("unknown GetChange err = %v, want unknown change_id", err)
	}

	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"alice-token": {ID: "alice@example.com"}})))
	defer srv.Close()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/changes/chg", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer alice-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /changes/chg: %v", err)
	}
	defer resp.Body.Close()
	var body struct {
		RequestRevision string `json:"request_revision"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode GET /changes/chg: %v", err)
	}
	if resp.StatusCode != http.StatusOK || body.RequestRevision != resubmitted.RequestRevision {
		t.Fatalf("GET /changes/chg = %d revision %q, want 200 and %q", resp.StatusCode, body.RequestRevision, resubmitted.RequestRevision)
	}
}

// newControlPlane supplies an idle team and separate temporary directories
// for the workspace and cards unless the test specifies them. It closes the
// control plane when the test ends.
func newControlPlane(t *testing.T, opts Options) *ControlPlane {
	t.Helper()
	if opts.CardsDir == "" {
		opts.CardsDir = t.TempDir()
	}
	if opts.WorkspaceDir == "" {
		opts.WorkspaceDir = realTempDir(t)
	}
	if opts.Team == nil {
		opts.Team = testTeamBinding()
	}
	if opts.BuildCacheDir == "" {
		opts.BuildCacheDir = testmodule.CompilerCache(t)
	}
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	// No global assignment wait bound: the bounded wait's deadline also
	// covers the first derivation, so a short global bound makes ordinary
	// non-waiting reads fail whenever deriving the outcome takes longer
	// than the bound. Tests that deliberately read a waiting outcome set
	// their own short bound and assert the wait.
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	return cp
}

// newControlPlaneFixture models a project whose design is already established
// unless the test supplies a specific repository observation to exercise.
func newControlPlaneFixture(opts Options) (*ControlPlane, error) {
	if opts.ObserveWorkspace == nil {
		opts.ObserveWorkspace = observeEstablishedTestWorkspace
	}
	if opts.OperationObserver == nil {
		opts.OperationObserver = ignoreOperation
	}
	return New(opts)
}

// ignoreOperation completes transport lifetimes in fixtures with no project server.
func ignoreOperation(Principal) func() { return func() {} }

// observeEstablishedTestWorkspace models the ready workspace that ordinary
// control-plane fixtures use before testing design or build.
func observeEstablishedTestWorkspace(context.Context, string) (WorkspaceObservation, error) {
	return WorkspaceObservation{Established: true}, nil
}

// refundAnalysis returns the analysis these tests send for the instant-refund
// feature request: summary, the given open questions (none when omitted), one
// deterministic example at the $50.00 limit, and one tenant-isolation rule the
// change keeps.
func refundAnalysis(summary string, questions ...*genhighbay.CP1AnalysisAmbiguity) *genhighbay.CP1Analysis {
	return &genhighbay.CP1Analysis{
		Summary:     summary,
		Ambiguities: append([]*genhighbay.CP1AnalysisAmbiguity{}, questions...),
		Examples: []*genhighbay.CP1AnalysisExample{{
			Scenario:         "Refund at the limit",
			InputSummary:     "Order total $50.00",
			ExpectedOutcome:  "Instant store credit",
			VerificationKind: "deterministic",
		}},
		PreservedBehaviors: []string{"Cross-tenant order lookups return 404 Not Found."},
	}
}

// mustPropose proposes changeID with prompt and analysis as the principal in
// ctx and fails the test when the control plane refuses it.
func mustPropose(
	t *testing.T,
	cp *ControlPlane,
	ctx context.Context,
	changeID, prompt string,
	analysis *genhighbay.CP1Analysis,
) *genhighbay.ChangeCard {
	t.Helper()
	card, err := proposeWithBriefFixture(t, cp, ctx, prompt, &genhighbay.ProposeChangePayload{ChangeID: changeID, Analysis: analysis})
	require.NoError(t, err)
	return card
}

// postJSON sends body to url with the bearer token and returns the HTTP
// status and response body.
func postJSON(t *testing.T, url, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	workflowAuthorization(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var out bytes.Buffer
	_, err = out.ReadFrom(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, out.String()
}

// proposeArgs encodes p as the MCP arguments of a propose_change call.
func proposeArgs(t *testing.T, p *genhighbay.ProposeChangePayload) json.RawMessage {
	t.Helper()
	raw, err := genhighbay.EncodeProposeChangePayload(p)
	require.NoError(t, err)
	return raw
}

// reviseArgs encodes p as the MCP arguments of a revise_change call.
func reviseArgs(t *testing.T, p *genhighbay.ReviseChangePayload) json.RawMessage {
	t.Helper()
	raw, err := genhighbay.EncodeReviseChangePayload(p)
	require.NoError(t, err)
	return raw
}

// TestUnchangedConfirmationFromAnotherSessionKeepsRevision preserves approval bindings across memory-only browser sessions.
func TestUnchangedConfirmationFromAnotherSessionKeepsRevision(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	spec := reportSpec{SuiteID: "suite", SuiteCommit: strings.Repeat("b", 40), Environment: "sim", Artifacts: map[string]string{"app": "artifact"}}
	target := &promotionTargetStub{artifacts: spec.Artifacts}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t), PromotionTarget: target, TracerProvider: provider}))
	auth := fixtureCredentials(map[string]Principal{
		"guide":  {ID: "owner", CallerID: "guide", Kind: CallerGuide},
		"first":  {ID: "owner", CallerID: "session-one", Kind: CallerUser},
		"second": {ID: "owner", CallerID: "session-two", Kind: CallerUser},
	})
	srv := httptest.NewServer(NewHTTPHandler(cp, auth))
	defer srv.Close()
	card := saveProposedCardFixture(t, cp, "owner", "session-change", "Keep the same rules", refundAnalysis("Keep the same rules"))
	card = attachBuildSnapshot(t, cp, card.ChangeID)
	first := WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "session-one", Kind: CallerUser})
	reviewed := readAgreementReviewFixture(t, cp, first, card)
	payload := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		ReviewedPredecessors: reviewed.Predecessors,
		ReviewedChoices:      reviewed.Choices, ReviewedRemovals: reviewed.Removals,
		Answers: map[string]string{}, Examples: card.Examples,
	}
	raw, err := genhighbay.EncodeConfirmIntentPayload(payload)
	require.NoError(t, err)
	send := func(token string, raw []byte) *genhighbay.ChangeCard {
		request, err := http.NewRequest(http.MethodPost, srv.URL+"/changes/confirm", bytes.NewReader(raw))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
		response, err := srv.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		result, err := genhighbay.DecodeChangeCard(body)
		require.NoError(t, err)
		return result
	}
	confirmed := send("first", raw)
	saveStoredBuildFixture(t, cp, confirmed)
	candidate := commitBuilderCandidateFixture(t, cp, confirmed)
	target.report = passingReport(t, confirmed.RequestRevision, candidate, spec)
	approved, err := cp.ApproveMerge(first, approveTargetFixture(t, cp, target.report))
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	payload.RequestRevision = approved.RequestRevision
	raw, err = genhighbay.EncodeConfirmIntentPayload(payload)
	require.NoError(t, err)
	unchanged := send("second", raw)
	assert.Equal(t, approved.RequestRevision, unchanged.RequestRevision)
	assert.Equal(t, approved.Approval, unchanged.Approval)
	require.NotNil(t, unchanged.ConfirmedBy)
	assert.Equal(t, "owner", *unchanged.ConfirmedBy)
	second := WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "session-two", Kind: CallerUser})
	history, err := cp.ListTraces(second, &genhighbay.ListTracesPayload{Status: "all", Limit: 100})
	require.NoError(t, err)
	callers := map[string]bool{}
	for _, span := range history.Spans {
		if span.Name == "highbay.request.confirm_intent" {
			callers[span.Attributes["highbay.caller_id"]] = true
		}
	}
	assert.True(t, callers["session-one"])
	assert.True(t, callers["session-two"])
	for _, span := range exporter.GetSpans() {
		for _, attr := range span.Attributes {
			assert.NotEqual(t, "highbay.caller_id", string(attr.Key))
			assert.NotEqual(t, "highbay.caller_kind", string(attr.Key))
		}
	}
}
