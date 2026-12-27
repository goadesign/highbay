// This test checks that structured reads reach their generated decoders
// when a signed-in browser still runs a previous build.
package controlplane

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/stretchr/testify/assert"
)

func TestBrowserReadPostsReachTheirDecoders(t *testing.T) {
	handler := NewHTTPHandler(newControlPlane(t, Options{}), fixtureCredentials(map[string]Principal{
		"user": {ID: "owner", CallerID: "user", Kind: CallerUser},
	}))
	for _, route := range []string{
		genhighbayhttp.PreviewArchitectureHighbayPath(),
		genhighbayhttp.DiffHighbayPath(),
		genhighbayhttp.ReadCheckOutputHighbayPath(),
		genhighbayhttp.GetStudioSourceIndexHighbayPath(),
		genhighbayhttp.ExportAgreedDesignViewHighbayPath(),
	} {
		t.Run(route, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, route, strings.NewReader("{"))
			request.Header.Set("Authorization", "Bearer user")
			request.Header.Set(BrowserBuildHeader, "previous-page")
			request.Header.Set("Content-Type", "application/json")
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			assert.Equal(t, http.StatusBadRequest, answer.Code, answer.Body.String())
		})
	}
}
