//go:build e2e

// This file verifies the three-service Incidents reference system's live prompt
// trial journey through the project server's composition root and authenticated
// MCP endpoint against committed HEAD.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"goa.design/goa-ai/features/model/gateway"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/prompt"
	goahttp "goa.design/goa/v3/http"
	"google.golang.org/grpc"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// liveNoopModel satisfies gateway.WithProvider for live prompt-override verification.
type liveNoopModel struct{}

// incidentsSystemPrompt is the Incident Commander agent's system prompt in examples/incidents.
const incidentsSystemPrompt = "commander.incident-commander.system"

// TestIncidentsLiveCopyAppliesADraftThroughTheProjectServer runs the three-service
// Incidents reference system's live prompt-draft journey through the project
// server's composition root and authenticated MCP endpoint against committed HEAD.
// The operator stores verification settings for examples/incidents with
// highbay verification set and configures a loopback model gateway. A draft
// with no live copy is refused with no_live_target. After proposing and
// agreeing a Studio change, start_live_target builds all three service binaries
// (intake, correlator, commander) from HEAD and starts them through
// examples/incidents/eval --live; draft_override updates commander's system
// prompt in memory, refuses invalid templates and unknown prompts, and
// stop_live_target tears down all processes and directories cleanly.
func TestIncidentsLiveCopyAppliesADraftThroughTheProjectServer(t *testing.T) {
	isolateLocalWork(t)
	for _, name := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", verify.LiveModelGatewayEnv, verify.LiveModelProviderEnv, verify.LiveModelNameEnv} {
		t.Setenv(name, "")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	headOut, err := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", "--verify", "HEAD^{commit}").Output()
	require.NoError(t, err)
	head := strings.TrimSpace(string(headOut))

	cloned := filepath.Join(t.TempDir(), "candidate")
	clone := exec.CommandContext(t.Context(), "git", "clone", "--no-hardlinks", "--no-checkout", repo, cloned)
	clone.Env = testGitEnv()
	clonedOutput, err := clone.CombinedOutput()
	require.NoError(t, err, string(clonedOutput))
	runTestGit(t, cloned, "checkout", "--detach", head)
	repo = cloned
	workspace := filepath.Join(repo, "examples", "incidents")

	settings, err := json.Marshal(map[string]any{
		"candidate_repo":   repo,
		"candidate_module": "examples/incidents",
		"binaries": map[string]string{
			"intake":     "./services/intake/cmd/intake",
			"correlator": "./services/correlator/cmd/correlator",
			"commander":  "./services/commander/cmd/commander",
		},
		"suite_repo":    repo,
		"suite_commit":  head,
		"suite_module":  "examples/incidents/eval",
		"suite_command": "./gen/cmd/incidents-evals",
		"timeout":       "30m",
	})
	require.NoError(t, err)
	settingsFile := filepath.Join(t.TempDir(), "verification.json")
	require.NoError(t, os.WriteFile(settingsFile, settings, 0o600))
	t.Chdir(workspace)
	require.NoError(t, runProjectSettings("verification", []string{"set", settingsFile}, io.Discard))

	gwSrv, err := gateway.NewServer(gateway.WithProvider(liveNoopModel{}))
	require.NoError(t, err)
	grpcSrv := grpc.NewServer()
	gateway.RegisterGRPCServer(grpcSrv, gwSrv)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- grpcSrv.Serve(lis)
	}()
	t.Cleanup(func() {
		grpcSrv.Stop()
		if err := <-serveErr; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("model gateway serve: %v", err)
		}
		if err := lis.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close model gateway listener: %v", err)
		}
	})

	opts, err := serveOptions(os.Environ(), workspace)
	require.NoError(t, err)
	opts.BuildCacheDir = testmodule.CompilerCache(t)
	opts.Team = fixtureWorkflowTeam("operator@example.com")
	// Startup cleanup removes the executor directory before the MCP call
	// returns. Keep the control plane's redacted trace detail for failures.
	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	opts.TracerProvider = provider
	t.Cleanup(func() {
		assert.NoError(t, provider.Shutdown(context.Background()))
		if !t.Failed() {
			return
		}
		for _, span := range spans.Ended() {
			if span.Name() != "controlplane.start_live_target" {
				continue
			}
			for _, event := range span.Events() {
				for _, attr := range event.Attributes {
					if attr.Key == "executor_log_tail" {
						t.Logf("Live target executor output\n%s", attr.Value.AsString())
					}
				}
			}
		}
	})
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { closeRetaining(cp, opts.CardsDir, opts.RunsDir) })

	gwAddr := lis.Addr().String()
	_, err = cp.ConfigureModel(controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser}), &genhighbay.ConfigureModelPayload{
		GatewayAddr: &gwAddr,
	})
	require.NoError(t, err)

	auth := workflowAuthenticator(map[string]controlplane.Principal{"test-token": {ID: "operator@example.com"}})
	srv := httptest.NewServer(controlplane.NewHTTPHandler(cp, auth))
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	transport := genmcpclient.NewClient(serverURL.Scheme, serverURL.Host,
		&bearerDoer{client: srv.Client(), token: "test-token"},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := &genmcphighbay.Client{ToolsCallEndpoint: transport.ToolsCall()}

	refused := incidentsDraftRefusal(t, stepContext(t, journeyQuickWait), client, incidentsSystemPrompt, "Keep mitigations concise.")
	assert.Contains(t, refused, "start_live_target", "with no live copy, the refusal names the step that enables drafts")

	// Add a concrete Day-2 Example in the Architect draft so Studio agreement passes cleanly.
	draft, err := genhighbay.DecodeDraftUpdateResult(
		trustedSuiteCall(t, stepContext(t, journeyStepWait), client, "update_draft", []byte("{}")))
	require.NoError(t, err)
	storyPath := filepath.Join(draft.DraftFolder, "design/stories/incidents.go")
	replaceOnce(t, storyPath, "\t\tExample(\"sev1_checkout_canary\"",
		"\t\tExample(\"live_prompt_rehearsal\", \"Rehearse concise Incident Commander guidance\", func() {\n"+
			"\t\t\tInput(`POST /webhooks/alerts {\"service_slug\":\"checkout\",\"severity\":\"sev1\",\"symptom\":\"5xx spike\"}`)\n"+
			"\t\t\tExpect(`Commander summarizes correlation concisely before confirmation`)\n"+
			"\t\t\tKind(\"deterministic\")\n"+
			"\t\t})\n\n\t\tExample(\"sev1_checkout_canary\"")

	phaseStart := time.Now()
	refresh := trustedSuiteRefresh(t, stepContext(t, journeyStepWait), client)
	t.Logf("refresh: %s", time.Since(phaseStart))
	const words = "Summarize correlation evidence concisely before asking for rollback confirmation."
	changeID := beginJourneyChange(t, stepContext(t, journeyQuickWait), client, words)
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID:         changeID,
		StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Keep canary rollback confirmation rules unchanged while tightening Incident Commander summaries.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{"Canary rollbacks still pause for responder confirmation."},
		},
	})
	require.NoError(t, err)
	proposed, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "propose_change", args)))
	require.NoError(t, err)

	userCtx := controlplane.WithPrincipal(stepContext(t, journeyQuickWait), controlplane.Principal{
		ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser,
	})
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "rollback_gate",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Always require on-call confirmation before rollback"),
		}},
	})
	require.NoError(t, err)

	agreement := studioWaiverAgreement(t, userCtx, cp.GetStudioSnapshot, proposed)
	args, err = genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID:             proposed.ChangeID,
		RequestRevision:      proposed.RequestRevision,
		ReviewedPredecessors: agreement.Review.Predecessors,
		Answers:              map[string]string{},
		Examples:             []*genhighbay.AcceptanceExample{},
		WaiveSkeptic:         true,
		WaiveReviewID:        agreement.ReviewID,
		ReviewedChoices:      agreement.Review.Choices,
		ReviewedRemovals:     agreement.Review.Removals,
	})
	require.NoError(t, err)
	card, err := genhighbay.DecodeChangeCard(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "confirm_intent", args))
	require.NoError(t, err)
	require.Equal(t, controlplane.StatusConfirmed, card.Status)

	args, err = genhighbay.EncodeStartLiveTargetPayload(&genhighbay.StartLiveTargetPayload{
		ChangeID:        card.ChangeID,
		CandidateCommit: head,
	})
	require.NoError(t, err)
	phaseStart = time.Now()
	started, err := genhighbay.DecodeLiveTargetRecord(trustedSuiteCall(t, stepContext(t, journeyOwnerWait), client, "start_live_target", args))
	t.Logf("start live target: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.Equal(t, head, started.CandidateCommit)
	require.NotEmpty(t, started.URL)

	const text = "You are the Incident Commander agent. Summarize correlation findings in one sentence and never roll back without confirmation."
	serviceKey := "commander"
	args, err = genhighbay.EncodeDraftOverridePayload(&genhighbay.DraftOverridePayload{
		ServiceKey: &serviceKey,
		PromptID:   incidentsSystemPrompt,
		NewContent: text,
	})
	require.NoError(t, err)
	phaseStart = time.Now()
	drafted, err := genhighbay.DecodeDraftOverrideResult(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "draft_override", args))
	t.Logf("draft override: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.Equal(t, prompt.VersionFromTemplate(text), drafted.PromptVersion,
		"the Incidents live copy accepted the exact drafted prompt text")
	assert.Contains(t, drafted.Message, head)

	assert.Contains(t, incidentsDraftRefusal(t, stepContext(t, journeyQuickWait), client, incidentsSystemPrompt, "Hello {{ .Name"), "does not render",
		"text that does not render is refused")
	assert.Contains(t, incidentsDraftRefusal(t, stepContext(t, journeyQuickWait), client, "commander.incident-commander.other", "Hello."), `service "commander" on the running live target has no prompt "commander.incident-commander.other"`,
		"an unregistered prompt is refused")

	liveStatus, err := cp.GetLiveTarget(controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser}))
	require.NoError(t, err)
	running, ok := liveStatus.LiveTarget.AsRunning()
	require.True(t, ok)
	var commanderURL string
	for _, svc := range running.Services {
		if svc.ServiceKey == "commander" {
			commanderURL = svc.URL
		}
	}
	require.NotEmpty(t, commanderURL)
	assert.Equal(t, http.StatusUnauthorized, incidentsPromptStatus(t, commanderURL, "not-the-minted-key"),
		"commander accepts prompt overrides only for the key Highbay minted")

	stopCtx := stepContext(t, 3*time.Minute)
	phaseStart = time.Now()
	stopped, err := genhighbay.DecodeStopLiveTargetResult(trustedSuiteCall(t, stopCtx, client, "stop_live_target", []byte(fmt.Sprintf(`{"candidate_commit":%q}`, head))))
	t.Logf("stop live target: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.True(t, stopped.Stopped)
	liveDirs, err := verifyrun.LeftoverLiveDirs(controlplane.LiveRoot(opts.CardsDir))
	require.NoError(t, err)
	assert.Empty(t, liveDirs, "stopping the live copy removes its processes and directory")
	refused = incidentsDraftRefusal(t, stepContext(t, journeyQuickWait), client, incidentsSystemPrompt, text)
	assert.Contains(t, refused, "start_live_target", "after stopping, drafts are refused again")
}

