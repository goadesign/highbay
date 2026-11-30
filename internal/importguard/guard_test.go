// These tests type-check small Go modules with realistic Studio package
// boundaries, including breaches that otherwise build successfully.
package importguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	_ "example.org/incident/gen/shared"
	_ "example.org/incident/services/intake/clients/correlator"
)
`,
		"services/intake/clients/correlator/client.go": `package correlator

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
		"intake": {"generated": ["gen/intake", "gen/shared"], "clients": ["correlator"]},
		"correlator": {"generated": [], "clients": []}
	}`))
	require.NoError(t, err)
	dir := t.TempDir()
	for name, content := range files {
		writeFixture(t, dir, name, content)
	}
	findings, err := Check(t.Context(), dir, inventory)
	require.NoError(t, err)
	assert.Empty(t, findings)

	writeFixture(t, dir, "services/intake/leak.go", `package intake

import (
	_ "example.org/incident/gen/jsonrpc/correlator/client"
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
	inventory["correlator"] = Service{Clients: []string{"missing"}}
	writeFixture(t, dir, "services/intake/clients/correlator/leak.go", `package correlator

import (
	_ "example.org/incident/design/shared"
	genrpc "example.org/incident/gen/jsonrpc/correlator/client"
)

type Alias = genrpc.Reply
type embedded struct{ genrpc.Reply }
type box[T any] struct{}
type Generic = box[genrpc.Reply]

func Callback() func() (*embedded, error) { return nil }
`)
	findings, err = Check(t.Context(), dir, inventory)
	require.NoError(t, err)
	assert.ElementsMatch(t, []Finding{
		{Package: "services/correlator/clients/missing", Message: "declared client package is missing"},
		{Package: "services/intake", Message: "imports generated package example.org/incident/gen/jsonrpc/correlator/client outside this service's contract. Use a declared client"},
		{Package: "services/intake", Message: "imports example.org/incident/services/correlator from another service. Call it through services/intake/clients"},
		{Package: "services/intake", Message: "imports example.org/incident/services/correlator/design from another service. Call it through services/intake/clients"},
		{Package: "services/intake", Message: "imports authored design package example.org/incident/services/intake/design. Runtime code uses the generated contract"},
		{Package: "services/intake/design", Message: "imports example.org/incident/services/correlator from another service. Call it through services/intake/clients"},
		{Package: "services/intake", Message: "imports goa.design/pulse/streaming directly. Use the service's generated Pulse client"},
		{Package: "services/intake/clients/correlator", Symbol: "Alias", Message: "exposes generated type example.org/incident/gen/jsonrpc/correlator/client.Reply. Define the client-facing type in this package"},
		{Package: "services/intake/clients/correlator", Symbol: "Callback", Message: "exposes generated type example.org/incident/gen/jsonrpc/correlator/client.Reply. Define the client-facing type in this package"},
		{Package: "services/intake/clients/correlator", Symbol: "Generic", Message: "exposes generated type example.org/incident/gen/jsonrpc/correlator/client.Reply. Define the client-facing type in this package"},
		{Package: "services/intake/clients/correlator", Message: "imports authored design package example.org/incident/design/shared. Runtime code uses the generated contract"},
		{Package: "services/intake/clients/undeclared", Message: "client package \"undeclared\" has no declared C4 relationship"},
		{Package: "services/intake/cmd/intake", Message: "imports authored design package example.org/incident/diagram/model. Runtime code uses the generated contract"},
	}, findings)
	for _, name := range []string{"go.mod", "go.sum", "services/intake/service.go"} {
		actual, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.Equal(t, files[name], string(actual), "Check leaves %s unchanged", name)
	}
}

// writeFixture writes one source file to the test's temporary module.
func writeFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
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
	mock, err := ExternalMock([]byte(source), "example.org/incident/"+clientPath)
	require.NoError(t, err)
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/incident\n\ngo 1.24\n")
	writeFixture(t, dir, clientPath+"/client.go", source)
	mockPath := clientPath + "/mocks/mock_gen.go"
	writeFixture(t, dir, mockPath, string(mock))
	inventory := Inventory{
		"intake": {Generated: []string{}, Clients: []string{"control"}, ExternalClients: []string{"control"}},
	}
	findings, err := Check(t.Context(), dir, inventory)
	require.NoError(t, err)
	assert.Empty(t, findings)

	edited := append(mock, []byte("\n// Local comment.\n")...)
	writeFixture(t, dir, mockPath, string(edited))
	findings, err = Check(t.Context(), dir, inventory)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	assert.Equal(t, clientPath, findings[0].Package)
	assert.Contains(t, findings[0].Message, "external client mock is outdated")
	got, err := os.ReadFile(filepath.Join(dir, mockPath))
	require.NoError(t, err)
	assert.Equal(t, edited, got)
}
