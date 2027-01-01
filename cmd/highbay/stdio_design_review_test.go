// This test drives the real project MCP handler through the stdio relay.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	mcpruntime "goa.design/goa-ai/runtime/mcp"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testchange"
)

// TestStdioDesignReviewKeepsConnection verifies legacy and modern response
// envelopes, the existing tool name, exact saved reads, and subsequent ping.
func TestStdioDesignReviewKeepsConnection(t *testing.T) {
	dir := t.TempDir()
	cp, err := newControlPlaneFixture(controlplane.Options{
		CardsDir: t.TempDir(), WorkspaceDir: dir, Team: fixtureWorkflowTeam("owner"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cp.Close()) })

	guide := controlplane.WithPrincipal(t.Context(), controlplane.Principal{
		ID: "owner", CallerID: "guide", Kind: controlplane.CallerGuide,
	})
	begun, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Record a refund."}))
	require.NoError(t, err)
	proposal, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: begun.ChangeID, Analysis: &genhighbay.CP1Analysis{
			Summary:            "Record a refund on the order.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			PreservedBehaviors: []string{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Refund a paid order", InputSummary: "The order is paid.",
				ExpectedOutcome: "The refund is recorded.", VerificationKind: "deterministic",
			}},
		},
	}))
	require.NoError(t, err)

	auth := workflowAuthenticator(map[string]controlplane.Principal{"test-token": {ID: "owner"}})
	server := httptest.NewServer(controlplane.NewHTTPHandler(cp, auth))
	t.Cleanup(server.Close)

	for _, variant := range []struct {
		name, token, version string
	}{
		{"legacy Architect", "test-token-guide", "2025-11-25"},
		{"modern Skeptic", "test-token-skeptic", mcpruntime.ProtocolVersion},
	} {
		t.Run(variant.name, func(t *testing.T) {
			session, err := newStdioSession(testProjectRuntimeAt(t.TempDir()), dir, stdioProcess{}, io.Discard)
			require.NoError(t, err)
			session.bind = func(context.Context, string) (*stdioRelay, guideReconnect, error) {
				return &stdioRelay{
					endpoint: server.URL + "/mcp", credential: variant.token, http: server.Client(),
				}, nil, nil
			}
			connection, done := openStdioTestConnection(t, session)
			require.NoError(t, connection.SetDeadline(time.Now().Add(20*time.Second)))
			reader := bufio.NewReader(connection)
			roundTrip := func(frame string) json.RawMessage {
				t.Helper()
				_, err := io.WriteString(connection, frame+"\n")
				require.NoError(t, err)
				line, err := reader.ReadBytes('\n')
				require.NoError(t, err)
				require.Less(t, len(line), 1<<20, "normal design reads fit in a small stdio reply")
				var reply stdioReply
				require.NoError(t, json.Unmarshal(line, &reply))
				require.Nil(t, reply.Error)
				return reply.Result
			}
			roundTrip(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"codex","version":"test"}}}`, variant.version))
			result := roundTrip(stdioRequest(2, "tools/call", fmt.Sprintf(
				`"name":"get_studio_snapshot","arguments":{"change_id":%q}`, proposal.ChangeID,
			), variant.version))
			var wire struct {
				Structured json.RawMessage `json:"structuredContent"`
				Content    []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			}
			require.NoError(t, json.Unmarshal(result, &wire))
			require.False(t, wire.IsError, string(result))
			overview, err := genhighbay.DecodeDesignOverview(wire.Structured)
			require.NoError(t, err)
			require.NotNil(t, overview.RequestRevision)
			assert.Equal(t, proposal.RequestRevision, *overview.RequestRevision)
			assert.NotContains(t, string(wire.Structured), "model_json")
			if variant.version != mcpruntime.ProtocolVersion {
				require.Len(t, wire.Content, 1)
				assert.JSONEq(t, string(wire.Structured), wire.Content[0].Text)
			} else {
				assert.Empty(t, wire.Content)
			}

			args, err := genhighbay.EncodeDesignEvidenceQuery(&genhighbay.DesignEvidenceQuery{
				Target: genhighbay.NewStudioSourceTargetRevision(&genhighbay.StudioSourceRevision{
					ChangeID: proposal.ChangeID, RequestRevision: *overview.RequestRevision,
				}),
				Selection: genhighbay.NewDesignEvidenceSelectionCatalog(&genhighbay.DesignEvidenceCatalog{
					Kind: "flows",
				}),
			})
			require.NoError(t, err)
			result = roundTrip(stdioRequest(3, "tools/call", fmt.Sprintf(
				`"name":"read_design_detail","arguments":%s`, args,
			), variant.version))
			require.NoError(t, json.Unmarshal(result, &wire))
			require.False(t, wire.IsError, string(result))
			detail, err := genhighbay.DecodeDesignEvidenceResult(wire.Structured)
			require.NoError(t, err)
			catalog, ok := detail.Detail.AsCatalog()
			require.True(t, ok)
			assert.Empty(t, catalog.Items, "this saved intent has no evaluated Story yet")
			roundTrip(`{"jsonrpc":"2.0","id":4,"method":"ping"}`)
			closeStdioTestConnection(t, connection, done)
		})
	}
}
