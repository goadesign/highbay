// These cases use authored Goa designs to verify the generated command's
// refusal when its inputs cannot supply a server dependency.
package designeval

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa/v3/http/codegen"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
)

func TestC4ServiceCommandRejectsUnsupportedServerInputs(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain")
	}
	for _, test := range []struct {
		name, service, declarations, statements, want string
	}{
		{
			name: "unsafe directory", service: "nested/alerts",
			want: "one Go package directory",
		},
		{
			name: "server interceptor", service: "alerts",
			declarations: `var audit = Interceptor("audit", func() { Description("Records a request.") })`,
			statements:   `ServerInterceptor(audit)`,
			want:         "does not supply server interceptors",
		},
		{
			name: "file server", service: "alerts",
			statements: `Files("/assets/{*filepath}", "public")`,
			want:       "does not supply HTTP file servers",
		},
		{
			name: "websocket", service: "alerts",
			statements: `Method("watch", func() {
  StreamingResult(String)
  HTTP(func() { GET("/watch"); Response(StatusOK) })
 })`,
			want: "cannot configure",
		},
		{
			name: "dynamic MCP tools", service: "alerts",
			declarations: `import ai "goa.design/goa-ai/dsl"`,
			statements: `ai.MCP("alerts","1",func(){ ai.DynamicTools() })
 JSONRPC(func(){POST("/mcp")})`,
			want: "does not supply a dynamic MCP tool catalog",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			alerts := fmt.Sprintf(`package design
import . "goa.design/goa/v3/dsl"
%s
var Alerts = Service(%q, func() {
 %s
 Method("status", func() { Result(String); HTTP(func() { GET("/status"); Response(StatusOK) }) })
})`, test.declarations, test.service, test.statements)
			intake := httpMCPFixture().design["services/intake/design/design.go"]
			files := generatedC4Design("http", "", intake, alerts)
			files = testmodule.Module(t, "example.com/design", "", files)
			_, err := testEvaluator.Generate(t.Context(), ModuleSnapshot{Files: files})
			assert.ErrorContains(t, err, test.want)
		})
	}
}

