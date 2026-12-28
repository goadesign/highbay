// These tests type-check small Go modules with realistic Studio package
// boundaries, including breaches that otherwise build successfully.
package importguard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
)

// TestCheckGeneratedBoundaries verifies the import inventory against ordinary
// service code and the Go types visible to callers of its isolated client.
func TestCheckGeneratedBoundaries(t *testing.T) {
	const manifest = `module example.org/incident

go 1.24

require goa.design/pulse v0.0.0

replace goa.design/pulse => ./pulse-fixture
`
	files := map[string]string{
		"go.mod":                               manifest,
		"go.sum":                               "",
		"design/shared/types.go":               "package shared\n",
		"diagram/model/model.go":               "package model\n",
		"pulse-fixture/go.mod":                 "module goa.design/pulse\n\ngo 1.24\n",
		"pulse-fixture/streaming/stream.go":    "package streaming\n",
		"gen/intake/service.go":                "package intake\n",
		"gen/intake/completions/types.go":      "package completions\n",
		"gen/mcp_intake/mcp.go":                "package mcpintake\n",
		"gen/shared/state.go":                  "package shared\n",
		"gen/jsonrpc/correlator/client/rpc.go": "package client\ntype Reply struct{ ID string }\n",
		"services/correlator/service.go":       "package correlator\n",
		"services/correlator/design/design.go": "package design\n",
		"services/intake/design/design.go": `package design
import (
	_ "example.org/incident/design/shared"
	_ "example.org/incident/services/correlator/design"
)
`,
		"services/intake/service.go": `package intake

import (
	_ "example.org/incident/gen/intake"
	_ "example.org/incident/gen/intake/completions"
	_ "example.org/incident/gen/shared"
	_ "example.org/incident/services/intake/clients/correlator"
)
`,
		"services/intake/clients/correlator/client_gen.go": `package correlator

import genrpc "example.org/incident/gen/jsonrpc/correlator/client"

type Reply struct{ ID string }

func convert(value genrpc.Reply) Reply { return Reply{ID: value.ID} }
`,
		"services/intake/cmd/intake/main.go": `package main

import (
	_ "example.org/incident/gen/jsonrpc/correlator/client"
	_ "goa.design/pulse/streaming"
)

func main() {}
`,
	}
	inventory, err := ParseInventory([]byte(`{
		"intake": {"service_package": "gen/intake","composition":"highbay","implementation_dir":"services/intake","command_dir":"services/intake/cmd/intake", "generated": ["gen/shared"], "clients": ["correlator"]},
		"correlator": {"service_package": "gen/correlator","composition":"highbay","implementation_dir":"services/correlator","command_dir":"services/correlator/cmd/correlator", "generated": [], "clients": []}
	}`))
	require.NoError(t, err)
	dir := t.TempDir()
	for name, content := range files {
		writeFixture(t, dir, name, content)
	}
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("GOFLAGS", "-invalid-caller-flag")
	findings, err := Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, findings)

	// A candidate build must reuse the client and its dependency compiled
	// during type inspection, even when the caller supplied different flags.
	cmd := exec.CommandContext(t.Context(), "go", "build", "-x", "-mod=readonly", "./services/intake/clients/correlator")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS="+candidate.CompileGOFLAGS)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.NotContains(t, string(out), "compile -o")

	writeFixture(t, dir, "services/intake/leak.go", `package intake

import (
	_ "example.org/incident/gen/jsonrpc/correlator/client"
	_ "example.org/incident/gen/mcp_intake"
	_ "example.org/incident/services/correlator"
	_ "example.org/incident/services/correlator/design"
	_ "example.org/incident/services/intake/design"
	_ "goa.design/pulse/streaming"
)
`)
	writeFixture(t, dir, "services/intake/design/leak.go", `package design
import _ "example.org/incident/services/correlator"
`)
	writeFixture(t, dir, "services/intake/clients/undeclared/client.go", "package undeclared\n")
	writeFixture(t, dir, "services/intake/cmd/intake/leak.go", `package main
import _ "example.org/incident/diagram/model"
`)
	inventory["correlator"] = Service{
		ServiceLocation:         HighbayServiceLocation("correlator"),
		ServicePackageOwnership: ServicePackageOwnership{Clients: []string{"missing"}},
	}
	writeFixture(t, dir, "services/intake/clients/correlator/leak_gen.go", `package correlator

import (
	_ "example.org/incident/design/shared"
	genrpc "example.org/incident/gen/jsonrpc/correlator/client"
)

type Alias = genrpc.Reply
type embedded struct{ genrpc.Reply }
type box[T any] struct{}
type Generic = box[genrpc.Reply]
type LocalState struct{ last genrpc.Reply }

func Callback() func() (*embedded, error) { return nil }
`)
	findings, err = Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []Finding{
		{Package: "services/correlator/clients/missing", Message: "declared client package is missing"},
		{Package: "services/intake", File: "services/intake/leak.go", Message: "imports generated package example.org/incident/gen/jsonrpc/correlator/client outside this service's contract. Use a declared client"},
		{Package: "services/intake", File: "services/intake/leak.go", Message: "imports generated package example.org/incident/gen/mcp_intake outside this service's contract. Use a declared client"},
		{Package: "services/intake", File: "services/intake/leak.go", Message: "imports example.org/incident/services/correlator from another service. Call it through services/intake/clients"},
		{Package: "services/intake", File: "services/intake/leak.go", Message: "imports example.org/incident/services/correlator/design from another service. Call it through services/intake/clients"},
		{Package: "services/intake", File: "services/intake/leak.go", Message: "imports authored design package example.org/incident/services/intake/design. Runtime code uses the generated contract"},
		{Package: "services/intake/design", File: "services/intake/design/leak.go", Message: "imports example.org/incident/services/correlator from another service. A design can import another service's design package or a shared constants package"},
		{Package: "services/intake", File: "services/intake/leak.go", Message: "imports goa.design/pulse/streaming directly. Use the service's generated Pulse client"},
		{Package: "services/intake/clients/correlator", Symbol: "Alias", Message: "exposes generated type example.org/incident/gen/jsonrpc/correlator/client.Reply. Define the client-facing type in this package"},
		{Package: "services/intake/clients/correlator", Symbol: "Callback", Message: "exposes generated type example.org/incident/gen/jsonrpc/correlator/client.Reply. Define the client-facing type in this package"},
		{Package: "services/intake/clients/correlator", Symbol: "Generic", Message: "exposes generated type example.org/incident/gen/jsonrpc/correlator/client.Reply. Define the client-facing type in this package"},
		{Package: "services/intake/clients/correlator", File: "services/intake/clients/correlator/leak_gen.go", Message: "imports authored design package example.org/incident/design/shared. Runtime code uses the generated contract"},
		{Package: "services/intake/clients/undeclared", File: "services/intake/clients/undeclared/client.go",
			Message: "client package \"undeclared\" has no matching dependency in the architecture model. " +
				"Declare the call or how the service uses a stream or worker pool, then regenerate the service inventory."},
		{Package: "services/intake/cmd/intake", File: "services/intake/cmd/intake/leak.go", Message: "imports authored design package example.org/incident/diagram/model. Runtime code uses the generated contract"},
	}, findings)
	for _, name := range []string{"go.mod", "go.sum", "services/intake/service.go"} {
		actual, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.Equal(t, files[name], string(actual), "Check leaves %s unchanged", name)
	}
}

