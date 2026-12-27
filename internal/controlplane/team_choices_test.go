// This file checks explicit choices at the generated transport and team boundary.
package controlplane

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTeamChoicesUseTheGeneratedContract proves choices reach their owner and
// invalid keys or required fields fail before a team effect.
func TestTeamChoicesUseTheGeneratedContract(t *testing.T) {
	t.Parallel()
	f := &teamServiceFixture{}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "owner", Service: f}})
	handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return Principal{ID: "owner", Kind: CallerUser}, nil })
	pageRequest := func(method, path, body string) *http.Request {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
		return request
	}
	valid := `{"choices":{"builder":{"client":"codex","program":"/fixture/codex","yolo":false,"model":"fixture-model","thinking":"high"}}}`
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, pageRequest(http.MethodPost, "/team/agents", valid))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, f.choices, "builder")
	assert.Equal(t, "fixture-model", *f.choices["builder"].Model)
	assert.Equal(t, "high", *f.choices["builder"].Thinking)
	assert.False(t, f.choices["builder"].Yolo)
	for _, body := range []string{
		`{"choices":{"other":{"client":"codex","program":"/fixture/codex","yolo":false}}}`,
		`{"choices":{"builder":{"client":"codex","program":"/fixture/codex"}}}`,
	} {
		before := len(f.calls)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, pageRequest(http.MethodPost, "/team/agents", body))
		assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		assert.Len(t, f.calls, before)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, pageRequest(http.MethodPost, "/build/target", `{"agreements":[{"change_id":"change","request_revision":"revision"}],"base":{"kind":"no_open_build","choices":{"guide":{"client":"codex","program":"/fixture/codex","yolo":false}}}}`))
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "guide")
	response = httptest.NewRecorder()
	legacyBrief := `{"submission_key":"4b06ff63-7dbd-4ca2-a75a-36378c167308","brief":"Track parcels.","attachments":[],"architect_choice":{"client":"codex","program":"/fixture/codex","yolo":true}}`
	handler.ServeHTTP(response, pageRequest(http.MethodPost, "/changes/briefs", legacyBrief))
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "yolo")

	// The generated build union ignores an old extra property. Only the model
	// fields can reach the choice owner, even if the submitter sent that property.
	legacyBuild := `{"agreements":[{"change_id":"change","request_revision":"` + strings.Repeat("a", 64) +
		`"}],"base":{"kind":"no_open_build","choices":{"builder":{"client":"codex","program":"/fixture/codex","yolo":true}}}}`
	decode := genhighbayhttp.DecodeAddToBuildRequest(nil, StrictJSONRequestDecoder)
	payload, err := decode(httptest.NewRequest(http.MethodPost, "/build/target", strings.NewReader(legacyBuild)))
	require.NoError(t, err)
	base, ok := payload.Base.AsNoOpenBuild()
	require.True(t, ok)
	assert.Equal(t, map[string]*genhighbay.RoleAgentModel{"builder": {Client: "codex", Program: "/fixture/codex"}}, base.Choices)

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, pageRequest(http.MethodPut, "/team/roles/guide/choice",
		`{"choice":{"client":"codex","program":"/fixture/codex"},"unattended":false}`))
	assert.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	assert.Contains(t, f.calls, "permissions:guide:false")
}