// TestGenerateProjectOwnedComposition proves a declared server interceptor is
// compatible with generated contracts when the project wires its own server.
func TestGenerateProjectOwnedComposition(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain")
	}
	alerts := `package design
import . "goa.design/goa/v3/dsl"
var audit = Interceptor("audit", func() { Description("Records a request.") })
var Alerts = Service("alerts", func() {
 ServerInterceptor(audit)
 Method("status", func() { Result(String); HTTP(func() { GET("/status"); Response(StatusOK) }) })
})`
	intake := httpMCPFixture().design["services/intake/design/design.go"]
	files := generatedC4Design("http", "", intake, alerts)
	const model = "diagram/model/model.go"
	files[model] = strings.Replace(files[model], `Key("entry")`, `Key("entry")
   Prop("implementationPackage", "services/intake-api")
   Prop("commandPackage", "services/intake-api/cmd/run")`, 1)
	files = testmodule.Module(t, "example.com/design", "", files)
	dir := t.TempDir()
	files["services/alerts-api/service.go"] = `package api
import "example.com/design/gen/alerts"
type Service = alerts.Service
`
	files["services/alerts-api/cmd/run/main.go"] = `package main
import (
 "example.com/design/gen/alerts"
 "example.com/design/services/alerts-api"
)
func main() { var _ alerts.Service = api.Service(nil) }
`
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	// Generation replaces an older inventory from live package evidence.
	require.NoError(t, root.MkdirAll("gen", 0o700))
	require.NoError(t, root.WriteFile(importguard.InventoryPath, []byte(
		`{"alerts":{"service_package":"gen/alerts","generated":[],"clients":[]}}`,
	), 0o600))
	snapshot := ModuleSnapshot{Files: files, Source: SourceFromRoot(root)}
	output, _, err := testEvaluator.GenerateRepository(t.Context(), root, snapshot)
	require.NoError(t, err)
	inventory, err := importguard.ParseInventory(output[importguard.InventoryPath])
	require.NoError(t, err)
	assert.Equal(t, importguard.ServiceLocation{
		Composition: importguard.ProjectComposition, Implementation: "services/alerts-api",
		Command: "services/alerts-api/cmd/run",
	}, inventory["alerts"].ServiceLocation)
	assert.Equal(t, importguard.ServiceLocation{
		Composition: importguard.ProjectComposition, Implementation: "services/intake-api",
		Command: "services/intake-api/cmd/run",
	}, inventory["intake"].ServiceLocation)
	_, clientExists := output["services/intake-api/clients/alerts/client_gen.go"]
	assert.True(t, clientExists, "the alerts client belongs under the pinned caller directory")
	assert.Contains(t, output, "gen/alerts/service.go")
	assert.Contains(t, output, "gen/http/alerts/server/server.go")
	assert.NotContains(t, output, "services/alerts/cmd/alerts/main.go")
	assert.NotContains(t, output, "services/alerts/dependencies_gen.go")
	assert.NotContains(t, output, "services/intake-api/cmd/run/main.go")
	assert.NotContains(t, output, "services/intake-api/dependencies_gen.go")
	_, err = genpublish.Publish(t.Context(), root, output)
	require.NoError(t, err)
	published, err := root.ReadFile(importguard.InventoryPath)
	require.NoError(t, err)
	assert.Equal(t, output[importguard.InventoryPath], published)
	regenerated, _, err := testEvaluator.GenerateRepository(t.Context(), root, snapshot)
	require.NoError(t, err)
	assert.Equal(t, output[importguard.InventoryPath], regenerated[importguard.InventoryPath])
	assert.NotContains(t, regenerated, "services/intake-api/cmd/run/main.go")

	// The same declaration would be valid against a commit without this file.
	// The CLI sees the person's working files and protects them by name.
	const localFile = "services/intake-api/cmd/run/notes.txt"
	require.NoError(t, root.MkdirAll(filepath.Dir(localFile), 0o700))
	require.NoError(t, root.WriteFile(localFile, []byte("local notes"), 0o600))
	_, _, err = testEvaluator.GenerateRepository(t.Context(), root, snapshot)
	assert.ErrorContains(t, err, "would take over "+localFile)
	contents, err := root.ReadFile(localFile)
	require.NoError(t, err)
	assert.Equal(t, "local notes", string(contents))
}

// TestGenerateRepositoryWithOnlyDesign keeps first generation available
// when the developer starts from a C4 design and has no application yet.
func TestGenerateRepositoryWithOnlyDesign(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain")
	}
	alerts := `package design
import . "goa.design/goa/v3/dsl"
var Alerts = Service("alerts", func() {
 Method("status", func() { Result(String); HTTP(func() { GET("/status"); Response(StatusOK) }) })
})`
	intake := httpMCPFixture().design["services/intake/design/design.go"]
	files := testmodule.Module(t, "example.com/design", "", generatedC4Design("http", "", intake, alerts))
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	output, _, err := testEvaluator.GenerateRepository(t.Context(), root, ModuleSnapshot{Files: files})
	require.NoError(t, err)
	inventory, err := importguard.ParseInventory(output[importguard.InventoryPath])
	require.NoError(t, err)
	assert.Equal(t, importguard.HighbayServiceLocation("alerts"), inventory["alerts"].ServiceLocation)
	assert.Contains(t, output, "services/alerts/cmd/alerts/main.go")
}

func TestC4HTTPCompositionRejectsCustomConstructorDependency(t *testing.T) {
	wire := &codegen.ServiceData{
		ConstructorDependencies: []codegen.ServerConstructorDependency{{}},
	}
	assert.ErrorContains(t, validateC4HTTPComposition(wire), "custom HTTP server constructor dependencies")
}