// TestSharedScalarContracts checks the same imports from design, runtime and
// test code. The slice and whole-system checks must agree without loading a
// compiler or running any of the imported code.
func TestSharedScalarContracts(t *testing.T) {
	t.Parallel()
	const module = "example.org/shop"
	dir := t.TempDir()
	inventory := Inventory{"cart": {ServiceLocation: HighbayServiceLocation("cart")}}
	writeFixture(t, dir, "go.mod", "module "+module+"\n\ngo 1.24\n")
	writeFixture(t, dir, "internal/size/unit.go", "package size\nconst Limit = 4 * 1024\n")
	writeFixture(t, dir, "status/values.go", `package status
type Code string
type Name = Code
const (
	Ready Code = "ready"
	Busy Name = "busy"
)
type Level uint8
const (
	Low Level = iota
	High
)
func (c Code) Known() bool {
	switch c {
	case Ready, Busy:
		return true
	default:
		return false
	}
}
`)
	writeFixture(t, dir, "status/rules.go", `package status
import text "strings"
func Pending(s string) bool { return text.HasPrefix(s, "pending-") || s == string(Busy) }
func InRange(n Level) bool { return Low <= n && n <= High }
`)
	writeFixture(t, dir, "status/rules_test.go", "package status_test\nimport _ \"net/http\"\n")
	const useStatus = "\nimport \"" + module + "/status\"\n"
	writeFixture(t, dir, "services/cart/design/design.go", "package design"+useStatus+"const Default = string(status.Ready)")
	writeFixture(t, dir, "services/cart/cart.go", "package cart"+useStatus+"func Ready(c status.Code) bool { return c.Known() }")
	writeFixture(t, dir, "services/cart/cart_test.go", "package cart_test"+useStatus+"const Expected = status.Busy")
	writeFixture(t, dir, "services/cart/limits.go", "package cart\nimport \""+module+"/internal/size\"\nconst Max = size.Limit\n")
	findings, err := CheckService(t.Context(), dir, os.Environ(), inventory, "cart", "design", nil, nil)
	require.NoError(t, err)
	require.Empty(t, findings)

	// Reinspect a new snapshot. One incompatible production file closes
	// the package even on platforms where Go would skip that file.
	writeFixture(t, dir, "status/state_plan9.go", "package status\nvar Current Code\n")
	findings, err = Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	require.Len(t, findings, 3)
	for _, f := range findings {
		assert.Equal(t, "imports module package "+module+"/status outside this service's directory and generated contract. "+
			"Keep service logic in the service that owns it. Share constants through a package that meets the shared constants rules.", f.Message)
	}
}

