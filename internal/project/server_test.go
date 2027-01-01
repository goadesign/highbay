package project

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	genprojectclient "github.com/goadesign/highbay/gen/http/project/client"
	genmcp "github.com/goadesign/highbay/gen/mcp_highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goacodegen "goa.design/goa/v3/codegen"
	goahttp "goa.design/goa/v3/http"
)

// newControlPlaneFixture represents a project already past first-use setup.
func newControlPlaneFixture(opts controlplane.Options) (*controlplane.ControlPlane, error) {
	if opts.ObserveWorkspace == nil {
		opts.ObserveWorkspace = func(context.Context, string) (controlplane.WorkspaceObservation, error) {
			return controlplane.WorkspaceObservation{Established: true}, nil
		}
	}
	if opts.OperationObserver == nil {
		opts.OperationObserver = func(controlplane.Principal) func() { return func() {} }
	}
	return controlplane.New(opts)
}

type headerDoer struct {
	client  *http.Client
	token   string
	browser bool
}

func (d headerDoer) Do(r *http.Request) (*http.Response, error) {
	if d.token != "" {
		r.Header.Set("Authorization", "Bearer "+d.token)
	}
	if d.browser {
		// A page's request says it is same-origin and names the page's
		// origin, which is the address it is sent to.
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Origin", "http://"+r.URL.Host)
		r.Header.Set("Highbay-UI-Build", controlplane.ViewsPageScriptSHA256)
	}
	return d.client.Do(r)
}

