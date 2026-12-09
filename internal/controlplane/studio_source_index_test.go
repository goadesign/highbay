package controlplane

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestStudioSourceIndex follows the definitions the browser can open without
// resolving dependencies or relying on how a file is named.
func TestStudioSourceIndex(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"design/root.go": `package design
import . "goa.design/goa/v3/dsl"
import . "goa.design/goa-ai/dsl"
import shared "example.com/source/services/orders/design"

var _ = Service("Orders", func() {
	Method("Lookup", func() {})
})
var _ = Type("LookupPayload", func() {})
var _ = ResultType("application/vnd.order+json", func() {})
func place() int {
	value := 1
	{
		value := 2
		_ = value
	}
	return value + other + shared.Number
}
func shadow(Service func(string, func())) { Service("Other", func() {}) }
`,
		"design/data.go": `package design
//line discarded.go:300
const other = 1
func read() int { é := other; return é }
`,
		"design/alias.go": `package design
import dsl "goa.design/goa/v3/dsl"
var _ = dsl.Service("Stock", func() {
	dsl.Method("Reserve", func() {})
})
func shadowAlias(dsl struct { Service func(string, func()) }) {
	dsl.Service("Unrelated", func(){})
}
`,
		"services/orders/design/shared.go": "package shared\nconst Number = 3\n",
		"design/broken.go":                 "package design\nfunc (",
	}

	want := genhighbay.NewStudioSourceTargetHeadCommit(
		genhighbay.StudioSourceTargetBranchHeadCommit(strings.Repeat("1", 40)),
	)
	index, err := buildStudioSourceIndex(t.Context(), want, files, "example.com/source")
	require.NoError(t, err)
	assert.Equal(t, want, index.Target)

	require.Len(t, index.Services, 2)
	assert.Equal(t, "Stock", index.Services[0].Name)
	assert.Equal(t, "Reserve", index.Services[0].Methods[0].Name)
	assert.Equal(t, "Orders", index.Services[1].Name)
	require.Len(t, index.Services[1].Methods, 1)
	assert.Equal(t, "Lookup", index.Services[1].Methods[0].Name)
	assert.Equal(t, &genhighbay.GoSourceLocation{File: "design/root.go", Line: 7, Column: 2},
		index.Services[1].Methods[0].Definition)
	require.Len(t, index.Types, 2)
	assert.Equal(t, "LookupPayload", index.Types[0].Name)
	assert.Equal(t, "result_type", index.Types[1].Kind)

	references := make(map[genhighbay.GoSourceLocation]*genhighbay.GoSourceLocation)
	for _, link := range index.References {
		references[*link.Use] = link.Definition
	}
	referenceAt := func(file string, line int, identifier string) *genhighbay.GoSourceLocation {
		t.Helper()
		source := strings.Split(files[file], "\n")[line-1]
		column := strings.LastIndex(source, identifier) + 1
		require.Positive(t, column)
		return references[genhighbay.GoSourceLocation{File: file, Line: line, Column: column}]
	}
	assert.Equal(t, &genhighbay.GoSourceLocation{File: "design/root.go", Line: 14, Column: 3},
		referenceAt("design/root.go", 15, "value"))
	assert.Equal(t, &genhighbay.GoSourceLocation{File: "design/root.go", Line: 12, Column: 2},
		referenceAt("design/root.go", 17, "value"))
	assert.Equal(t, &genhighbay.GoSourceLocation{File: "design/data.go", Line: 3, Column: 7},
		referenceAt("design/root.go", 17, "other"))
	assert.Equal(t, &genhighbay.GoSourceLocation{File: "services/orders/design/shared.go", Line: 2, Column: 7},
		referenceAt("design/root.go", 17, "Number"))
	assert.Equal(t, &genhighbay.GoSourceLocation{File: "design/data.go", Line: 4, Column: 19},
		referenceAt("design/data.go", 4, "é"))
}

// TestStudioSourceRejectsMovedHead reads a page snapshot, advances its
// repository, and verifies the browser cannot use links for the new bytes.
func TestStudioSourceRejectsMovedHead(t *testing.T) {
	t.Parallel()

	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	designDir := filepath.Join(repo, "design")
	require.NoError(t, os.Mkdir(designDir, 0o700))
	file := filepath.Join(designDir, "shop.go")
	require.NoError(t, os.WriteFile(file, []byte("package design\n\nconst First = 1\n"), 0o600))
	productionBuildGit(t, repo, "add", "design/shop.go")
	productionBuildGit(t, repo, "commit", "-m", "Save the first design")
	cp := pageControlPlane(t, Options{WorkspaceDir: repo})
	user := Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser}
	snapshot, err := cp.GetStudioSnapshot(WithPrincipal(t.Context(), user), &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	require.NotNil(t, snapshot.HeadCommit)
	require.Contains(t, snapshot.DesignDocs.SourceFiles["design/shop.go"], "const First")

	require.NoError(t, os.WriteFile(file, []byte("package design\n\nconst Second = 2\n"), 0o600))
	productionBuildGit(t, repo, "add", "design/shop.go")
	productionBuildGit(t, repo, "commit", "-m", "Save the second design")

	handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return user, nil })
	payload := fmt.Sprintf(`{"target":{"type":"head_commit","value":%q}}`, *snapshot.HeadCommit)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/studio/source-index", strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	assert.Equal(t, http.StatusConflict, response.Code, response.Body.String())
}