// TestSharedScalarExclusions keeps normal import findings for code that a
// constant declaration alone cannot make shareable.
func TestSharedScalarExclusions(t *testing.T) {
	t.Parallel()
	const module = "example.org/shop"
	const values = "package values\nconst Key = 1\n"
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module "+module+"\n\ngo 1.24\n\nrequire "+module+"/separate v1.0.0\n")
	writeFixture(t, dir, "nested/go.mod", "module example.org/nested\n")
	inventory := Inventory{
		"cart":  {ServiceLocation: HighbayServiceLocation("cart")},
		"stock": {ServiceLocation: ServiceLocation{Composition: ProjectServiceWithoutCommand, Implementation: "internal/stock"}},
	}
	var imports strings.Builder
	imports.WriteString("package cart\nimport (\n")
	var want []string
	for _, tc := range []struct{ dir, file, source string }{
		{"empty", "main.go", "package values\ntype Key string"},
		{"blank", "main.go", "package values\nconst _ = 1"},
		{"state", "main.go", values + "var local int"},
		{"body", "main.go", values + "const N = len([1]func(){func() { println(Key) }})"},
		{"tagged", "extra.go", "//go:build unusual\n\npackage values\nfunc init() {}"},
		{"imported", "extra.go", "package values\nimport _ \"net/http\""},
		{"embedded", "extra.go", "package values\nimport _ \"embed\"\n//go:embed data.txt\nvar data string"},
		{"wrongtype", "main.go", values + "type Data = []byte"},
		{"shadow", "main.go", values + "type bool string\nfunc Value(s string) bool { return bool(s) }"},
		{"nonpredicate", "main.go", values + "func Value() int { return Key }"},
		{"sideeffect", "main.go", values + "func Valid(n int) bool { println(n); return true }"},
		{"method", "main.go", values + "type ID int\nfunc (id ID) Same(n int) bool { return int(id)==n }"},
		{"helper", "main.go", values + "func Match(n int) bool { return Match(n) }"},
		{"compute", "extra.go", "package values\nimport \"strings\"\nfunc Match(s string) bool { return strings.Compare(s, \"ok\") == 0 }"},
		{"foreign", "other.s", ""},
		{"nested/sub", "", ""},
		{"internal/testdata/ids", "", ""},
		{"_private", "", ""},
		{"separate", "", ""},
		{"internal/stock", "", ""},
		{"internal/STOCK/nested", "", ""},
		{"gen/stock", "", ""},
		{"design/ids", "", ""},
		{"diagram/model", "", ""},
	} {
		writeFixture(t, dir, tc.dir+"/main.go", values)
		if tc.file != "" {
			writeFixture(t, dir, tc.dir+"/"+tc.file, tc.source)
		}
		imports.WriteString("_ \"" + module + "/" + tc.dir + "\"\n")
		want = append(want, module+"/"+tc.dir)
	}
	writeFixture(t, dir, "services/cart/cart.go", imports.String()+")\n")
	findings, err := Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	assert.Len(t, findings, len(want))
	for _, target := range want {
		assert.Condition(t, func() bool {
			for _, f := range findings {
				if strings.Contains(f.Message, target) {
					return true
				}
			}
			return false
		}, "missing import finding for %s", target)
	}
}

// TestSharedSourceInspectionErrors distinguishes an unreadable source tree
// from a readable package whose declarations do not qualify for sharing.
func TestSharedSourceInspectionErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/shop\n\ngo 1.24\n")
	for _, name := range []string{"ordinary/sub", "manifest", "source", "syntax"} {
		writeFixture(t, dir, name+"/main.go", "package values\nconst Key = 1\n")
	}
	require.NoError(t, os.Symlink("ordinary", filepath.Join(dir, "linked")))
	require.NoError(t, os.Symlink("../go.mod", filepath.Join(dir, "manifest/go.mod")))
	require.NoError(t, os.Symlink("main.go", filepath.Join(dir, "source/other.go")))
	writeFixture(t, dir, "syntax/other.go", "package values\nfunc")
	inventory := Inventory{"cart": {ServiceLocation: HighbayServiceLocation("cart")}}
	for _, tc := range []struct{ pkg, reason string }{
		{"linked/sub", "linked is a symbolic link"},
		{"manifest", "manifest/go.mod must be a regular file"},
		{"source", "source/other.go must be a regular file"},
		{"syntax", "syntax/other.go contains invalid Go syntax"},
	} {
		t.Run(tc.pkg, func(t *testing.T) {
			writeFixture(t, dir, "services/cart/cart.go", "package cart\nimport _ \"example.org/shop/"+tc.pkg+"\"")
			_, err := Check(t.Context(), dir, "design", inventory, nil, nil)
			require.ErrorContains(t, err, tc.reason)
			assert.NotContains(t, err.Error(), dir)
		})
	}
}