// TestProjectIdentitySessionsAndRoles exercises real generated HTTP and MCP consumers without starting agents or models.
func TestProjectIdentitySessionsAndRoles(t *testing.T) {
	state := testState(t)
	fakes, dependencies := fixtureTeam(t.Context())
	server, err := NewServer(state, func() {}, dependencies)
	require.NoError(t, err)
	var ownerOperations atomic.Int64
	cp, err := newControlPlaneFixture(controlplane.Options{
		CardsDir:     state.CardsDir(),
		WorkspaceDir: state.Record.Directory,
		Team:         &controlplane.TeamBinding{Owner: state.Record.Owner, Service: server},
		OperationObserver: func(principal controlplane.Principal) func() {
			if principal.Kind == controlplane.CallerUser {
				ownerOperations.Add(1)
			}
			return func() {}
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cp.Close()) })
	api := httptest.NewUnstartedServer(server.Handler(controlplane.NewHTTPHandler(cp, server.Authenticate)))
	require.NoError(t, api.Listener.Close())
	api.Listener, err = net.Listen("tcp", state.Address())
	require.NoError(t, err)
	api.Start()
	t.Cleanup(api.Close)
	require.NoError(t, server.PublishRunning(os.Getpid(), "test"))
	running, err := state.ReadRunning()
	require.NoError(t, err)
	management := running.ManagementCredential
	client := testClient(state, api.Client(), management, false)
	identity, err := client.Identity(t.Context())
	require.NoError(t, err)
	assert.Equal(t, state.Record.Owner, identity.Owner)
	build, err := BuildIdentity()
	require.NoError(t, err)
	require.NotNil(t, identity.Build, "the server reports the build it started from")
	assert.Equal(t, build, identity.Build)
	guide, err := registerTestAgent(server, "guide", "guide", state.Record.Directory)
	require.NoError(t, err)
	guideRaw, err := os.ReadFile(guide.CredentialFile)
	require.NoError(t, err)
	assert.Equal(t, state.AgentFile("guide"), guide.CredentialFile)
	actorTokens := map[controlplane.CallerKind]string{controlplane.CallerGuide: string(guideRaw)}
	for _, role := range []string{"skeptic", "builder", "test_writer"} {
		actor, err := registerTestAgent(server, role, role, state.Record.Directory)
		require.NoError(t, err)
		raw, err := os.ReadFile(actor.CredentialFile)
		require.NoError(t, err)
		actorTokens[controlplane.CallerKind(role)] = string(raw)
	}
	for _, removed := range []struct{ method, path string }{
		{http.MethodPost, "/project/agents"},
		{http.MethodDelete, "/project/agents/guide"},
	} {
		response := testRequest(t, api.Client(), removed.method, state.Origin()+removed.path, "", management, false)
		assert.Equal(t, http.StatusNotFound, response.StatusCode)
		require.NoError(t, response.Body.Close())
	}

	link, err := client.BrowserLink(t.Context())
	require.NoError(t, err)
	u, err := url.Parse(link.URL)
	require.NoError(t, err)
	exchange := testClient(state, api.Client(), "", true)
	session, err := exchange.ExchangeBrowserLink(t.Context(), &genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(u.Fragment, "link=")})
	require.NoError(t, err)
	assert.Equal(t, filepath.Base(state.Record.Directory), session.ProjectName)
	assert.NotEqual(t, state.Record.Directory, session.ProjectName)
	_, err = exchange.ExchangeBrowserLink(t.Context(), &genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(u.Fragment, "link=")})
	assert.Error(t, err)
	// The same owner can see a guide draft, but caller attribution records the user's session.
	begun := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/changes/begin", `{"brief":"Keep refunds bounded"}`, string(guideRaw), true)
	require.Equal(t, http.StatusCreated, begun.StatusCode)
	briefBody, err := io.ReadAll(begun.Body)
	require.NoError(t, err)
	brief, err := testchange.OpenedRequest(genhighbay.DecodeBegunChange(briefBody))
	require.NoError(t, err)
	require.NoError(t, begun.Body.Close())
	payload := &genhighbay.ProposeChangePayload{ChangeID: brief.ChangeID, Analysis: &genhighbay.CP1Analysis{Summary: "Bound refunds", Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{}, Examples: []*genhighbay.CP1AnalysisExample{{Scenario: "refund", InputSummary: "refund 10", ExpectedOutcome: "refund 10", VerificationKind: "deterministic"}}, PreservedBehaviors: []string{}}}
	raw, err := genhighbay.EncodeProposeChangePayload(payload)
	require.NoError(t, err)
	response := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/changes/propose", string(raw), string(guideRaw), true)
	require.Equal(t, http.StatusOK, response.StatusCode)
	cardRaw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	card, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(cardRaw))
	require.NoError(t, err)
	assert.Equal(t, controlplane.StatusNeedsConfirmation, card.Status)
	assert.Nil(t, card.ConfirmedBy)
	read := testRequest(t, api.Client(), http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, "", session.Session, true)
	assert.Equal(t, http.StatusOK, read.StatusCode)
	beforeStaleWrites, err := io.ReadAll(read.Body)
	require.NoError(t, err)
	require.NoError(t, read.Body.Close())
	confirm := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		ReviewedPredecessors: card.BasedOn, Answers: map[string]string{}, Examples: card.Examples,
		ReviewedChoices: []*genhighbay.AgreementChoice{}, ReviewedRemovals: []*genhighbay.DroppedChoice{},
	}
	confirmRaw, err := genhighbay.EncodeConfirmIntentPayload(confirm)
	require.NoError(t, err)
	denied := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/changes/confirm", string(confirmRaw), string(guideRaw), true)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode)
	require.NoError(t, denied.Body.Close())
	denied = testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/changes/confirm", string(confirmRaw), management, false)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode)
	require.NoError(t, denied.Body.Close())
	// An earlier page still has a valid session. Refuse its exact agreement
	// before decoding either the old payload or a payload that still fits.
	requests := policyHTTPRequests(card, string(raw), string(confirmRaw))
	for _, attempt := range []struct{ name, build, body string }{
		{"missing build on the previous page", "", string(confirmRaw)},
		{"different build and its old payload", "previous-page", `{"name":"old field"}`},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			r, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
				state.Origin()+"/changes/confirm", strings.NewReader(attempt.body))
			require.NoError(t, err)
			r.Header.Set("Authorization", "Bearer "+session.Session)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", state.Origin())
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			if attempt.build != "" {
				r.Header.Set("Highbay-UI-Build", attempt.build)
			}
			refused, err := api.Client().Do(r)
			require.NoError(t, err)
			assert.Equal(t, http.StatusConflict, refused.StatusCode)
			var refusal goahttp.ErrorResponse
			require.NoError(t, json.NewDecoder(refused.Body).Decode(&refusal))
			require.NoError(t, refused.Body.Close())
			assert.Equal(t, "ui_build_changed", refusal.Name)
			assert.Contains(t, refusal.Message, "Reload this page")
		})
	}
	t.Run("previous page cannot change an architecture repair", func(t *testing.T) {
		// The same generated routes and valid bodies also cover role policy.
		// A current page reaches each operation, where this proposal has no
		// eligible repair. The older page reaches none of the operations.
		teamActivity := func() (launches, posts int) {
			fakes.core.mu.Lock()
			launches = len(fakes.core.runs)
			fakes.core.mu.Unlock()
			fakes.chorus.mu.Lock()
			posts = len(fakes.chorus.posts)
			fakes.chorus.mu.Unlock()
			return launches, posts
		}
		launches, posts := teamActivity()
		staleRoutes := 0
		for _, request := range requests {
			if request.method != http.MethodPost || !strings.Contains(request.operation, "architecture_repair") {
				continue
			}
			staleRoutes++
			t.Run(request.operation, func(t *testing.T) {
				target := state.Origin() + request.path
				before := ownerOperations.Load()
				stale, err := http.NewRequestWithContext(t.Context(), request.method, target,
					strings.NewReader(request.body))
				require.NoError(t, err)
				stale.Header.Set("Authorization", "Bearer "+session.Session)
				stale.Header.Set("Content-Type", "application/json")
				stale.Header.Set("Origin", state.Origin())
				stale.Header.Set("Sec-Fetch-Site", "same-origin")
				stale.Header.Set(controlplane.BrowserBuildHeader, "previous-page")
				response, err := api.Client().Do(stale)
				require.NoError(t, err)
				var refusal goahttp.ErrorResponse
				require.NoError(t, json.NewDecoder(response.Body).Decode(&refusal))
				require.NoError(t, response.Body.Close())
				assert.Equal(t, http.StatusConflict, response.StatusCode)
				assert.Equal(t, "ui_build_changed", refusal.Name)
				assert.Contains(t, refusal.Message, "Reload this page")
				assert.Equal(t, before, ownerOperations.Load(), "the stale write never reaches the operation")

				current := testRequest(t, api.Client(), request.method, target, request.body, session.Session, true)
				assert.Contains(t, []int{http.StatusUnprocessableEntity, http.StatusNotFound}, current.StatusCode)
				require.NoError(t, current.Body.Close())
				assert.Equal(t, before+1, ownerOperations.Load(), "the current page reaches the operation")
			})
		}
		assert.Equal(t, 3, staleRoutes)
		afterLaunches, afterPosts := teamActivity()
		assert.Equal(t, launches, afterLaunches, "no Architect terminal launched")
		assert.Equal(t, posts, afterPosts, "no Architect notice was posted")
	})
	unchanged := testRequest(t, api.Client(), http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, "", session.Session, true)
	require.Equal(t, http.StatusOK, unchanged.StatusCode)
	stillProposedRaw, err := io.ReadAll(unchanged.Body)
	require.NoError(t, err)
	assert.JSONEq(t, string(beforeStaleWrites), string(stillProposedRaw), "stale writes preserve the saved proposal")
	require.NoError(t, unchanged.Body.Close())
	stillProposedDetail, err := genhighbay.DecodeChangeDetail(stillProposedRaw)
	require.NoError(t, err)
	stillProposed := stillProposedDetail.Card
	assert.Equal(t, card.RequestRevision, stillProposed.RequestRevision)
	assert.Nil(t, stillProposed.ConfirmedBy, "the previous page did not agree the proposal")
	accepted := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/changes/confirm", string(confirmRaw), session.Session, true)
	require.Equal(t, http.StatusOK, accepted.StatusCode)
	confirmedRaw, err := io.ReadAll(accepted.Body)
	require.NoError(t, err)
	require.NoError(t, accepted.Body.Close())
	confirmed, err := genhighbay.DecodeChangeCard(confirmedRaw)
	require.NoError(t, err)
	require.NotNil(t, confirmed.ConfirmedBy)
	assert.Equal(t, state.Record.Owner, *confirmed.ConfirmedBy)
	// Native clients cannot accidentally use browser sessions without browser same-origin metadata.
	unmarked := testRequest(t, api.Client(), http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, "", session.Session, false)
	assert.Equal(t, http.StatusUnauthorized, unmarked.StatusCode)
	var serviceError map[string]any
	require.NoError(t, json.NewDecoder(unmarked.Body).Decode(&serviceError))
	assert.NotEmpty(t, serviceError["message"])
	require.NoError(t, unmarked.Body.Close())
	req, err := http.NewRequest(http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+session.Session)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	cross, err := api.Client().Do(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, cross.StatusCode)
	require.NoError(t, cross.Body.Close())
	req, err = http.NewRequest(http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, nil)
	require.NoError(t, err)
	req.Host = "localhost:" + strconv.Itoa(state.Record.Port)
	req.Header.Set("Authorization", "Bearer "+management)
	wrong, err := api.Client().Do(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, wrong.StatusCode)
	require.NoError(t, wrong.Body.Close())
	// A wrong Origin and an unmarked link exchange fail before consuming the one-use value.
	wrongOrigin, err := http.NewRequest(http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, nil)
	require.NoError(t, err)
	wrongOrigin.Header.Set("Authorization", "Bearer "+session.Session)
	wrongOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	wrongOrigin.Header.Set("Origin", "http://127.0.0.1:1")
	refused, err := api.Client().Do(wrongOrigin)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode)
	require.NoError(t, refused.Body.Close())
	unmarkedLink, err := client.BrowserLink(t.Context())
	require.NoError(t, err)
	unmarkedURL, err := url.Parse(unmarkedLink.URL)
	require.NoError(t, err)
	exchangeBody, err := json.Marshal(&genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(unmarkedURL.Fragment, "link=")})
	require.NoError(t, err)
	refused = testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/project/browser-session", string(exchangeBody), "", false)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode)
	require.NoError(t, refused.Body.Close())
	_, err = exchange.ExchangeBrowserLink(t.Context(), &genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(unmarkedURL.Fragment, "link=")})
	require.NoError(t, err)
	// A service can expose an operation over HTTP, MCP, or both. Take the
	// actual routes and tool names from the two generated transports.
	endpoints := genhighbay.NewEndpoints(cp)
	httpServer := genhighbayhttp.New(
		endpoints, goahttp.NewMuxer(), goahttp.RequestDecoder, goahttp.ResponseEncoder,
		nil, nil, nil, nil,
	)
	httpMethods := make(map[string]bool, len(httpServer.Mounts))
	for _, mount := range httpServer.Mounts {
		httpMethods[mount.Method] = true
	}
	adapter := genmcp.NewMCPAdapter(endpoints, nil)
	mcpCatalog, err := adapter.ToolsList(t.Context(), &genmcp.ToolsListPayload{})
	require.NoError(t, err)

	revisionArgs, err := genhighbay.EncodePreviewArchitecturePayload(&genhighbay.PreviewArchitecturePayload{
		ChangeID: confirmed.ChangeID, RequestRevision: confirmed.RequestRevision,
	})
	require.NoError(t, err)
	detailArgs, err := genhighbay.EncodeDesignEvidenceQuery(&genhighbay.DesignEvidenceQuery{
		Target: genhighbay.NewStudioSourceTargetRevision(&genhighbay.StudioSourceRevision{
			ChangeID: confirmed.ChangeID, RequestRevision: confirmed.RequestRevision,
		}),
		Selection: genhighbay.NewDesignEvidenceSelectionCatalog(&genhighbay.DesignEvidenceCatalog{Kind: "flows"}),
	})
	require.NoError(t, err)
	designTools := []struct {
		name string
		args json.RawMessage
	}{
		{"get_studio_snapshot", revisionArgs},
		{"preview_architecture", revisionArgs},
		{"read_design_detail", detailArgs},
	}
	nonTools := []string{
		"get_design_overview", "get_architecture_overview",
		"get_studio_source_index", "get_repository_document", "get_revision_repository_document",
		"list_proposal_import_files", "get_proposal_import_file",
		"list_proposal_command_files", "get_proposal_command_file", "get_proposal_dependency_file",
		"get_design_update_conflict_file", "get_design_update_conflict_text",
	}

	// Catalogs and direct MCP policy use the same table, including management denial.
	for _, tc := range []struct {
		role  controlplane.CallerKind
		token string
	}{
		{controlplane.CallerGuide, string(guideRaw)},
		{controlplane.CallerSkeptic, actorTokens[controlplane.CallerSkeptic]},
		{controlplane.CallerBuilder, actorTokens[controlplane.CallerBuilder]},
		{controlplane.CallerTestWriter, actorTokens[controlplane.CallerTestWriter]},
		{controlplane.CallerUser, session.Session},
		{controlplane.CallerManagement, management},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			canReadDesign := tc.role == controlplane.CallerGuide ||
				tc.role == controlplane.CallerSkeptic || tc.role == controlplane.CallerBuilder
			if tc.role == controlplane.CallerUser {
				// The MCP endpoint serves agents, not pages: it refuses a
				// request that names an origin, as every POST from a page
				// does. The user's session reaches the HTTP API only.
				refused := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, tc.token, true)
				assert.Equal(t, http.StatusForbidden, refused.StatusCode)
				require.NoError(t, refused.Body.Close())
			} else {
				list := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, tc.token, false)
				var body struct {
					Error  any `json:"error"`
					Result *struct {
						ResultType string `json:"resultType"`
						Tools      []struct {
							Name string `json:"name"`
						} `json:"tools"`
					} `json:"result"`
				}
				require.Equal(t, http.StatusOK, list.StatusCode)
				require.NoError(t, json.NewDecoder(list.Body).Decode(&body))
				require.NoError(t, list.Body.Close())
				require.Nil(t, body.Error)
				require.NotNil(t, body.Result)
				assert.Equal(t, "complete", body.Result.ResultType)
				listed := map[string]bool{}
				for _, tool := range body.Result.Tools {
					listed[tool.Name] = true
				}
				expectedTools := map[string]bool{}
				for _, tool := range mcpCatalog.Tools {
					if controlplane.OperationAllowed(tc.role, tool.Name) {
						expectedTools[tool.Name] = true
					}
				}
				assert.Equal(t, expectedTools, listed, "MCP discovery exposes the tools permitted for this role")
				for _, tool := range designTools {
					assert.Equal(t, canReadDesign, listed[tool.name], tool.name)
				}
				for _, name := range nonTools {
					assert.NotContains(t, listed, name)
				}
				resources := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/mcp", `{"jsonrpc":"2.0","id":4,"method":"resources/list","params":{}}`, tc.token, false)
				require.Equal(t, http.StatusOK, resources.StatusCode)
				var catalog struct {
					Error  any `json:"error"`
					Result *struct {
						Resources []struct {
							Name string `json:"name"`
						} `json:"resources"`
					} `json:"result"`
				}
				require.NoError(t, json.NewDecoder(resources.Body).Decode(&catalog))
				require.NoError(t, resources.Body.Close())
				require.Nil(t, catalog.Error)
				require.NotNil(t, catalog.Result)
				names := []string{}
				for _, resource := range catalog.Result.Resources {
					names = append(names, resource.Name)
				}
				expected := []string{}
				for _, name := range []string{"golden_path", "model_diagram_writing"} {
					if controlplane.OperationAllowed(tc.role, name) {
						expected = append(expected, name)
					}
				}
				assert.ElementsMatch(t, expected, names)

				// The writing guide teaches the native binding Highbay evaluates.
				modelGuide := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/mcp",
					`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"highbay://model-diagram-writing"}}`, tc.token, false)
				var reply struct {
					Error  json.RawMessage                     `json:"error"`
					Result *genmcp.ResourcesReadCompleteResult `json:"result"`
				}
				require.NoError(t, json.NewDecoder(modelGuide.Body).Decode(&reply))
				require.NoError(t, modelGuide.Body.Close())
				if controlplane.OperationAllowed(tc.role, "model_diagram_writing") {
					require.Nil(t, reply.Error)
					require.NotNil(t, reply.Result)
					require.Len(t, reply.Result.Contents, 1)
					require.NotNil(t, reply.Result.Contents[0].Text)
					guide := *reply.Result.Contents[0].Text
					assert.True(t, strings.Contains(guide, "Container(service.Definition"), "guide teaches the native service binding")
					assert.True(t, strings.Contains(guide, `Key("catalog")`), "guide shows a stable container key")
					assert.True(t, strings.Contains(guide, `_ "example.com/catalog/diagram/model"`), "guide shows how to register the model")
					assert.False(t, strings.Contains(guide, "goa.design/plugins/v3/model"), "guide omits the standalone validator")
				} else {
					assert.Contains(t, string(reply.Error), "may not call model_diagram_writing")
					assert.Nil(t, reply.Result)
				}
			}
			if tc.role != controlplane.CallerManagement {
				for _, managementCall := range []struct{ method, path, body string }{
					{http.MethodGet, "/project/identity", ""},
					{http.MethodPost, "/project/stop", ""},
					{http.MethodPost, "/project/replace-build", `{"running":"` + strings.Repeat("0", 64) + `","next":"` + strings.Repeat("1", 64) + `"}`},
					{http.MethodPost, "/project/team", ""},
					// A valid body, so the refusal comes from the caller's role.
					{http.MethodPost, "/project/attach-guide", `{"program_id":"` + attachingProgram + `"}`},
					{http.MethodGet, "/project/status", ""},
					{http.MethodPost, "/project/browser-link", ""},
				} {
					denied := testRequest(t, api.Client(), managementCall.method, state.Origin()+managementCall.path, managementCall.body, tc.token, tc.role == controlplane.CallerUser)
					assert.Equal(t, http.StatusForbidden, denied.StatusCode, managementCall.path)
					require.NoError(t, denied.Body.Close())
				}
				assert.Len(t, state.Record.Agents, 4, "management refusals preserve roster")
			}
			covered := make(map[string]bool, len(requests))
			for _, request := range requests {
				covered[goacodegen.Goify(request.operation, true)] = true
			}
			assert.Equal(t, httpMethods, covered, "every HTTP method has a refusal request")
			for _, request := range requests {
				if controlplane.OperationAllowed(tc.role, request.operation) {
					continue
				}
				denied := testRequest(t, api.Client(), request.method, state.Origin()+request.path, request.body, tc.token, tc.role == controlplane.CallerUser)
				failure, err := io.ReadAll(denied.Body)
				require.NoError(t, err)
				require.NoError(t, denied.Body.Close())
				assert.Equal(t, http.StatusForbidden, denied.StatusCode, request.operation+": "+string(failure))
				refusal := "may not call " + request.operation
				if request.operation == "attach_role_terminal" {
					// This request is not a WebSocket upgrade, which the
					// terminal's route refuses for every caller before the
					// role policy is asked.
					refusal = "a role's terminal opens only from this project's Highbay page"
				}
				assert.Contains(t, string(failure), refusal)
				assert.NotContains(t, string(failure), "refused-value", "a refusal never echoes a handed-over value")
			}
			guidance := testRequest(t, api.Client(), http.MethodGet, state.Origin()+"/golden-path", "", tc.token, tc.role == controlplane.CallerUser)
			if tc.role == controlplane.CallerManagement {
				assert.Equal(t, http.StatusForbidden, guidance.StatusCode)
			} else {
				assert.Equal(t, http.StatusOK, guidance.StatusCode)
			}
			require.NoError(t, guidance.Body.Close())
			read := testRequest(t, api.Client(), http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, "", tc.token, tc.role == controlplane.CallerUser)
			if tc.role == controlplane.CallerManagement || tc.role == controlplane.CallerTestWriter {
				assert.Equal(t, http.StatusForbidden, read.StatusCode)
			} else {
				assert.Equal(t, http.StatusOK, read.StatusCode)
			}
			require.NoError(t, read.Body.Close())
			if tc.role == controlplane.CallerGuide || tc.role == controlplane.CallerBuilder {
				raw := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_change","arguments":{"change_id":%q}}}`, brief.ChangeID)
				called := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/mcp", raw, tc.token, false)
				require.Equal(t, http.StatusOK, called.StatusCode)
				var envelope struct {
					Error  any `json:"error"`
					Result *struct {
						StructuredContent json.RawMessage `json:"structuredContent"`
						IsError           *bool           `json:"isError"`
					} `json:"result"`
				}
				require.NoError(t, json.NewDecoder(called.Body).Decode(&envelope))
				require.NoError(t, called.Body.Close())
				require.Nil(t, envelope.Error)
				require.NotNil(t, envelope.Result)
				assert.False(t, envelope.Result.IsError != nil && *envelope.Result.IsError)
				savedDetail, err := genhighbay.DecodeChangeDetail(envelope.Result.StructuredContent)
				require.NoError(t, err)
				saved := savedDetail.Card
				assert.Equal(t, confirmed.ChangeID, saved.ChangeID)
				assert.Equal(t, confirmed.RequestRevision, saved.RequestRevision)
			}
			if tc.role != controlplane.CallerUser {
				call := func(name string, args json.RawMessage) map[string]any {
					t.Helper()
					raw := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
					reply := testRequest(t, api.Client(), http.MethodPost, state.Origin()+"/mcp", raw, tc.token, false)
					var envelope map[string]any
					require.NoError(t, json.NewDecoder(reply.Body).Decode(&envelope))
					require.NoError(t, reply.Body.Close())
					return envelope
				}
				denied := func(name string, args json.RawMessage) {
					t.Helper()
					envelope := call(name, args)
					assert.Nil(t, envelope["error"])
					result, ok := envelope["result"].(map[string]any)
					require.True(t, ok)
					assert.Equal(t, true, result["isError"])
					assert.Contains(t, fmt.Sprint(result["content"]), "may not call "+name)
					assert.Empty(t, result["structuredContent"])
				}
				denied("confirm_intent", confirmRaw)
				if !canReadDesign {
					for _, tool := range designTools {
						denied(tool.name, tool.args)
					}
				}
				for _, name := range nonTools {
					envelope := call(name, json.RawMessage(`{}`))
					assert.Contains(t, fmt.Sprint(envelope["error"]), "unknown tool: "+name)
					assert.Nil(t, envelope["result"])
				}
			}
		})
	}
	// The page can read an attached Guide even when the user has saved no launch choice.
	attached, err := client.AttachGuide(t.Context(), &genproject.AttachGuidePayload{ProgramID: attachingProgram, Client: new("claude")})
	require.NoError(t, err)
	teamTransport := genhighbayclient.NewClient(
		"http", state.Address(), headerDoer{client: api.Client(), token: session.Session, browser: true},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil,
	)
	teamReader := &genhighbay.Client{GetTeamEndpoint: teamTransport.GetTeam()}
	team, err := teamReader.GetTeam(t.Context())
	require.NoError(t, err)
	var attachedRole *genhighbay.TeamRoleState
	for _, role := range team.Roles {
		if role.Handle == attached.Handle {
			attachedRole = role
			break
		}
	}
	require.NotNil(t, attachedRole)
	assert.Equal(t, new("claude"), attachedRole.AttachedClient)
	assert.Nil(t, attachedRole.Choice)

	// Restart discards user sessions while keeping the agent file and role.
	fresh, err := NewServer(state, func() {}, fixtureTeamDependencies(state))
	require.NoError(t, err)
	oldSession := httptest.NewRequest(http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, nil)
	oldSession.Header.Set("Authorization", "Bearer "+session.Session)
	oldSession.Header.Set("Sec-Fetch-Site", "same-origin")
	recorder := httptest.NewRecorder()
	fresh.Handler(controlplane.NewHTTPHandler(cp, fresh.Authenticate)).ServeHTTP(recorder, oldSession)
	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
	var failure map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &failure))
	assert.NotEmpty(t, failure["name"])
	assert.NotEmpty(t, failure["message"])

	request := httptest.NewRequest(http.MethodGet, state.Origin()+"/changes/"+brief.ChangeID, nil)
	request.Header.Set("Authorization", "Bearer "+session.Session)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	_, err = fresh.Authenticate(request)
	assert.Error(t, err)
	request.Header.Set("Authorization", "Bearer "+string(guideRaw))
	principal, err := fresh.Authenticate(request)
	require.NoError(t, err)
	assert.Equal(t, state.Record.Owner, principal.ID)
	assert.Equal(t, "guide", principal.CallerID)
	require.NoError(t, os.Remove(state.AgentFile("guide")))
	_, err = fresh.Authenticate(request)
	assert.Error(t, err)
}

