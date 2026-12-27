// These tests compile caller-owned clients against the target's own Goa plan.
package designeval

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa/v3/dsl"
	"goa.design/goa/v3/eval"
	"goa.design/goa/v3/expr"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestGenerateC4HTTPClient checks normal generation and the import guard
// consumers against a multi-service module and a private payload and result.
func TestGenerateC4HTTPClient(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the target's Go compiler and code generator")
	}
	files := map[string]string{
		"design/design.go": `package design
import (
	_ "example.com/studio/diagram/model"
	. "goa.design/goa/v3/dsl"
)
var _ = API("Studio", func() {})
`,
		"services/gateway/design/design.go": `package design
import (
	. "goa.design/goa/v3/dsl"
	. "goa.design/goa-ai/dsl"
)
var Draft = Type("Draft", func() { Attribute("title", String); Required("title") })
var Gateway = Service("gateway", func() {
	Completion("draft", "Draft a title", func() { Return(Draft) })
	Method("open", func() { HTTP(func() { GET("/") }) })
})
`,
		"services/correlator/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var SearchScope = Type("SearchScope", func() {
	Meta("struct:pkg:path", "shared")
	Attribute("region", String)
	Required("region")
})
var Correlator = Service("correlator", func() {
	Method("lookup", func() {
		Error("not_found", ErrorResult)
		Payload(func() {
			Attribute("query", String, func() { MinLength(1) })
			Attribute("scope", SearchScope)
			OneOf("selector", func() {
				Attribute("text", String)
				Attribute("count", Int)
			})
			Required("query")
		})
		Result(func() {
			Attribute("summary", String)
			Attribute("matched", Boolean)
			Required("summary")
		})
		HTTP(func() {
			POST("/lookup")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})
	Method("timeline", func() {
		Result(func() { Attribute("summary", String); Required("summary") })
		StreamingResult(func() { Attribute("event", String); Required("event") })
		HTTP(func() {
			GET("/timeline")
			ServerSentEvents()
			Response(StatusOK)
		})
	})
})
`,
		"diagram/model/model.go": `package model
import (
	gateway "example.com/studio/services/gateway/design"
	correlator "example.com/studio/services/correlator/design"
	. "goa.design/model/dsl"
)
var _ = Design("Studio", func() {
	ledger := SoftwareSystem("Ledger", "Stores settled incidents.", func() {
		Key("ledger")
		External()
	})
	SoftwareSystem("Alerts", "Looks up incident evidence.", func() {
		lookup := Container(correlator.Correlator, "Correlation", func() { Key("search") })
		Container(gateway.Gateway, "Gateway", func() {
			Key("gateway")
			Uses(ledger, "Reads the settled incident ledger")
			Uses(lookup, "Matches the user's query against incident evidence.", func() {
				Key("lookup_alerts")
				Transport("http")
				Calls("lookup", "timeline")
			})
		})
	})
})
`,
	}
	// The generated HTTP service and the edited client below use the
	// fixture's committed instrumentation and Redis dependencies.
	maps.Copy(files, testmodule.FixtureManifests(t, "testdata/c4-http-client"))
	output, err := testEvaluator.Generate(t.Context(), ModuleSnapshot{Files: files})
	require.NoError(t, err)
	const client = "services/gateway/clients/correlator/client_gen.go"
	require.Contains(t, output, client)
	assert.Contains(t, string(output[client]), "Lookup(ctx context.Context, input *LookupPayload)")
	inventory, err := importguard.ParseInventory(output[importguard.InventoryPath])
	require.NoError(t, err)
	assert.Equal(t, []string{"correlator", "ledger"}, inventory["gateway"].Clients)
	assert.Equal(t, "gen/gateway", inventory["gateway"].ServicePackage)
	assert.Contains(t, inventory["correlator"].Generated, "gen/shared")
	assert.NotContains(t, inventory["gateway"].Generated, "gen/shared")

	dir := t.TempDir()
	for name, content := range files {
		filename := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(filename), 0o750))
		require.NoError(t, os.WriteFile(filename, []byte(content), 0o600))
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	_, err = genpublish.Publish(t.Context(), root, c4ClientTestOutputs(output))
	require.NoError(t, err)
	require.NoError(t, root.WriteFile("services/gateway/service.go", []byte(`package gateway
import _ "example.com/studio/gen/gateway/completions"
`), 0o600))

	const authored = "services/gateway/clients/ledger/client.go"
	const editedClient = `package ledger

import "github.com/redis/go-redis/v9"

type Client interface { Recent(redis.Options) (Statement, error) }
`
	require.NoError(t, root.WriteFile(authored, []byte(editedClient), 0o600))
	require.NoError(t, root.WriteFile("services/gateway/clients/ledger/record.go", []byte(
		"package ledger\n\ntype Statement struct { Label string }\n",
	), 0o600))
	live, err := ReadModuleSnapshotFromRoot(t.Context(), dir, root)
	require.NoError(t, err)
	repeated, err := testEvaluator.Generate(t.Context(), ModuleSnapshot{Files: live})
	require.NoError(t, err)
	assert.NotContains(t, repeated, authored)
	const ledgerMock = "services/gateway/clients/ledger/mocks/mock_gen.go"
	assert.Contains(t, string(repeated[ledgerMock]), "Recent(arg0 redis.Options) (owner.Statement, error)")
	_, err = genpublish.Publish(t.Context(), root, c4ClientTestOutputs(repeated))
	require.NoError(t, err)
	edited, err := root.ReadFile(authored)
	require.NoError(t, err)
	assert.Equal(t, editedClient, string(edited))

	require.NoError(t, root.Mkdir("proof", 0o750))
	require.NoError(t, root.WriteFile("proof/client_test.go", []byte(c4HTTPConsumer), 0o600))
	compile := exec.CommandContext(t.Context(), "go", "test", "-mod=mod", "./services/...", "./proof")
	compile.Dir = dir
	compile.Env = append(GoEnv(), "GOWORK=off", "GOPROXY=off", "GOCACHE="+testmodule.CompilerCache(t))
	build, err := compile.CombinedOutput()
	require.NoError(t, err, "%s", build)
	findings, err := importguard.Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, findings)

	// A C4 edge that calls a multipart endpoint reports a missing edge in
	// Studio and stops generation before Highbay emits a client with the wrong codec.
	t.Run("multipart", func(t *testing.T) {
		const target = "services/correlator/design/design.go"
		const reason = "uses a multipart request"
		source := files[target]
		start := strings.Index(source, `Method("lookup", func() {`)
		end := strings.Index(source, `Method("timeline", func() {`)
		fixture := testmodule.WithFile(files, target, source[:start]+`Method("lookup", func() {
		Payload(func() { Attribute("query", String) })
		HTTP(func() { POST("/lookup"); MultipartRequest() })
	})
	`+source[end:])
		_, err := testEvaluator.Generate(t.Context(), ModuleSnapshot{Files: fixture})
		require.ErrorContains(t, err, "correlator.lookup "+reason)
		manifests := map[string]string{
			"go.mod": fixture["go.mod"], "go.sum": fixture["go.sum"],
		}
		delete(fixture, "go.mod")
		delete(fixture, "go.sum")
		got, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: fixture, Manifests: manifests})
		require.NoError(t, err)
		assert.Equal(t, OutcomeSucceededWithDiagnostics, got.Outcome)
		var diagnosed bool
		for _, diagnostic := range got.Diagnostics {
			diagnosed = diagnosed || diagnostic.Code == "missing_c4_edge" && strings.Contains(diagnostic.Message, reason)
		}
		assert.True(t, diagnosed, "%+v", got.Diagnostics)
	})
}

// TestC4HTTPClientBlockerRejectsRawBodies evaluates Goa's raw request and
// response DSL and checks the distinct reasons the shared C4 check returns.
func TestC4HTTPClientBlockerRejectsRawBodies(t *testing.T) {
	// RunDSL resets Goa's package state, so run before parallel tests and restore it.
	previousContext, previousRoot, previousTypes := eval.Context, expr.Root, expr.GeneratedResultTypes
	t.Cleanup(func() {
		eval.Context, expr.Root, expr.GeneratedResultTypes = previousContext, previousRoot, previousTypes
	})
	root := expr.RunDSL(t, func() {
		dsl.Service("correlator", func() {
			dsl.Method("raw_request", func() {
				dsl.Payload(func() {
					dsl.Attribute("query", dsl.String)
					dsl.Required("query")
				})
				dsl.HTTP(func() {
					dsl.POST("/lookup/{query}")
					dsl.SkipRequestBodyEncodeDecode()
				})
			})
			dsl.Method("raw_response", func() {
				dsl.HTTP(func() {
					dsl.GET("/lookup")
					dsl.SkipResponseBodyEncodeDecode()
					dsl.Response(dsl.StatusOK)
				})
			})
		})
	})
	service := root.API.HTTP.Service("correlator")
	require.NotNil(t, service)
	for _, tc := range []struct{ name, reason string }{
		{"raw_request", "uses a raw request body that requires a caller-supplied reader"},
		{"raw_response", "uses a raw response body that the typed client cannot decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := service.Endpoint(tc.name)
			require.NotNil(t, endpoint)
			assert.Equal(t, tc.reason, c4HTTPClientBlocker(endpoint))
		})
	}
}

// c4ClientTestOutputs stages the generated contracts and wrappers consumed by
// these client tests. The composition test supplies real business factories
// and builds the generated candidate commands on its own module.
func c4ClientTestOutputs(sources map[string][]byte) map[string][]byte {
	files := make(map[string][]byte, len(sources))
	for name, data := range sources {
		if !strings.HasPrefix(name, "services/") || strings.Contains(name, "/clients/") {
			files[name] = data
		}
	}
	return files
}

// c4HTTPConsumer runs the isolated wire client where business code calls it.
const c4HTTPConsumer = `package correlator_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"example.com/studio/services/gateway/clients/correlator"
)

func TestCaller(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/timeline" {
			if r.Header.Get("Accept") != "text/event-stream" {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, "{\"summary\":\"current\"}")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"event\":\"opened\"}\n\n")
			return
		}
		var payload struct {
			Query string
			Scope struct { Region string }
			Selector struct { Type, Value string }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if payload.Query == "unknown" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, "{\"name\":\"not_found\",\"id\":\"missing\",\"message\":\"unknown query\",\"temporary\":false,\"timeout\":false,\"fault\":false}")
			return
		}
		if payload.Query != "outage" || payload.Scope.Region != "west" || payload.Selector.Type != "text" || payload.Selector.Value != "reported" {
			t.Errorf("incorrect request: %+v", payload)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "{\"summary\":\"known issue\",\"matched\":true}")
	}))
	defer server.Close()
	client := correlator.New("http", strings.TrimPrefix(server.URL, "http://"), server.Client())
	input := correlator.LookupPayload{Query: "outage", Scope:&correlator.SearchScope{Region:"west"}}
	input.Selector.SetText("reported")
	reply, err := client.Lookup(t.Context(), &input)
	if err != nil || reply.Summary != "known issue" || reply.Matched == nil || !*reply.Matched {
		t.Fatalf("lookup = %+v, %v", reply, err)
	}
	input.Query = "unknown"
	var missing *correlator.NotFoundError
	if _, err = client.Lookup(t.Context(), &input); !errors.As(err, &missing) || missing.ID != "missing" {
		t.Fatalf("lookup error = %v", err)
	}
	stream, err := client.Timeline(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	got, err := stream.Recv()
	if err != nil || got.Event != "opened" {
		t.Fatalf("timeline event = %+v, %v", got, err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("end of timeline = %v", err)
	}
}
`