// TestCheckAllServiceSource includes imports that Go skips in a normal build
// and packages which a handwritten file could use to bypass the service boundary.
func TestCheckAllServiceSource(t *testing.T) {
	const module = "example.org/incident"
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":                                           "module " + module + "\n\ngo 1.24\n",
		"bridge/bridge.go":                                 "package bridge\nimport _ \"" + module + "/services/correlator\"\n",
		"services/correlator/service.go":                   "package correlator\n",
		"gen/jsonrpc/correlator/client/rpc.go":             "package client\n",
		"services/intake/service.go":                       "package intake\nimport _ \"" + module + "/bridge\"\n",
		"services/intake/service_test.go":                  "package intake_test\nimport _ \"" + module + "/services/correlator\"\n",
		"services/intake/leak_plan9.go":                    "package intake\nimport _ \"" + module + "/gen/jsonrpc/correlator/client\"\n",
		"services/intake/tagged/production.go":             "//go:build production\n\npackage tagged\nimport _ \"" + module + "/services/correlator\"\n",
		"services/intake/cmd/logic/wiring.go":              "package logic\nimport _ \"" + module + "/gen/jsonrpc/correlator/client\"\n",
		"services/intake/cmd/intake/business.go":           "package business\nimport _ \"" + module + "/gen/jsonrpc/correlator/client\"\n",
		"services/intake/clients/correlator/client_gen.go": "package correlator\n",
		"services/intake/clients/correlator/local.go":      "package correlator\n",
		"services/intake/clients/correlator/raw/raw.go":    "package raw\n",
		"services/intake/clients/group.go":                 "package clients\n",
		"services/intake/clients/external/client.go":       "package external\nimport _ \"net/http\"\ntype Client interface{}\n",
	} {
		writeFixture(t, dir, name, text)
	}
	const ext = "services/intake/clients/external"
	inventory := Inventory{
		"intake": {
			ServiceLocation: HighbayServiceLocation("intake"),
			ServicePackageOwnership: ServicePackageOwnership{
				Clients:         []string{"correlator", "external"},
				ExternalClients: []string{"external"},
			},
		},
		"correlator": {ServiceLocation: HighbayServiceLocation("correlator")},
	}
	mocks, err := ExternalMocks(t.Context(), dir, os.Environ(), inventory)
	require.NoError(t, err)
	mock := ext + "/mocks/mock_gen.go"
	writeFixture(t, dir, mock, string(mocks[mock]))
	writeFixture(t, dir, ext+"/mocks/helper.go", "package mocks\n")
	writeFixture(t, dir, ext+"/peer.go", "package external\nimport _ \""+module+"/gen/jsonrpc/correlator/client\"\n")
	findings, err := Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	for _, part := range []string{
		"bridge", "service_test.go", "leak_plan9.go", "production.go", "local.go", "clients/group.go",
		"clients/correlator/raw", "external/peer.go", "external/mocks/helper.go",
		"cmd/intake/business.go", "cmd/logic/wiring.go",
	} {
		assert.Condition(t, func() bool {
			for _, finding := range findings {
				if strings.Contains(finding.File+" "+finding.Message, part) {
					return true
				}
			}
			return false
		}, "missing source finding for %s in %+v", part, findings)
	}
}

// TestCheckExternalClientMock verifies the current interface's mock and
// preserves an edited mock so the caller can review the reported difference.
func TestCheckExternalClientMock(t *testing.T) {
	const clientPath = "services/intake/clients/control"
	const source = `package control

import "context"

type Result struct{ Release string }
type RollbackControl interface {
	Rollback(ctx context.Context, payload ...Result) (*Result, error)
}

type Client interface {
	RollbackControl
}
`
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, dir, clientPath+"/client.go", source)
	mockPath := clientPath + "/mocks/mock_gen.go"
	inventory := Inventory{
		"intake": {
			ServiceLocation: HighbayServiceLocation("intake"),
			ServicePackageOwnership: ServicePackageOwnership{
				Generated:       []string{},
				Clients:         []string{"control"},
				ExternalClients: []string{"control"},
			},
		},
	}
	mocks, err := ExternalMocks(t.Context(), dir, os.Environ(), inventory)
	require.NoError(t, err)
	mock := mocks[mockPath]
	writeFixture(t, dir, mockPath, string(mock))
	findings, err := Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, findings)

	edited := append(mock, []byte("\n// Local comment.\n")...)
	writeFixture(t, dir, mockPath, string(edited))
	findings, err = Check(t.Context(), dir, "design", inventory, nil, nil)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	assert.Equal(t, clientPath, findings[0].Package)
	assert.Contains(t, findings[0].Message, "external client mock is outdated")
	got, err := os.ReadFile(filepath.Join(dir, mockPath))
	require.NoError(t, err)
	assert.Equal(t, edited, got)
}