// TestBrowserLinkExpiryAndDiscovery proves path aliases and nearest parent project records select one identity.
func TestBrowserLinkExpiryAndDiscovery(t *testing.T) {
	state := testState(t)
	server, err := NewServer(state, func() {}, fixtureTeamDependencies(state))
	require.NoError(t, err)
	management := controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: state.Record.Owner, CallerID: "management", Kind: controlplane.CallerManagement})
	now := time.Now()
	server.now = func() time.Time { return now }
	link, err := server.BrowserLink(management)
	require.NoError(t, err)
	now = now.Add(2 * time.Minute)
	u, err := url.Parse(link.URL)
	require.NoError(t, err)
	_, err = server.ExchangeBrowserLink(t.Context(), &genproject.ExchangeBrowserLinkPayload{Link: strings.TrimPrefix(u.Fragment, "link=")})
	assert.Error(t, err)
	child := filepath.Join(state.Record.Directory, "platform", "sub")
	require.NoError(t, os.MkdirAll(child, 0o700))
	found, err := Discover(filepath.Dir(state.Dir), child)
	require.NoError(t, err)
	assert.Equal(t, state.Record.ID, found.Record.ID)
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(state.Record.Directory, alias))
	found, err = Discover(filepath.Dir(state.Dir), alias)
	require.NoError(t, err)
	assert.Equal(t, state.Record.ID, found.Record.ID)
	newer, err := Discover(filepath.Dir(state.Dir), filepath.Join(state.Record.Directory, "platform"))
	require.NoError(t, err)
	assert.Equal(t, state.Record.ID, newer.Record.ID)
}

