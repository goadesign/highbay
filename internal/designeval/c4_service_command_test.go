// These cases use authored Goa designs to verify the generated command's
// refusal when its inputs cannot supply a server dependency.
package designeval

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"goa.design/goa/v3/http/codegen"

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

func TestC4HTTPCompositionRejectsCustomConstructorDependency(t *testing.T) {
	wire := &codegen.ServiceData{
		ConstructorDependencies: []codegen.ServerConstructorDependency{{}},
	}
	assert.ErrorContains(t, validateC4HTTPComposition(wire), "custom HTTP server constructor dependencies")
}
