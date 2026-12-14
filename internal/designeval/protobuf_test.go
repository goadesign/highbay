// Native protobuf coverage verifies Goa's finalizers against the exact
// checksummed executables. The integration run opts in to downloads.
package designeval

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/pulsedev"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerateFinalizesGRPC compiles one mixed HTTP/gRPC design. It uses
// the shared Go build cache and downloads the pinned protobuf release once,
// then reuses it to verify the real C4 evaluator when Temporal is installed.
func TestGenerateFinalizesGRPC(t *testing.T) {
	if testing.Short() || os.Getenv("HIGHBAY_TEST_DOWNLOAD_BUILD_TOOLS") != "1" {
		t.Skip("set HIGHBAY_TEST_DOWNLOAD_BUILD_TOOLS=1 to verify native protobuf finalizers")
	}
	redisExecutable, redisErr := depinstall.ResolveBuildTools(t.Context(), "", depinstall.Redis, depinstall.Options{})
	if redisErr != nil && !errors.Is(redisErr, depinstall.ErrRedisUnavailable) {
		t.Fatal(redisErr)
	}
	temporal, temporalErr := exec.LookPath("temporal")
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
	done := b78Phase(t, "parent small Generate (incl protoc)")
	out, err := evaluator.Generate(t.Context(), snapshot)
	done()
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
	done = b78Phase(t, "parent pb compile")
	output, err := compile.CombinedOutput()
	done()
	require.NoError(t, err, "%s", output)

	t.Run("publishes independent incident clients", func(t *testing.T) {
		verifyIncidentClients(t, evaluator, redisExecutable)
	})

	t.Run("starts the generated agent evaluator", func(t *testing.T) {
		if errors.Is(temporalErr, exec.ErrNotFound) {
			t.Skip("the scheduled native integration installs Temporal on PATH")
		}
		require.NoError(t, temporalErr)
		if redisExecutable == "" {
			t.Skip("the scheduled native integration installs Redis or Valkey 7+")
		}
		verifyGeneratedC4AgentEvaluator(t, evaluator, temporal, redisExecutable)
	})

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

// verifyIncidentClients compiles all transport adapters from the real
// multi-service design. It reuses the native protobuf resolver above.
func verifyIncidentClients(t *testing.T, evaluator *Evaluator, redisExecutable string) {
	t.Helper()
	root, err := os.OpenRoot("testdata/incidents_v2")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	design, _, err := ReadSystemDesignFromRoot(root)
	require.NoError(t, err)

	files := maps.Clone(design)
	maps.DeleteFunc(files, func(name, _ string) bool { return !strings.HasSuffix(name, ".go") })
	methods := "services/correlator/design/design.go"
	files[methods] = strings.Replace(files[methods], `Method("get_correlation", func() {`, c4NativeStreamMethods+`Method("get_correlation", func() {`, 1)
	diagram := "diagram/model/model.go"
	files[diagram] = strings.Replace(files[diagram], `Calls("get_correlation")`, `Calls("get_correlation", "follow", "submit", "exchange")`, 1)
	files[diagram] = strings.Replace(files[diagram], `Calls("read_error_spans")`, `Calls("read_error_spans", "query_echo", "summarize", "raw_review", "compact_review")`, 1)
	intake := "services/intake/design/design.go"
	files[intake] = strings.Replace(files[intake], `POST("/mcp")`, `POST("/organizations/{organization}/mcp")
		Param("incident_id:organization")`, 1)
	files[intake] = strings.Replace(files[intake], "\n\t\tJSONRPC(func() {})", "", 1)
	files[intake] = strings.Replace(files[intake], "// IntakeService", c4NativeMCPTypes+"// IntakeService", 1)
	files[intake] = strings.Replace(files[intake], `Method("read_error_spans", func() {`, c4NativeMCPMethods+`Method("read_error_spans", func() {`, 1)

	shared := "design/shared/types.go"
	files[shared] = strings.Replace(files[shared], `Required("incident_id", "service_slug", "window_minutes")`, c4NativePulseUnion+`Required("incident_id", "service_slug", "window_minutes")`, 1)
	var manifests, pinned, runtimeImports strings.Builder
	manifests.WriteString("module example.com/incidents\n\ngo 1.27.3\n\nrequire (\n")
	for _, dep := range []string{
		"github.com/goadesign/highbay/story", "goa.design/goa/v3", "goa.design/goa-ai", "goa.design/model",
	} {
		fmt.Fprintf(&manifests, "\t%s %s\n", dep, testmodule.HighbayVersion(t, dep))
	}
	runtimeImports.WriteString("package runtimeimports\nimport (\n")
	for _, dep := range []string{
		"github.com/redis/go-redis/v9",
		"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc",
		"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
		"goa.design/pulse",
	} {
		fmt.Fprintf(&pinned, "\t%s %s\n", dep, testmodule.HighbayVersion(t, dep))
		importPath := dep
		if dep == "goa.design/pulse" {
			importPath += "/pool"
		}
		fmt.Fprintf(&runtimeImports, "\t_ %q\n", importPath)
	}
	files["go.mod"] = manifests.String() + pinned.String() + ")\n"
	files["runtimeimports.go"] = runtimeImports.String() + ")\n"
	done := b78Phase(t, "incidents initial Tidy")
	files = testmodule.Tidy(t, files)
	done()
	delete(files, "runtimeimports.go")
	done = b78Phase(t, "incidents evaluator.Generate")
	output, err := evaluator.Generate(t.Context(), files)
	done()
	require.NoError(t, err)
	for _, name := range []string{
		"services/commander/clients/correlator/client_gen.go",
		"services/commander/clients/intake/client_gen.go",
		"services/commander/clients/deployctrl/client.go",
		"services/intake/clients/incident_events/stream_gen.go",
		"services/correlator/clients/diagnostic_jobs/pool_gen.go",
		importguard.InventoryPath,
	} {
		require.Contains(t, output, name)
	}

	dir := t.TempDir()
	for name, source := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	}
	target, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, target.Close()) })
	commands := c4ClientTestOutputs(output)
	for _, name := range []string{
		"services/correlator/cmd/correlator/main.go",
		"services/correlator/dependencies_gen.go",
	} {
		require.Contains(t, output, name)
		commands[name] = output[name]
	}
	_, err = genpublish.Publish(t.Context(), target, commands)
	require.NoError(t, err)
	require.NoError(t, target.WriteFile("services/correlator/service.go", []byte(c4CompiledPulseService), 0o600))
	rootDir, err := filepath.Abs("../..")
	require.NoError(t, err)
	manifest := files["go.mod"] + "\nrequire github.com/goadesign/highbay v0.0.0\nreplace github.com/goadesign/highbay => " + rootDir + "\n"
	require.NoError(t, target.WriteFile("go.mod", []byte(manifest), 0o600))

	require.NoError(t, target.Mkdir("proof", 0o750))
	require.NoError(t, target.WriteFile("proof/clients_test.go", []byte(c4NativeConsumers), 0o600))
	require.NoError(t, target.WriteFile("proof/pulse_test.go", []byte(c4NativePulseConsumer), 0o600))
	// Resolve dependencies from the generated sources before the offline build.
	tidyEnv := append(goEnv(), "GOCACHE="+testmodule.CompilerCache(t))
	done = b78Phase(t, "incidents tidyC4Fixture")
	tidyC4Fixture(t, dir, tidyEnv)
	done()
	compile := exec.CommandContext(t.Context(), "go", "test", "-mod=readonly", "-v", "-timeout=45s", "./services/...", "./proof")
	compile.Dir = dir
	compile.Env = append(tidyEnv, "GOPROXY=off")
	if redisExecutable != "" {
		done = b78Phase(t, "incidents redis start")
		server, err := pulsedev.Start(t.Context(), redisExecutable, t.TempDir())
		done()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, server.Close()) })
		options := server.ClientOptions()
		compile.Env = append(compile.Env, "HIGHBAY_TEST_PULSE_ENDPOINT="+options.Addr,
			"HIGHBAY_TEST_PULSE_PASSWORD="+options.Password)
	} else {
		t.Log("Pulse clients compile; the runtime test needs native Redis or Valkey 7+")
	}
	done = b78Phase(t, "incidents go test compile+run")
	compiled, err := compile.CombinedOutput()
	done()
	require.NoError(t, err, "%s", compiled)
	t.Logf("native clients:\n%s", compiled)

	done = b78Phase(t, "incidents importguard tail")
	inventory, err := importguard.ParseInventory(output[importguard.InventoryPath])
	require.NoError(t, err)
	for _, name := range []string{"intake", "correlator", "commander"} {
		assert.Equal(t, "gen/"+name, inventory[name].ServicePackage)
		assert.NotContains(t, inventory[name].Generated, "gen/mcp_intake")
	}
	findings, err := importguard.Check(t.Context(), dir, inventory)
	require.NoError(t, err)
	assert.Empty(t, findings)
	done()
}

// c4NativeStreamMethods adds all Goa gRPC stream directions to the fixture.
const c4NativeStreamMethods = `
	Method("follow", func() {
		StreamingResult(CorrelationBundle)
		GRPC(func() {})
	})
	Method("submit", func() {
		StreamingPayload(func() {
			Field(1, "id", String)
			Required("id")
		})
		Result(CorrelationBundle)
		GRPC(func() {})
	})
	Method("exchange", func() {
		StreamingPayload(func() {
			Field(1, "id", String)
			Required("id")
		})
		StreamingResult(CorrelationBundle)
		GRPC(func() {})
	})
`

// c4NativePulseUnion exercises OneOf in the typed job payload.
const c4NativePulseUnion = `
	OneOf("scope", func() {
		Attribute("cluster", String)
		Attribute("instance", Int)
	})
`