func testState(t *testing.T) *State {
	t.Helper()
	state, err := Discover(physicalTempDir(t), t.TempDir())
	require.NoError(t, err)
	lock, err := state.StartLock(context.Background())
	require.NoError(t, err)
	created, err := state.Initialize("uid:test")
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, lock.Close())
	return state
}
func testClient(state *State, client *http.Client, token string, browser bool) *genproject.Client {
	transport := genprojectclient.NewClient("http", state.Address(), headerDoer{client: client, token: token, browser: browser}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	return genproject.NewClient(transport.Identity(), transport.EnsureTeam(), transport.AttachGuide(), transport.Status(),
		transport.Stop(), transport.ReplaceBuild(), transport.BrowserLink(),
		transport.ExchangeBrowserLink(), transport.GetBrowserSession(), transport.GetUpdateStatus(), transport.ApplyUpdate())
}
func testRequest(t *testing.T, client *http.Client, method, target, body, token string, browser bool) *http.Response {
	t.Helper()
	if strings.HasSuffix(target, "/mcp") {
		var envelope map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(body), &envelope))
		var params map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(envelope["params"], &params))
		params["_meta"] = json.RawMessage(`{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`)
		raw, err := json.Marshal(params)
		require.NoError(t, err)
		envelope["params"] = raw
		raw, err = json.Marshal(envelope)
		require.NoError(t, err)
		body = string(raw)
	}
	r, err := http.NewRequest(method, target, strings.NewReader(body))
	require.NoError(t, err)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	if strings.HasSuffix(target, "/mcp") {
		r.Header.Set("MCP-Protocol-Version", "2026-07-28")
		var call struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
				URI  string `json:"uri"`
			} `json:"params"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &call))
		r.Header.Set("Mcp-Method", call.Method)
		if name := cmp.Or(call.Params.Name, call.Params.URI); name != "" {
			r.Header.Set("Mcp-Name", name)
		}
	}
	response, err := (headerDoer{client: client, token: token, browser: browser}).Do(r)
	require.NoError(t, err)
	return response
}

// policyHTTPRequest supplies a schema-valid request so refusal proves the policy boundary ran.
type policyHTTPRequest struct{ operation, method, path, body string }

// policyHTTPRequests covers every generated control-plane route without executing forbidden work.
func policyHTTPRequests(card *genhighbay.ChangeCard, propose, confirm string) []policyHTTPRequest {
	commit := strings.Repeat("a", 40)
	revision := card.RequestRevision
	target := "/build/target/" + strings.Repeat("a", 32)
	mergeRun := strings.Repeat("b", 32)
	mergeReview := strings.Repeat("c", 64)
	mergeFiles := "/verifications/" + mergeRun + "/merge-reviews/" + mergeReview
	copyUpdate := strings.Repeat("d", 32)
	revise := fmt.Sprintf(`{"change_id":"change","request_revision":%q,"prompt":"Keep refunds bounded","revision_note":"Revise the change.","analysis":{"summary":"Bound refunds","question_edits":[],"examples":[{"prior_id":"check_01","scenario":"refund","input_summary":"refund 10","expected_outcome":"refund 10","verification_kind":"deterministic"}],"removed_example_ids":[],"preserved_behaviors":[]}}`, revision)
	return []policyHTTPRequest{
		{"drop_build", http.MethodPost, "/changes/change/build/drop", `{"started_at":"2026-01-02T03:04:05Z"}`},
		{"update_draft", http.MethodPost, "/workspace/draft/update", ""},
		{"get_team", http.MethodGet, "/team", ""},
		{"get_team_conversation", http.MethodGet, "/team/conversation", ""},
		{"send_team_message", http.MethodPost, "/team/messages", `{"to":"team","text":"hello"}`},
		{"dismiss_person_question", http.MethodPost, "/team/questions/q1/dismiss", ""},
		{"ask_person", http.MethodPost, "/team/questions", `{"question":"Which amount is allowed?","context":""}`},
		{"withdraw_question", http.MethodPost, "/team/questions/q1/withdraw", `{"reason":"Answered in channel."}`},
		{"restart_team_role", http.MethodPost, "/team/roles/guide/restart", `{"managed_terminal_ids":[]}`},
		{"start_team_role", http.MethodPost, "/team/roles/guide/start", "{}"},
		{"set_parallel_builder_limit", http.MethodPut, "/team/parallel-builders", `{"limit":2}`},
		{"set_team_agent_choice", http.MethodPut, "/team/roles/guide/choice", `{"choice":{"client":"codex","program":"/bin/codex"},"unattended":false}`},
		{"create_terminal_ticket", http.MethodPost, "/team/roles/guide/terminal-ticket?agent_handle=guide-fixture", ""},
		{"attach_role_terminal", http.MethodGet, "/team/roles/guide/terminal?ticket=0123456789abcdef", ""},
		{"start_team_agents", http.MethodPost, "/team/agents", `{}`},
		{"list_team_agent_options", http.MethodGet, "/team/agent-options", ""},
		{"list_team_installed_agents", http.MethodGet, "/team/installed-agents", ""},
		{"dismiss_team_notice", http.MethodPost, "/team/notices/dismiss", `{"notice":"single_agent_family"}`},
		{"report_progress", http.MethodPost, "/team/progress", `{"stage":"building","headline":"Implementing handlers","steps":[{"title":"Write service handlers","status":"in_progress"}]}`},
		{"open_views", http.MethodPost, "/views/open", ""},
		{"merge_change", http.MethodPost, "/changes/change/merge", fmt.Sprintf(`{"run_id":%q,"review_id":%q}`, mergeRun, mergeReview)},
		{"approve_and_merge", http.MethodPost, "/changes/change/approve-and-merge", fmt.Sprintf(`{"run_id":%q,"review_id":%q}`, mergeRun, mergeReview)},
		{"add_to_build", http.MethodPost, "/build/target", fmt.Sprintf(`{"agreements":[{"change_id":"change","request_revision":%q}],"base":{"kind":"no_open_build"}}`, revision)},
		{"defer_proposal", http.MethodPost, "/changes/change/defer", fmt.Sprintf(`{"request_revision":%q}`, revision)},
		{"pause_build", http.MethodPost, target + "/pause", ""},
		{"resume_build", http.MethodPost, target + "/resume", ""},
		{"finish_build_setup", http.MethodPost, target + "/finish-setup", ""},
		{"start_build_workers", http.MethodPost, target + "/start-workers", ""},
		{"check_build_working_copy", http.MethodPost, target + "/working-copy-reviews/" + strings.Repeat("c", 32) + "/check", ""},
		{"list_build_ignored_collision_paths", http.MethodGet, target + "/working-copy-reviews/" + strings.Repeat("c", 32) + "/ignored-paths", ""},
		{"list_build_working_copy_files", http.MethodGet, target + "/services/shop/working-copy/files", ""},
		{"get_build_working_copy_file", http.MethodGet, target + "/services/shop/working-copy/file?revision=" + strings.Repeat("d", 64) + "&file=ZmlsZS5nbw", ""},
		{"list_service_commit_files", http.MethodGet, target + "/services/shop/commit/files", ""},
		{"get_service_commit_file", http.MethodGet, target + "/services/shop/commit/file?commit=" + strings.Repeat("e", 40) + "&file=ZmlsZS5nbw", ""},
		{"set_aside_change", http.MethodPost, "/build/set-aside", fmt.Sprintf(`{"agreement":{"change_id":"change","request_revision":%q},"from":{"kind":"waiting"}}`, revision)},
		{"restore_set_aside_change", http.MethodPost, "/build/set-aside/restore", fmt.Sprintf(`{"change_id":"change","request_revision":%q}`, revision)},
		{"verify_build_target", http.MethodPost, target + "/verify", ""},
		{"propose_service_startup", http.MethodPost, target + "/service-startup/propose",
			`{"setup":{"services":{"shop":{"args":[],"env":{},"listeners":["http"],"readiness":{"listener":"http","check":{"kind":"tcp","value":{}}},"sources":[{"file":"Makefile","section":"serve"}]}},"dependencies":{}}}`},
		{"approve_service_startup", http.MethodPost, target + "/service-startup/approve", `{"version":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`},
		{"list_target_verifications", http.MethodGet, target + "/verifications", ""},
		{"run_checks_again", http.MethodPost, target + "/check-again", ""},
		{"prepare_tests_again", http.MethodPost, target + "/tests/prepare-again", `{"attempt":0}`},
		{"golden_path", "GET", "/golden-path", ""},
		{"model_diagram_writing", "GET", "/model-diagram-writing", ""},
		{"propose_change", "POST", "/changes/propose", propose},
		{"submit_brief", http.MethodPost, "/changes/briefs", `{"submission_key":"056b336d-1e0f-41ad-bb39-093d3cbe960d","brief":"Keep refunds bounded","attachments":[]}`},
		{"recover_brief_submission", http.MethodGet, "/changes/brief-submissions/056b336d-1e0f-41ad-bb39-093d3cbe960d", ""},
		{"read_submitted_brief", http.MethodGet, "/changes/briefs/" + card.ChangeID, ""},
		{"submit_brief_correction", http.MethodPost, "/changes/briefs/" + card.ChangeID + "/corrections",
			`{"outcomes_revision":1,"subject":{"target":{"type":"scope","value":{}}},"text":"Clarify the refund amount.","idempotency_key":"scope-correction"}`},
		{"withdraw_brief_correction", http.MethodDelete, "/changes/briefs/" + card.ChangeID + "/corrections/correction?outcomes_revision=1", ""},
		{"send_brief_to_architect", http.MethodPost, "/changes/briefs/" + card.ChangeID + "/send", ""},
		{"begin_change", http.MethodPost, "/changes/begin", `{"brief":"Keep refunds bounded"}`},
		{"begin_migration_change", http.MethodPost, "/changes/migration", fmt.Sprintf(`{"change_id":"change-migration","starting_commit":%q,"brief":"Preserve existing refunds"}`, commit)},
		{"skip_legacy_cleanup", http.MethodPost, "/workspace/adoption/migrations/change/skip-cleanup", ""},
		{"start_legacy_cleanup", http.MethodPost, "/workspace/adoption/migrations/change/cleanup", ""},
		{"approve_legacy_cleanup", http.MethodPost, "/workspace/adoption/cleanups/0123456789abcdef0123456789abcdef/approve", fmt.Sprintf(`{"candidate_commit":%q,"check_op_id":"0123456789abcdef0123456789abcdef"}`, commit)},
		{"discard_legacy_cleanup", http.MethodPost, "/workspace/adoption/cleanups/0123456789abcdef0123456789abcdef/discard", ""},
		{"get_legacy_cleanup_diff", http.MethodGet, "/workspace/adoption/cleanups/0123456789abcdef0123456789abcdef/diff", ""},
		{"get_legacy_cleanup_assignment", http.MethodGet, "/workspace/adoption/cleanup-assignment", ""},
		{"check_legacy_cleanup", http.MethodPost, "/workspace/adoption/cleanup-assignment/check", ""},
		{"get_brief", http.MethodPost, "/changes/briefs/" + card.ChangeID + "/open", ""},
		{"record_brief_outcomes", http.MethodPut, "/changes/briefs/" + card.ChangeID + "/outcomes", `{"previous_revision":0,"direction":{"system_scope":"Track refunds","outcomes":["Reconcile completed refunds"]}}`},
		{"record_brief_source_reads", http.MethodPost, "/changes/briefs/" + card.ChangeID + "/source-reads",
			`{"source_reads":[{"label":"Refund policy","locator":"/evidence/refunds.md","observed":"Refunds require approval."}]}`},
		{"address_brief_correction", http.MethodPut, "/changes/briefs/" + card.ChangeID + "/correction-response",
			`{"previous_revision":1,"response":{"type":"reword","value":{"wording":"Reconcile the refund with its receipt."}}}`},
		{"revise_change", "POST", "/changes/revise", revise},
		{"confirm_intent", "POST", "/changes/confirm", confirm},
		{"get_change", "GET", "/changes/change", ""},
		{"preview_architecture", "POST", "/changes/preview", fmt.Sprintf(`{"change_id":"change","request_revision":%q}`, revision)},
		{"draft_override", "POST", "/sandbox/draft", `{"prompt_id":"refunds.system","new_content":"bounded"}`},
		{"start_live_target", "POST", "/live-target", fmt.Sprintf(`{"change_id":%q,"candidate_commit":%q}`, card.ChangeID, commit)},
		{"stop_live_target", "DELETE", "/live-target?candidate_commit=" + commit, ""},
		{"start_result", "POST", "/live-target/result", `{"run_id":"run","discard_prompts":[]}`},
		{"stop_result", "POST", "/live-target/result/stop", fmt.Sprintf(`{"app_id":%q,"discard_prompts":[]}`, strings.Repeat("a", 64))},
		{"get_live_target", "GET", "/live-target", ""},
		{"get_model_connection", "GET", "/cp1/model", ""},
		{"verify_change", "POST", "/changes/change/verifications", fmt.Sprintf(`{"request_revision":%q,"candidate_commit":%q}`, revision, commit)},
		{"get_verification", "GET", "/verifications/run", ""},
		{"review_verification", "GET", "/verifications/run/review", ""},
		{"prepare_merge_review", http.MethodPost, "/verifications/" + mergeRun + "/merge-review", ""},
		{"list_merge_review_files", http.MethodGet, mergeFiles + "/files?offset=1", ""},
		{"get_merge_review_file", http.MethodGet, mergeFiles + "/file?file=Z28ubW9k", ""},
		{"list_verifications", "GET", "/changes/change/verifications", ""},
		{"approve_merge", "POST", "/changes/approve", fmt.Sprintf(`{"change_id":"change","request_revision":%q,"candidate_commit":%q,"report_digest":%q,"target_id":%q,"run_id":%q}`, revision, commit, strings.Repeat("b", 64), strings.Repeat("a", 32), strings.Repeat("b", 32))},
		{"diff", "POST", "/diff", `{"old":{"files":{"go.mod":"module example.com/shop","go.sum":"","design/design.go":"package design"}},"new":{"files":{"go.mod":"module example.com/shop","go.sum":"","design/design.go":"package design"}}}`},
		{"configure_model", "POST", "/cp1/model", `{"gateway_addr":"127.0.0.1:1234"}`},
		{"hand_over_model_settings", "POST", "/cp1/model/settings", `{"anthropic":{"ANTHROPIC_API_KEY":"refused-value"}}`},
		{"init_project", "POST", "/workspace/init", `{"module_path":"example.com/shop"}`},
		{"generate_code", "POST", "/workspace/generate", `{}`},
		{"check_project", "POST", "/workspace/check", ""},
		{"update_dependencies", "POST", "/workspace/dependencies", ""},
		{"read_check_output", "POST", "/workspace/check/output", `{"op_id":"op"}`},
		{"list_traces", "GET", "/traces", ""},
		{"refresh_story", "POST", "/workspace/story/refresh", ""},
		{"get_story_refresh", "GET", "/workspace/story/refresh?op_id=op", ""},
		{"list_changes", "GET", "/changes", ""},
		{"get_workspace", http.MethodGet, "/workspace/overview", ""},
		{"get_working_copy_update", http.MethodGet, genhighbayhttp.GetWorkingCopyUpdateHighbayPath(copyUpdate), ""},
		{"get_working_copy_update_file", http.MethodGet,
			genhighbayhttp.GetWorkingCopyUpdateFileHighbayPath(copyUpdate, "Z28ubW9k"), ""},
		{"resolve_working_copy_update", http.MethodPost, genhighbayhttp.ResolveWorkingCopyUpdateHighbayPath(copyUpdate),
			fmt.Sprintf(`{"resolution":"release","review_version":%q}`, strings.Repeat("a", 64))},
		{"restore_missing_working_copy", http.MethodPost, genhighbayhttp.RestoreMissingWorkingCopyHighbayPath(copyUpdate),
			fmt.Sprintf(`{"review_version":%q}`, strings.Repeat("a", 64))},
		{"run_baseline_check", http.MethodPost, "/workspace/adoption/baseline", fmt.Sprintf(`{"commit":%q}`, commit)},
		{"rerun_baseline_check", http.MethodPost, "/workspace/adoption/baseline/rerun", `{"op_id":"0123456789abcdef0123456789abcdef"}`},
		{"retry_check_cleanup", http.MethodPost,
			genhighbayhttp.RetryCheckCleanupHighbayPath("0123456789abcdef0123456789abcdef"), ""},
		{"confirm_check_stopped", http.MethodPost, "/workspace/adoption/checks/0123456789abcdef0123456789abcdef/confirm-stopped", ""},
		{"stop_repository_check", http.MethodPost, "/workspace/adoption/checks/0123456789abcdef0123456789abcdef/stop", ""},
		{"retry_repository_check", http.MethodPost, "/workspace/adoption/checks/0123456789abcdef0123456789abcdef/retry", ""},
		{"get_baseline_test_failures", http.MethodGet, "/workspace/adoption/baseline/" + strings.Repeat("a", 32) + "/failures", ""},
		{"get_baseline_test_source", http.MethodGet, "/workspace/adoption/baseline/" + strings.Repeat("a", 32) + "/test-source?package=example.com%2Fshop&test=TestTotal", ""},
		{"list_repository_finding_files", http.MethodGet, "/workspace/adoption/repository-findings/files?selection=" + strings.Repeat("a", 64), ""},
		{"get_repository_finding_file", http.MethodGet, "/workspace/adoption/repository-findings/file?selection=" + strings.Repeat("a", 64) + "&path=go.mod", ""},
		{"list_service_import_files", http.MethodGet, "/workspace/adoption/service-imports/files?op_id=" + strings.Repeat("a", 32) + "&commit=" + commit, ""},
		{"get_service_import_file", http.MethodGet, "/workspace/adoption/service-imports/file?op_id=" + strings.Repeat("a", 32) + "&commit=" + commit + "&path=go.mod", ""},
		{"start_repository_brief", http.MethodPost, "/workspace/adoption/briefs", fmt.Sprintf(`{"progress":"start","commit":%q,"submission_key":"f9b87caf-a561-4d87-ae8b-881ecd819368","brief":"Add a history page","attachments":[]}`, commit)},
		{"start_saved_repository_brief", http.MethodPost, "/workspace/adoption/briefs/change-1/start", fmt.Sprintf(`{"progress":"start","commit":%q,"service":{"type":"new_service","value":{}}}`, commit)},
		{"continue_repository_design", http.MethodPost, "/workspace/adoption/changes/change-1/continue", fmt.Sprintf(`{"commit":%q}`, commit)},
		{"start_repository_migration", http.MethodPost, "/workspace/adoption/migrations", fmt.Sprintf(`{"submission_key":"056b336d-1e0f-41ad-bb39-093d3cbe960d","commit":%q,"branch":"main"}`, commit)},
		{"start_architecture_repair", http.MethodPost, genhighbayclient.StartArchitectureRepairHighbayPath(card.ChangeID), fmt.Sprintf(`{"repair_change_id":"repair-1","request_revision":%q,"expected_commit":%q}`, card.RequestRevision, commit)},
		{"abandon_architecture_repair", http.MethodPost, genhighbayclient.AbandonArchitectureRepairHighbayPath(card.ChangeID), fmt.Sprintf(`{"request_revision":%q,"repair_change_id":"repair-1"}`, card.RequestRevision)},
		{"continue_after_architecture_repair", http.MethodPost, genhighbayclient.ContinueAfterArchitectureRepairHighbayPath(card.ChangeID), fmt.Sprintf(`{"request_revision":%q,"repair_change_id":"repair-1","branch":"main","commit":%q,"continuation_version":"saved-action"}`, card.RequestRevision, commit)},
		{"stop_repository_migration", http.MethodDelete, "/workspace/adoption/migrations/change-1", ""},
		{"resume_repository_migration", http.MethodPost, "/workspace/adoption/migrations/change-1/resume", ""},
		{"start_test_repair", http.MethodPost, "/workspace/adoption/repairs", fmt.Sprintf(`{"commit":%q}`, commit)},
		{"approve_test_repair", http.MethodPost, "/workspace/adoption/repairs/" + strings.Repeat("a", 32) + "/approve", fmt.Sprintf(`{"candidate_commit":%q,"check_op_id":"0123456789abcdef0123456789abcdef"}`, commit)},
		{"discard_test_repair", http.MethodPost, "/workspace/adoption/repairs/" + strings.Repeat("a", 32) + "/discard", ""},
		{"reopen_discarded_repair", http.MethodPost, "/workspace/discarded-repairs/" + strings.Repeat("a", 32) + "/reopen", `{"retention_id":"0123456789abcdef0123456789abcdef"}`},
		{"trash_discarded_repair", http.MethodPost, "/workspace/discarded-repairs/" + strings.Repeat("a", 32) + "/trash", `{"retention_id":"0123456789abcdef0123456789abcdef"}`},
		{"remove_discarded_repair_from_list", http.MethodPost, "/workspace/discarded-repairs/" + strings.Repeat("a", 32) + "/remove-from-list", `{"retention_id":"0123456789abcdef0123456789abcdef"}`},
		{"recover_repository_diff", http.MethodPost, "/workspace/adoption/review-diff/recover",
			fmt.Sprintf(`{"review":{"type":"repair","value":"0123456789abcdef0123456789abcdef"},"candidate_commit":%q,"check_op_id":"0123456789abcdef0123456789abcdef"}`, commit)},
		{"get_test_repair_diff", http.MethodGet, "/workspace/adoption/repairs/" + strings.Repeat("a", 32) + "/diff", ""},
		{"get_test_repair_file", http.MethodGet, "/workspace/adoption/repairs/" + strings.Repeat("a", 32) + "/file?candidate_commit=" + commit + "&path=go.mod", ""},
		{"get_test_repair_file_source", http.MethodGet, "/workspace/adoption/repairs/" + strings.Repeat("a", 32) + "/file-source?candidate_commit=" + commit + "&path=go.mod", ""},
		{"get_legacy_cleanup_file_source", http.MethodGet, "/workspace/adoption/cleanups/" + strings.Repeat("a", 32) + "/file-source?candidate_commit=" + commit + "&path=go.mod", ""},
		{"get_test_repair_assignment", http.MethodGet, "/workspace/adoption/repair-assignment", ""},
		{"check_test_repair", http.MethodPost, "/workspace/adoption/repair-assignment/check", ""},
		{"wait_for_changes", "GET", "/change-updates?since=version", ""},
		{"get_build", "GET", "/changes/change/build", ""},
		{"get_test_findings", "GET", "/changes/change/build/findings", ""},
		{"get_builder_assignment", "GET", "/assignments/builder", ""},
		{"get_test_writer_assignment", "GET", "/assignments/test-writer", ""},
		{"get_skeptic_assignment", "GET", "/assignments/skeptic", ""},
		{"report_tests_finished", "POST", "/assignments/test-writer/change/finished", fmt.Sprintf(`{"request_revision":%q,"coverage_statements":[]}`, revision)},
		{"decline_revision", "POST", "/changes/decline", fmt.Sprintf(`{"change_id":"change","request_revision":%q}`, revision)},
		{"get_studio_snapshot", "GET", "/studio/snapshot", ""},
		{"retry_design_review", http.MethodPost,
			genhighbayhttp.RetryDesignReviewHighbayPath(card.ChangeID, "review_aaaaaaaaaaaaaaaaaaaaaaaaaa"),
			fmt.Sprintf(`{"request_revision":%q}`, revision)},
		{"get_repository_document", "GET", "/studio/repository-document?commit=" + commit + "&path=README.md", ""},
		{"get_revision_repository_document", "GET", "/changes/change/studio/repository-document?request_revision=" + revision + "&expected_commit=" + commit + "&path=README.md", ""},
		{"list_proposal_import_files", "GET", "/changes/change/studio/proposal-imports/files?request_revision=" + revision + "&expected_commit=" + commit, ""},
		{"get_proposal_import_file", "GET", "/changes/change/studio/proposal-imports/file?request_revision=" + revision + "&expected_commit=" + commit + "&path=services/shop/worker.go", ""},
		{"list_proposal_command_files", http.MethodGet, "/changes/change/revisions/" + revision + "/command-files?service_key=shop", ""},
		{"get_proposal_command_file", http.MethodGet, "/changes/change/revisions/" + revision + "/command-file?service_key=shop&path=cmd/shop/run.go", ""},
		{"get_proposal_dependency_file", http.MethodGet, "/changes/change/revisions/" + revision + "/dependency-file?file=go.mod", ""},
		{"get_studio_source_index", "POST", "/studio/source-index", fmt.Sprintf(`{"target":{"type":"head_commit","value":%q}}`, commit)},
		{"export_agreed_design_view", "POST", "/studio/diagram/export", fmt.Sprintf(`{"change_id":"change","request_revision":%q,"view_key":"containers","presentation":"spatial"}`, revision)},
		{"answer_decisions", "POST", "/changes/change/decisions/answers", fmt.Sprintf(`{"request_revision":%q,"answers":[{"decision_key":"dec","answer":{"type":"selected_option","value":"opt"}}]}`, revision)},
		{"change_design_answer", "POST", "/changes/change/design-updates/update-1/answer", fmt.Sprintf(`{"request_revision":%q,"previous_answer":{"seen_revision":%q,"choice":{"type":"selected_option","value":"old"}},"answer":{"decision_key":"dec","answer":{"type":"selected_option","value":"opt"}}}`, revision, revision)},
		{"submit_design_update", "POST", "/changes/change/design-updates", fmt.Sprintf(`{"base":{"from":{"kind":"revision","request_revision":%q}},"path":"docs/design/shop.md","markdown":"refused-value","idempotency_key":"edit"}`, revision)},
		{"submit_design_change_request", "POST", "/changes/change/design-change-requests", fmt.Sprintf(`{"request_revision":%q,"subject":{"target":{"kind":"scope"}},"text":"Revise this proposal.","idempotency_key":"request"}`, revision)},
		{"request_proposal_refresh", "POST", "/changes/change/proposal-refreshes", fmt.Sprintf(`{"request_revision":%q,"source":{"project_commit":%q,"earlier_revisions":[]},"instructions":"","idempotency_key":"refresh"}`, revision, strings.Repeat("a", 40))},
		{"open_design_document", "POST", "/changes/change/design-document/open", fmt.Sprintf(`{"request_revision":%q,"path":"docs/design/shop.md"}`, revision)},
		{"cancel_design_update", "POST", "/changes/change/design-updates/update-1/cancel", ""},
		{"get_design_update_conflict_file", http.MethodGet, "/changes/change/design-updates/update-1/conflict-file?request_revision=" + revision + "&path=go.mod", ""},
		{"get_design_update_conflict_text", http.MethodGet, "/changes/change/design-updates/update-1/conflict-text?request_revision=" + revision + "&path=go.mod&version=current", ""},
		{"resolve_design_update", "POST", "/changes/change/design-updates/update-1/resolve", fmt.Sprintf(`{"resolution":"proceed","request_revision":%q}`, revision)},
		{"undo_design_update", "POST", "/changes/change/design-updates/update-1/undo", `{"idempotency_key":"undo"}`},
		{"restore_design_revision", "POST", "/changes/change/design-updates/restore", fmt.Sprintf(`{"base_revision":%q,"target_revision":"prior","idempotency_key":"restore"}`, revision)},
		{"take_design_update", "POST", "/changes/change/design-updates/take", ""},
		{"refresh_design_update", "POST", "/changes/change/design-updates/update-1/refresh", fmt.Sprintf(`{"request_revision":%q}`, revision)},
		{"refresh_drawing_review", "POST", "/changes/change/drawing-review/refresh", ""},
		{"report_design_update_attention", "POST", "/changes/change/design-updates/update-1/attention", fmt.Sprintf(`{"request_revision":%q,"attention":{"kind":"cannot_apply","reason":"refused-value"}}`, revision)},
		{"submit_design_review", "POST", "/changes/change/design-review", fmt.Sprintf(`{"reviewed_revision":%q,"review_id":"review_aaaaaaaaaaaaaaaaaaaaaaaaaa","findings":[],"rechecks":[]}`, revision)},
		{"record_dissent_response", "POST", "/changes/change/design-review/finding_1/response", fmt.Sprintf(`{"request_revision":%q,"reason":"The design meets the brief."}`, revision)},
		{"save_diagram_layout", "POST", "/studio/layout", `{"change_id":"change","view_key":"containers","view_layout_json":"{}"}`},
		{"save_current_design_layout", "POST", "/studio/layout/current", fmt.Sprintf(`{"head_commit":%q,"layout_digest":%q,"view_key":"containers","view_layout_json":"{}"}`, commit, strings.Repeat("d", 64))},
	}
}