// TestExternalMockGenerationOnlyRequiresTheClientContract exercises the
// staged source view, which has the new generated service types and has
// never copied the candidate's embedded asset.
func TestExternalMockGenerationOnlyRequiresTheClientContract(t *testing.T) {
	const client = "services/intake/clients/control/"
	const newGateway = "example.org/incident/gen/gateway"
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":                 "module example.org/incident\n\ngo 1.24\n",
		"gen/gateway/service.go": "package gateway\ntype StartPayload struct{}\n",
		client + "client.go":     "package control\ntype Client interface{ Lookup([labelSize]byte) Result }\n",
		client + "types.go":      "package control\nconst labelSize = 12\ntype Result struct{ Release string }\n",
		client + "adapter.go": `package control

import (
	_ "embed"
	gengateway "` + newGateway + `"
)

//go:embed ca.pem
var bundle []byte

func describe(*gengateway.OpenPayload) string { return "old" }
`,
	} {
		writeFixture(t, dir, name, content)
	}
	inventory := Inventory{
		"intake": {
			ServiceLocation: HighbayServiceLocation("intake"),
			ServicePackageOwnership: ServicePackageOwnership{
				Clients:         []string{"control"},
				ExternalClients: []string{"control"},
			},
		},
	}
	mocks, err := ExternalMocks(t.Context(), dir, os.Environ(), inventory)
	require.NoError(t, err)
	assert.Contains(t, string(mocks[client+"mocks/mock_gen.go"]), "Lookup(arg0 [12]byte) owner.Result")

	writeFixture(t, dir, client+"types.go", `package control

import gengateway "`+newGateway+`"

const labelSize = 12
type Result struct{ Removed *gengateway.OpenPayload }
`)
	_, err = ExternalMocks(t.Context(), dir, os.Environ(), inventory)
	assert.ErrorContains(t, err, "undefined: gengateway.OpenPayload")
}

// TestExternalMockRefusesHiddenType rejects a legal package-internal
// signature that a mock in another package cannot implement.
func TestExternalMockRefusesHiddenType(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, dir, "services/intake/clients/control/client.go", `package control
type result struct{ Release string }
type Client interface { Rollback() result }
`)
	_, err := ExternalMocks(t.Context(), dir, os.Environ(), Inventory{
		"intake": {
			ServiceLocation: HighbayServiceLocation("intake"),
			ServicePackageOwnership: ServicePackageOwnership{
				Generated:       []string{},
				Clients:         []string{"control"},
				ExternalClients: []string{"control"},
			},
		},
	})
	assert.ErrorContains(t, err, `"result" cannot be used from mocks`)
}

