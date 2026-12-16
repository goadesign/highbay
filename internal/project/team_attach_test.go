package project

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAttachGuideWithoutProgramNamesTheReconnect checks the refusal that a
// `highbay stdio` process started before Highbay required program_id receives
// when it attaches again: it says how the user recovers. A malformed
// program_id comes from the current build, so its refusal adds no step.
func TestAttachGuideWithoutProgramNamesTheReconnect(t *testing.T) {
	state := testState(t)
	server, err := NewServer(state, func() {}, fixtureTeamDependencies(state))
	require.NoError(t, err)
	handler := server.Handler(http.NotFoundHandler())
	for _, tc := range []struct {
		name, body string
		reconnect  bool
	}{
		{name: "an earlier build's attach", body: `{"client":"claude","ancestor_pids":[700]}`, reconnect: true},
		{name: "a malformed program", body: `{"client":"claude","program_id":"not-hex"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, state.Origin()+genprojectserver.AttachGuideProjectPath(),
				strings.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+server.management)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			assert.Equal(t, http.StatusBadRequest, response.Code)
			var refusal struct {
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &refusal), response.Body.String())
			assert.Contains(t, refusal.Message, "program_id")
			const reconnect = "ask the user to reconnect the agent's highbay MCP server, or restart the agent, once"
			if tc.reconnect {
				assert.Contains(t, refusal.Message, reconnect)
			} else {
				assert.NotContains(t, refusal.Message, reconnect)
			}
		})
	}
	assert.Empty(t, state.Record.Agents, "a refused attach registers no Architect")
}