// Complete fails because live prompt checks exercise prompt registry overrides directly.
func (liveNoopModel) Complete(context.Context, *model.Request) (*model.Response, error) {
	return nil, errors.New("live prompt test model does not run completions")
}

// Stream fails because live prompt checks exercise prompt registry overrides directly.
func (liveNoopModel) Stream(context.Context, *model.Request) (model.Streamer, error) {
	return nil, errors.New("live prompt test model does not run streams")
}

// incidentsDraftRefusal calls draft_override for a commander prompt template,
// requires the tool to refuse it, and returns the refusal text.
func incidentsDraftRefusal(t *testing.T, ctx context.Context, client *genmcphighbay.Client, promptID, text string) string {
	t.Helper()
	serviceKey := "commander"
	args, err := genhighbay.EncodeDraftOverridePayload(&genhighbay.DraftOverridePayload{
		ServiceKey: &serviceKey,
		PromptID:   promptID,
		NewContent: text,
	})
	require.NoError(t, err)
	result, err := client.ToolsCall(ctx, &genmcphighbay.ToolsCallPayload{Name: "draft_override", Arguments: args})
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok, "draft_override completes in the same call")
	require.True(t, complete.IsError != nil && *complete.IsError, "draft_override must refuse %q", text)
	return toolErrorText(complete.Content)
}

// incidentsPromptStatus sends an unauthenticated or mismatched-key prompt
// override directly to origin and returns the HTTP status code.
func incidentsPromptStatus(t *testing.T, origin, key string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, origin+"/prompts/"+incidentsSystemPrompt,
		strings.NewReader(`{"template":"Hijacked."}`))
	require.NoError(t, err)
	req.Header.Set("X-Live-Target-Key", key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}