// TestCheckServiceScopesClientChecksAndDetectsStaleMocks verifies CheckService:
//   - refuses unknown service keys;
//   - catches a compiling external mock whose method body drifted from the
//     generated forwarding implementation;
//   - reports "external client mock is outdated" even when an interface edit
//     causes mocks/mock_gen.go to stop compiling; and
//   - scopes client type-loading to the requested service slice.
func TestCheckServiceScopesClientChecksAndDetectsStaleMocks(t *testing.T) {
	const clientPath = "services/alpha/clients/ledger"
	const clientSrc = `package ledger

import "context"

type Client interface {
	Fetch(ctx context.Context, id string) (string, error)
}
`
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, dir, clientPath+"/client.go", clientSrc)
	writeFixture(t, dir, "services/beta/clients/other/client.go", "package other\ntype Client interface { Broken(UndefinedType) }\n")

	inventory := Inventory{
		"alpha": {
			ServiceLocation: HighbayServiceLocation("alpha"),
			ServicePackageOwnership: ServicePackageOwnership{
				Clients:         []string{"ledger"},
				ExternalClients: []string{"ledger"},
			},
		},
		"beta": {
			ServiceLocation: HighbayServiceLocation("beta"),
			ServicePackageOwnership: ServicePackageOwnership{
				Clients:         []string{"other"},
				ExternalClients: []string{"other"},
			},
		},
	}

	_, err := CheckService(t.Context(), dir, os.Environ(), inventory, "unknown", "design", nil, nil)
	require.ErrorContains(t, err, "unknown Studio service")

	// Compiling stale mock whose Fetch returns fixed values instead of forwarding.
	staleCompiling := `// Code generated by highbay; DO NOT EDIT.

package mocks

import (
	"context"
	owner "example.org/incident/services/alpha/clients/ledger"
)

type Client struct {
	FetchFunc func(arg0 context.Context, arg1 string) (string, error)
}

var _ owner.Client = (*Client)(nil)

func (c *Client) Fetch(arg0 context.Context, arg1 string) (string, error) {
	return "fixed", nil
}
`
	mockPath := clientPath + "/mocks/mock_gen.go"
	writeFixture(t, dir, mockPath, staleCompiling)

	findings, err := CheckService(t.Context(), dir, os.Environ(), inventory, "alpha", "design", nil, nil)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	assert.Equal(t, clientPath, findings[0].Package)
	assert.Contains(t, findings[0].Message, "external client mock is outdated")

	// Non-compiling stale mock (missing method after interface edit) still
	// reports the clear outdated-mock finding rather than a mocks compile error.
	writeFixture(t, dir, mockPath, "// Code generated by highbay; DO NOT EDIT.\n\npackage mocks\n\nimport owner \"example.org/incident/services/alpha/clients/ledger\"\n\ntype Client struct{}\nvar _ owner.Client = (*Client)(nil)\n")
	findings, err = CheckService(t.Context(), dir, os.Environ(), inventory, "alpha", "design", nil, nil)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "external client mock is outdated")

	// Regenerating the mock passes CheckService for alpha without loading beta's broken client.
	mocks, err := ExternalMocks(t.Context(), dir, os.Environ(), Inventory{"alpha": inventory["alpha"]})
	require.NoError(t, err)
	writeFixture(t, dir, mockPath, string(mocks[mockPath]))
	findings, err = CheckService(t.Context(), dir, os.Environ(), inventory, "alpha", "design", nil, nil)
	require.NoError(t, err)
	assert.Empty(t, findings)

	// Test-only directories must preserve findings instead of turning into
	// "no non-test Go files" load errors.
	testOnlyDir := t.TempDir()
	writeFixture(t, testOnlyDir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, testOnlyDir, "services/alpha/clients/peer/peer_test.go", "package peer_test\n")
	writeFixture(t, testOnlyDir, "services/alpha/clients/good/client_gen.go", "package good\n")
	writeFixture(t, testOnlyDir, "services/alpha/clients/good/mocks/extra_test.go", "package mocks_test\n")
	testOnlyInv := Inventory{
		"alpha": {
			ServiceLocation:         HighbayServiceLocation("alpha"),
			ServicePackageOwnership: ServicePackageOwnership{Clients: []string{"peer", "good"}},
		},
	}
	testOnlyFindings, err := CheckService(t.Context(), testOnlyDir, os.Environ(), testOnlyInv, "alpha", "design", nil, nil)
	require.NoError(t, err)
	assert.Contains(t, testOnlyFindings, Finding{
		Package: "services/alpha/clients/peer",
		Message: "declared client package is missing",
	})
	assert.Contains(t, testOnlyFindings, Finding{
		Package: "services/alpha/clients/good/mocks",
		File:    "services/alpha/clients/good/mocks/extra_test.go",
		Message: "mocks/ allows only mock_gen.go. Move custom test code to the calling service outside clients/.",
	})

	// Direct symlink defenses: symlinked go.mod, services/, client directory,
	// and a lexically-later symlink beside an earlier .go file are all rejected.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("module example.org/outside\n\ngo 1.24\n"), 0o600))

	symGoModDir := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(symGoModDir, "go.mod")))
	_, err = CheckService(t.Context(), symGoModDir, os.Environ(), Inventory{"alpha": {ServiceLocation: HighbayServiceLocation("alpha")}}, "alpha", "design", nil, nil)
	require.ErrorContains(t, err, "symbolic link")

	symServicesDir := t.TempDir()
	writeFixture(t, symServicesDir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(symServicesDir, "services")))
	_, err = CheckService(t.Context(), symServicesDir, os.Environ(), Inventory{"alpha": {ServiceLocation: HighbayServiceLocation("alpha")}}, "alpha", "design", nil, nil)
	require.ErrorContains(t, err, "symbolic link")

	symClientDir := t.TempDir()
	writeFixture(t, symClientDir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	require.NoError(t, os.MkdirAll(filepath.Join(symClientDir, "services/alpha/clients"), 0o750))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(symClientDir, "services/alpha/clients/ledger")))
	_, err = CheckService(t.Context(), symClientDir, os.Environ(), Inventory{
		"alpha": {
			ServiceLocation:         HighbayServiceLocation("alpha"),
			ServicePackageOwnership: ServicePackageOwnership{Clients: []string{"ledger"}},
		},
	}, "alpha", "design", nil, nil)
	require.ErrorContains(t, err, "symbolic link")

	symLateFileDir := t.TempDir()
	writeFixture(t, symLateFileDir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, symLateFileDir, "services/alpha/clients/ledger/a.go", "package ledger\ntype Client interface{}\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(symLateFileDir, "services/alpha/clients/ledger/z_link.go")))
	root, openErr := os.OpenRoot(symLateFileDir)
	require.NoError(t, openErr)
	defer func() { assert.NoError(t, root.Close()) }()
	_, err = dirHasGoFilesInRoot(root, newSymlinkChecker(t.Context(), root), "services/alpha/clients/ledger")
	require.ErrorContains(t, err, "symbolic link")

	// Pre-existing relative in-root fixture links inside services/ and client
	// directories and dotfile skill directory links stay allowed, while in-root
	// .go/.sx links, dot-prefixed Go-directory links, nested escapes, dangling
	// parent bounces, .git targets, reserved Go directories, out-of-root links
	// (with identical errors so no host existence oracle leaks), absolute links,
	// symlink loops, and canceled contexts are rejected.
	compatDir := t.TempDir()
	writeFixture(t, compatDir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, compatDir, "services/alpha/service.go", "package alpha\n")
	writeFixture(t, compatDir, "services/alpha/fixture_target.txt", "hello\n")
	require.NoError(t, os.Symlink("fixture_target.txt", filepath.Join(compatDir, "services/alpha/fixture_link.txt")))
	writeFixture(t, compatDir, "services/alpha/clients/ledger/client_gen.go", "package ledger\n\ntype Client interface{ Ping() error }\n")
	writeFixture(t, compatDir, "services/alpha/clients/ledger/sample.json", "{}\n")
	require.NoError(t, os.Symlink("sample.json", filepath.Join(compatDir, "services/alpha/clients/ledger/sample_link.json")))
	writeFixture(t, compatDir, ".agents/skills/demo/SKILL.md", "# Demo\n")
	require.NoError(t, os.MkdirAll(filepath.Join(compatDir, ".claude/skills"), 0o750))
	require.NoError(t, os.Symlink("../../.agents/skills/demo", filepath.Join(compatDir, ".claude/skills/demo")))
	compatRoot, err := os.OpenRoot(compatDir)
	require.NoError(t, err)
	defer func() { assert.NoError(t, compatRoot.Close()) }()
	require.NoError(t, CheckSymlinks(t.Context(), compatRoot))
	compatFindings, err := CheckService(t.Context(), compatDir, os.Environ(), Inventory{
		"alpha": {
			ServiceLocation: HighbayServiceLocation("alpha"),
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/alpha", Generated: []string{},
				Clients: []string{"ledger"},
			},
		},
	}, "alpha", "design", nil, nil)
	require.NoError(t, err)
	assert.Empty(t, compatFindings)

	// Defense-in-depth: design/, diagram/, services/, and gen/ imports with
	// leading-dot or ignored segments are rejected by source_imports.go.
	dotDesignDir := t.TempDir()
	writeFixture(t, dotDesignDir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, dotDesignDir, "services/alpha/design/design.go",
		"package design\nimport (\n\t_ \"example.org/incident/design/.evil\"\n\t_ \"example.org/incident/services/.evil/design\"\n)\n")
	writeFixture(t, dotDesignDir, "services/alpha/service.go",
		"package alpha\nimport _ \"example.org/incident/gen/alpha/.evil\"\n")
	dotFindings, err := CheckService(t.Context(), dotDesignDir, os.Environ(), Inventory{
		"alpha": {
			ServiceLocation: HighbayServiceLocation("alpha"),
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/alpha", Generated: []string{},
				Clients: []string{},
			},
		},
	}, "alpha", "design", nil, nil)
	require.NoError(t, err)
	require.Len(t, dotFindings, 3)
	for _, f := range dotFindings {
		assert.Contains(t, f.Message, "from a fixture or ignored directory")
	}

	// Rejected symlink categories inside compatRoot.
	writeFixture(t, compatDir, "services/beta/service.go", "package beta\n")
	checker := newSymlinkChecker(t.Context(), compatRoot)

	// In-root .go and .sx build-input symlinks.
	require.NoError(t, os.Symlink("service.go", filepath.Join(compatDir, "services/alpha/dup.go")))
	require.ErrorContains(t, checker.validate("services/alpha/dup.go"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/dup.go")))

	require.NoError(t, os.Symlink("fixture_target.txt", filepath.Join(compatDir, "services/alpha/asm.sx")))
	require.ErrorContains(t, checker.validate("services/alpha/asm.sx"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/asm.sx")))

	// Non-dot and dot-prefixed directory symlinks exposing Go sources (HIGH-1).
	require.NoError(t, os.Symlink("../beta", filepath.Join(compatDir, "services/alpha/beta_alias")))
	require.ErrorContains(t, checker.validate("services/alpha/beta_alias"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/beta_alias")))

	require.NoError(t, os.MkdirAll(filepath.Join(compatDir, "design"), 0o750))
	require.NoError(t, os.Symlink("../services/beta", filepath.Join(compatDir, "design/.evil")))
	require.ErrorContains(t, checker.validate("design/.evil"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "design/.evil")))

	// Nested out-of-root escape inside a dotfile skill directory (HIGH-1).
	writeFixture(t, compatDir, ".agents/skills/bad/SKILL.md", "# Bad\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(compatDir, ".agents/skills/bad/escape.txt")))
	require.NoError(t, os.Symlink("../../.agents/skills/bad", filepath.Join(compatDir, ".claude/skills/bad")))
	require.ErrorContains(t, checker.validate(".claude/skills/bad"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, ".claude/skills/bad")))
	require.NoError(t, os.RemoveAll(filepath.Join(compatDir, ".agents/skills/bad")))

	// Out-of-root links yield the same escape error regardless of whether the
	// host target is an existing file or nonexistent path (no host oracle, HIGH-2).
	require.NoError(t, os.Symlink(outside, filepath.Join(compatDir, "services/alpha/abs.txt")))
	require.ErrorContains(t, checker.validate("services/alpha/abs.txt"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/abs.txt")))

	relOutside, err := filepath.Rel(filepath.Join(compatDir, "services/alpha"), outside)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(relOutside+"/child", filepath.Join(compatDir, "services/alpha/probe_existing.txt")))
	require.NoError(t, os.Symlink("../../../../../../nonexistent_highbay_probe/child", filepath.Join(compatDir, "services/alpha/probe_missing.txt")))
	errExisting := checker.validate("services/alpha/probe_existing.txt")
	errMissing := checker.validate("services/alpha/probe_missing.txt")
	require.ErrorContains(t, errExisting, "escapes the module root")
	require.ErrorContains(t, errMissing, "escapes the module root")
	_, existingSuffix, ok := strings.Cut(errExisting.Error(), ": ")
	require.True(t, ok)
	_, missingSuffix, ok := strings.Cut(errMissing.Error(), ": ")
	require.True(t, ok)
	assert.Equal(t, existingSuffix, missingSuffix, "escaping symlinks must not leak host file existence or type")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/probe_existing.txt")))
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/probe_missing.txt")))

	// Dangling bouncing symlink past root and back (HIGH-2).
	require.NoError(t, os.Symlink("missing/../../../../src/services/alpha/fixture_target.txt", filepath.Join(compatDir, "services/alpha/bounce.txt")))
	require.ErrorContains(t, checker.validate("services/alpha/bounce.txt"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/bounce.txt")))

	// Symlink targeting .git and dangling symlink at reserved client/cmd paths (MEDIUM-4).
	require.NoError(t, os.MkdirAll(filepath.Join(compatDir, ".git"), 0o750))
	require.NoError(t, os.Symlink("../../.git", filepath.Join(compatDir, "services/alpha/repo")))
	require.ErrorContains(t, checker.validate("services/alpha/repo"), ".git")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/repo")))
	require.NoError(t, os.RemoveAll(filepath.Join(compatDir, ".git")))

	require.NoError(t, os.Symlink("missing_dir", filepath.Join(compatDir, "services/alpha/cmd")))
	require.ErrorContains(t, checker.validate("services/alpha/cmd"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/cmd")))

	require.NoError(t, os.Symlink("missing_dir", filepath.Join(compatDir, "services/alpha/clients/ledger/mocks")))
	require.ErrorContains(t, checker.validate("services/alpha/clients/ledger/mocks"), "symbolic link")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/clients/ledger/mocks")))

	// Symlink named .git, symlink traversing .git/.., trailing slash on regular
	// file, and oversized dangling expansion chain (MEDIUM-1 / LOW-1 / LOW-2).
	require.NoError(t, os.Symlink("fixture_target.txt", filepath.Join(compatDir, "services/alpha/.git")))
	require.ErrorContains(t, checker.validate("services/alpha/.git"), ".git")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/.git")))

	require.NoError(t, os.MkdirAll(filepath.Join(compatDir, ".git/objects"), 0o750))
	require.NoError(t, os.Symlink("../../.git/objects/../../services/alpha/fixture_target.txt", filepath.Join(compatDir, "services/alpha/via_git")))
	require.ErrorContains(t, checker.validate("services/alpha/via_git"), ".git")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/via_git")))
	require.NoError(t, os.RemoveAll(filepath.Join(compatDir, ".git")))

	require.NoError(t, os.Symlink("fixture_target.txt/", filepath.Join(compatDir, "services/alpha/file_slash")))
	require.ErrorContains(t, checker.validate("services/alpha/file_slash"), "cannot be resolved")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/file_slash")))

	longSuffix := strings.Repeat("/x", 300)
	require.NoError(t, os.Symlink("missing", filepath.Join(compatDir, "services/alpha/exp_0")))
	for i := 1; i <= 10; i++ {
		prev := filepath.Join("exp_" + string(rune('0'+i-1)))
		if i == 10 {
			prev = "exp_9"
		}
		name := "exp_" + string(rune('0'+i))
		if i == 10 {
			name = "exp_10"
		}
		require.NoError(t, os.Symlink(prev+longSuffix, filepath.Join(compatDir, "services/alpha", name)))
	}
	require.ErrorContains(t, checker.validate("services/alpha/exp_10"), "maximum resolution length")
	for i := 0; i <= 10; i++ {
		name := "exp_" + string(rune('0'+i))
		if i == 10 {
			name = "exp_10"
		}
		require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha", name)))
	}

	// Symlink loop and canceled context.
	require.NoError(t, os.Symlink("loop_b", filepath.Join(compatDir, "services/alpha/loop_a")))
	require.NoError(t, os.Symlink("loop_a", filepath.Join(compatDir, "services/alpha/loop_b")))
	require.ErrorContains(t, checker.validate("services/alpha/loop_a"), "loop")
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/loop_a")))
	require.NoError(t, os.Remove(filepath.Join(compatDir, "services/alpha/loop_b")))

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, CheckSymlinks(canceledCtx, compatRoot), context.Canceled)
}

// writeFixture writes one source file to the test's temporary module.
func writeFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
}
