// Native protobuf coverage verifies Goa's finalizers against the exact
// checksummed executables. The integration run opts in to downloads.
package designeval

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerateFinalizesGRPC compiles one mixed HTTP/gRPC design. It uses
// the shared Go build cache and downloads the pinned protobuf release once.
func TestGenerateFinalizesGRPC(t *testing.T) {
	if testing.Short() || os.Getenv("HIGHBAY_TEST_DOWNLOAD_BUILD_TOOLS") != "1" {
		t.Skip("set HIGHBAY_TEST_DOWNLOAD_BUILD_TOOLS=1 to verify native protobuf finalizers")
	}
	t.Setenv("PATH", filepath.Join(runtime.GOROOT(), "bin"))
	dir := t.TempDir()
	evaluator, err := NewEvaluatorWithCache(t.TempDir(), testmodule.CompilerCache(t))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, evaluator.Close()) })
	evaluator.SetProtobufResolver(func(ctx context.Context) (string, error) {
		return depinstall.ResolveBuildTools(ctx, dir, depinstall.Protobuf, depinstall.Options{Yes: true})
	})
	design := strings.Replace(grpcTestDesign(), `import . "goa.design/goa/v3/dsl"`, `import (
		_ "example.com/design/diagram/model"
		. "goa.design/goa/v3/dsl"
		. "goa.design/goa-ai/dsl"
	)`, 1)
	design = strings.Replace(design, `Service("orders", func() {`, `Service("orders", func() {
		JSONRPC(func() { POST("/mcp") })
		MCP("orders_mcp", "1.0.0")
		Method("decode_details", func() {
			Payload(func() { Field(1, "opaque_details", Any) })
			GRPC(func() {})
		})
		Agent("triage", "Routes order questions", func() {
			Use("lookup", func() {
				Tool("find_order", "Find an order", func() {
					Args(func() { Attribute("id", String); Required("id") })
					Return(func() { Attribute("status", String); Required("status") })
				})
			})
		})
	`, 1)
	authored := map[string]string{
		"design/design.go": design,
		"diagram/model/model.go": `package model

import . "goa.design/model/dsl"

var _ = Design("Order system", func() {
	SoftwareSystem("Order API", "Tracks order state.", func() { Key("order_api") })
})
`,
	}
	snapshot := testmodule.Module(t, "example.com/design", "", authored)
	out, err := evaluator.Generate(t.Context(), snapshot)
	require.NoError(t, err)
	names := slices.Sorted(maps.Keys(out))
	const protobuf = "gen/grpc/orders/pb/goagen_design_orders"
	for _, name := range []string{
		"gen/orders/service.go", quickstartPath, "diagram/design.json",
		protobuf + ".proto", protobuf + ".pb.go", protobuf + "_grpc.pb.go",
	} {
		assert.Contains(t, names, name)
	}
	assert.Contains(t, string(out[protobuf+".proto"]), `import "google/protobuf/struct.proto";`)
	assert.Contains(t, string(out[quickstartPath]), "orders.triage")
	assert.True(t, slices.ContainsFunc(names, func(name string) bool {
		return strings.HasPrefix(name, "gen/jsonrpc/") && strings.HasSuffix(name, "/client/client.go")
	}), "generated MCP client: %v", names)

	module := t.TempDir()
	for name, content := range snapshot {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(module, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(module, name), []byte(content), 0o644))
	}
	root, err := os.OpenRoot(module)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	_, err = genpublish.Publish(t.Context(), root, out)
	require.NoError(t, err)
	model, err := root.ReadFile("diagram/design.json")
	require.NoError(t, err)
	assert.Contains(t, string(model), `"generated_by": "highbay"`)
	assert.Contains(t, string(model), `"key":"order_api"`)
	compile := exec.CommandContext(t.Context(), "go", "build", "-mod=mod", "./gen/grpc/orders/pb")
	compile.Dir = module
	compile.Env = append(goEnv(), "GOWORK=off", "GOPROXY=off", "GOCACHE="+testmodule.CompilerCache(t))
	output, err := compile.CombinedOutput()
	require.NoError(t, err, "%s", output)

	t.Run("staged suite generation reuses the generated contract", func(t *testing.T) {
		manifests := map[string]string{"go.mod": snapshot["go.mod"], "go.sum": snapshot["go.sum"]}
		system, err := testEvaluator.EvaluateSystem(t.Context(), authored, manifests)
		require.NoError(t, err)
		assert.JSONEq(t, system.ModelJSON, string(out["diagram/design.json"]))
		base := ContractFilesClosure{Files: maps.Clone(authored), Manifests: manifests, DesignDeps: system.DesignDeps}
		for name, contents := range out {
			if IsContractClosurePath(name) {
				base.Files[name] = string(contents)
			}
		}
		// testEvaluator has no protobuf resolver, and PATH holds only Go.
		_, files := stageSuiteFixture(t, base)
		suite, err := testEvaluator.GenerateSuite(t.Context(), base, files)
		require.NoError(t, err)
		assert.Contains(t, suite, "gen/evals/incident_checks/suite.go")
		for name := range suite {
			assert.True(t, strings.HasPrefix(name, "gen/evals/"), "unexpected suite output %s", name)
		}
	})
}

// TestGenerateNeedsPinnedProtobufTools checks the structured demand signal.
// The caller's installed tools and PATH cannot satisfy this operation.
func TestGenerateNeedsPinnedProtobufTools(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain")
	}
	_, err := testEvaluator.Generate(t.Context(), testmodule.Snapshot(t, "", grpcTestDesign()))
	require.ErrorContains(t, err, "gRPC generation requires Highbay's pinned protobuf tools")
	design := strings.Replace(grpcTestDesign(), `Service("orders", func() {`,
		`Service("orders", func() { Meta("protoc:cmd", "unexpected-protoc")`, 1)
	_, err = testEvaluator.Generate(t.Context(), testmodule.Snapshot(t, "", design))
	require.ErrorContains(t, err, `Remove protoc:cmd from service "orders"`)
}

// grpcTestDesign adds gRPC while retaining the existing HTTP entry point.
func grpcTestDesign() string {
	return strings.Replace(minimalDesign, `Method("get_order", func() {`,
		"Method(\"get_order\", func() {\n\t\tGRPC(func() {})", 1)
}
