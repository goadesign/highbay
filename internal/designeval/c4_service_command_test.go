// These cases use authored Goa designs to verify the generated command's
// refusal when its inputs cannot supply a server dependency.
package designeval

import (
	"fmt"
	"maps"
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
	openProject := func(t *testing.T, files map[string]string) *os.Root {
		t.Helper()
		dir := t.TempDir()
		for name, content := range files {
			path := filepath.Join(dir, filepath.FromSlash(name))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		}
		root, err := os.OpenRoot(dir)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, root.Close()) })
		return root
	}
	root := openProject(t, files)
	snapshot := ModuleSnapshot{Files: files, Source: SourceFromRoot(root)}
	output, err := testEvaluator.GenerateRepository(t.Context(), root, snapshot, "design")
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
	regenerated, err := testEvaluator.GenerateRepository(t.Context(), root, snapshot, "design")
	require.NoError(t, err)
	assert.Equal(t, output[importguard.InventoryPath], regenerated[importguard.InventoryPath])
	assert.NotContains(t, regenerated, "services/intake-api/cmd/run/main.go")

	// Moving the native model preserves the graph, resolved repository
	// locations, and clients. Build also generates from its pinned locations.
	const client = "services/intake-api/clients/alerts/client_gen.go"
	t.Run("linked from root design", func(t *testing.T) {
		alternate := maps.Clone(files)
		alternate["design/architecture/model.go"] = alternate[model]
		delete(alternate, model)
		alternate["design/design.go"] = strings.ReplaceAll(
			alternate["design/design.go"], "example.com/design/diagram/model", "example.com/design/design/architecture",
		)
		alternateRoot := openProject(t, alternate)
		input := ModuleSnapshot{Files: alternate, Source: SourceFromRoot(alternateRoot)}
		generated, err := testEvaluator.GenerateRepository(t.Context(), alternateRoot, input, "design")
		require.NoError(t, err)
		packages, found := generated[importguard.InventoryPath]
		require.True(t, found, "the linked native model must produce the service inventory")
		assert.JSONEq(t, string(output[importguard.InventoryPath]), string(packages))
		assert.JSONEq(t, string(output["diagram/design.json"]), string(generated["diagram/design.json"]))
		assert.Equal(t, output[client], generated[client])

		pinned, err := testEvaluator.GenerateLocatedProject(t.Context(), input, "design", inventory.Locations())
		require.NoError(t, err)
		assert.JSONEq(t, string(output[importguard.InventoryPath]), string(pinned[importguard.InventoryPath]))
		assert.Equal(t, output[client], pinned[client])
	})

	t.Run("linked from service design", func(t *testing.T) {
		alternate := maps.Clone(files)
		alternate["services/intake/design/model.go"] = strings.NewReplacer(
			"package model", "package design",
			" intake \"example.com/design/services/intake/design\"\n", "",
			"intake.Intake", "Intake",
		).Replace(alternate[model])
		delete(alternate, model)
		alternate["design/design.go"] = strings.ReplaceAll(
			alternate["design/design.go"], "example.com/design/diagram/model", "example.com/design/services/intake/design",
		)
		alternateRoot := openProject(t, alternate)
		generated, err := testEvaluator.GenerateRepository(t.Context(), alternateRoot,
			ModuleSnapshot{Files: alternate, Source: SourceFromRoot(alternateRoot)}, "design")
		require.NoError(t, err)
		packages, found := generated[importguard.InventoryPath]
		require.True(t, found, "the linked native model must produce the service inventory")
		assert.JSONEq(t, string(output[importguard.InventoryPath]), string(packages))
		assert.JSONEq(t, string(output["diagram/design.json"]), string(generated["diagram/design.json"]))
		assert.Equal(t, output[client], generated[client])
	})

	brokenPackages := maps.Clone(files)
	brokenPackages["unfinished/incomplete.go"] = "package unfinished\nimport broken\n"
	const modelImport = ` _ "example.com/design/diagram/model"`
	const serviceImports = " _ \"example.com/design/services/intake/design\"\n _ \"example.com/design/services/alerts/design\""

	t.Run("bound model requires project package metadata", func(t *testing.T) {
		brokenRoot := openProject(t, brokenPackages)
		_, packageErr := ReadProjectPackages(t.Context(), brokenRoot.Name())
		require.ErrorContains(t, packageErr, "example.com/design/unfinished")
		_, err := testEvaluator.GenerateRepository(t.Context(), brokenRoot,
			ModuleSnapshot{Files: brokenPackages, Source: SourceFromRoot(brokenRoot)}, "design")
		assert.ErrorContains(t, err, "read project service locations: "+packageErr.Error())
	})

	t.Run("linked model without service bindings generates despite broken packages", func(t *testing.T) {
		unbound := maps.Clone(brokenPackages)
		unbound[model] = `package model
import . "goa.design/model/dsl"
var _ = Design("Support architecture", func() {
 SoftwareSystem("Support", "Shows the system boundary.", func() { Key("support") })
})`
		unbound["design/design.go"] = strings.ReplaceAll(unbound["design/design.go"], modelImport,
			modelImport+"\n"+serviceImports)
		unboundRoot := openProject(t, unbound)
		_, packageErr := ReadProjectPackages(t.Context(), unboundRoot.Name())
		require.ErrorContains(t, packageErr, "example.com/design/unfinished")
		generated, err := testEvaluator.GenerateRepository(t.Context(), unboundRoot,
			ModuleSnapshot{Files: unbound, Source: SourceFromRoot(unboundRoot)}, "design")
		require.NoError(t, err)
		assert.Contains(t, generated, "gen/alerts/service.go")
		assert.Contains(t, string(generated["diagram/design.json"]), "Support architecture")
		assert.NotContains(t, generated, importguard.InventoryPath)
	})

	t.Run("unlinked model preserves ordinary generation", func(t *testing.T) {
		unlinked := maps.Clone(brokenPackages)
		unlinked["design/architecture/model.go"] = unlinked[model]
		delete(unlinked, model)
		unlinked["design/design.go"] = strings.ReplaceAll(
			unlinked["design/design.go"],
			modelImport,
			serviceImports,
		)
		// Ordinary Goa generation does not need to load a broken package
		// outside the design, even though the unlinked model imports Model.
		unlinkedRoot := openProject(t, unlinked)
		generated, err := testEvaluator.GenerateRepository(t.Context(), unlinkedRoot,
			ModuleSnapshot{Files: unlinked, Source: SourceFromRoot(unlinkedRoot)}, "design")
		require.NoError(t, err)
		_, service := generated["gen/alerts/service.go"]
		assert.True(t, service, "ordinary Goa still generates the service")
		_, diagram := generated["diagram/design.json"]
		assert.False(t, diagram, "an unlinked model produces no architecture")
		_, packages := generated[importguard.InventoryPath]
		assert.False(t, packages, "an unlinked model grants no service ownership")
	})

	// The same declaration would be valid against a commit without this file.
	// The CLI sees the person's working files and protects them by name.
	const localFile = "services/intake-api/cmd/run/notes.txt"
	require.NoError(t, root.MkdirAll(filepath.Dir(localFile), 0o700))
	require.NoError(t, root.WriteFile(localFile, []byte("local notes"), 0o600))
	_, err = testEvaluator.GenerateRepository(t.Context(), root, snapshot, "design")
	assert.ErrorContains(t, err, "would take over "+localFile)
	contents, err := root.ReadFile(localFile)
	require.NoError(t, err)
	assert.Equal(t, "local notes", string(contents))
}

// TestGenerateRepositoryWithOnlyDesign keeps first generation available
// when the developer starts from a C4 design at api/public and has no application yet.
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
	files["api/public/design.go"] = files["design/design.go"]
	delete(files, "design/design.go")
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	output, err := testEvaluator.GenerateRepository(t.Context(), root, ModuleSnapshot{Files: files}, "api/public")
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
