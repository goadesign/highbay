package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
)

// completeSourcesGoa is the first goa.design/goa/v3 with
// generator.CompleteSources.
const completeSourcesGoa = testmodule.CompleteSourcesGoaVersion

// preCompleteSourcesGoa is the oldest Goa version the evaluator can use with
// its Goa-AI minimum, before Goa added generator.CompleteSources.
const preCompleteSourcesGoa = testmodule.MinimumGoaAIGoaVersion

// genDesign is a small design highbay gen regenerates.
const genDesign = `package design

import . "goa.design/goa/v3/dsl"

var _ = Service("orders", func() {
	Method("get_order", func() {
		Payload(String)
		Result(String)
		HTTP(func() { GET("/orders/{id}") })
	})
})
`

func TestGenPublishesGenAndLeavesNothingBehind(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	design := genDesign + "\nvar _ = API(\"orders\", func() { Title(\"Orders\") })\n"
	dir := writeModule(t, testmodule.Snapshot(t, completeSourcesGoa, design))
	layout(t, dir, map[string]string{
		"api/alternate/design.go": `package alternate
import . "goa.design/goa/v3/dsl"
var _ = API("alternate", func() {})
var _ = Service("alternate", func() { Method("ping", func() { Result(String) }) })
`,
		"gen/NOTES.md":          "mine\n",
		"gen/orders/extra/data": "project\x00bytes",
		"gen/stale/keep":        "another generator\n",
	})
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	_, publishErr := genpublish.Publish(t.Context(), root, map[string][]byte{
		"gen/stale/old.go": []byte("package stale\n"),
	})
	require.NoError(t, root.Close())
	require.NoError(t, publishErr)

	var stdout, stderr bytes.Buffer
	require.NoError(t, runGen([]string{"-dir", dir}, &stdout, &stderr))
	assert.Empty(t, stderr.String(), "successful publication does not emit warnings")
	assert.Contains(t, stdout.String(), "gen/ updated")
	assert.Contains(t, stdout.String(), "removed: 1\n  gen/stale/old.go")
	notice := strings.Index(stdout.String(), "highbay gen did not build the whole application against the new gen/")
	next := strings.Index(stdout.String(), "Next: highbay preview")
	assert.True(t, notice >= 0 && notice < next, "the success output says generation did not build the whole application, before its next step")
	got := files(t, dir, "gen")
	assert.Contains(t, got["gen/orders/service.go"], "$ highbay gen")
	assert.NotContains(t, got, "gen/alternate/service.go")
	assert.Contains(t, got, "gen/goa.json")
	assert.Equal(t, "mine\n", got["gen/NOTES.md"], "a top-level user file is kept")
	assert.Equal(t, "project\x00bytes", got["gen/orders/extra/data"])
	assert.Equal(t, "another generator\n", got["gen/stale/keep"])
	assert.Contains(t, got, genpublish.OutputsPath)
	assert.NotContains(t, got, "gen/stale/old.go")
	assertNothingLeft(t, dir, tmp)
}

// TestGenPublishesOpenAPIFromNonstandardEntry checks that generation reads
// a working-tree edit to the Goa entry and preserves the neighboring package.
func TestGenPublishesOpenAPIFromNonstandardEntry(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	const entry = "api/public/design.go"
	const metadata = "api/public/metadata.go"
	const overview = "api/public/overview.txt"
	const neighbor = "api/private/doc.go"
	const doc = "design/doc.go"
	const nestedMod = "tools/go.mod"
	const nestedDesign = "tools/design/design.go"
	const api = `package public

import (
	_ "embed"
	. "goa.design/goa/v3/dsl"
)

//go:embed overview.txt
var overview string

var _ = API("orders", func() {
	Title("Public orders")
	Description(overview)
})
`
	dir := writeModule(t, testmodule.Module(t, "example.com/orders", completeSourcesGoa, map[string]string{
		entry:        strings.Replace(genDesign, "package design", "package public", 1),
		metadata:     api,
		overview:     "Orders can be read by ID.",
		neighbor:     "package private\n\nconst Title = \"Private orders\"\n",
		doc:          "// Package design contains project design notes.\npackage design\n",
		nestedMod:    "module example.com/tools\n",
		nestedDesign: "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"tools\", func(){})\n",
	}))
	runTestGit(t, dir, "init", "-q", "-b", "main")
	runTestGit(t, dir, "add", "--", "go.mod", "go.sum", entry, metadata, overview, neighbor, doc, nestedMod, nestedDesign)
	runTestGit(t, dir, "commit", "-q", "-m", "Define orders in the public API package")
	edited := strings.Replace(api, "Public orders", "Edited public orders", 1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, metadata), []byte(edited), 0o600))

	var stderr bytes.Buffer
	require.NoError(t, runGen([]string{"-dir", dir}, io.Discard, &stderr), "%s", stderr.String())
	raw, err := os.ReadFile(filepath.Join(dir, "gen", "http", "openapi3.json"))
	require.NoError(t, err)
	var spec struct {
		Info struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"info"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))
	assert.Equal(t, "Edited public orders", spec.Info.Title)
	assert.Equal(t, "Orders can be read by ID.", spec.Info.Description)
	assert.Equal(t, " M "+metadata+"\n", runTestGit(t, dir, "status", "--porcelain=v1", "--", "api", "design", "tools"))
}

func TestGenRefusesAnInvalidDesignAndChangesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite (go test without -short) covers it")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	snapshot := testmodule.FixtureManifests(t, "../../internal/testmodule/testdata/evaluator-minimum")
	snapshot["design/design.go"] = genDesign + "\nvar _ = undefinedInDesign\n"
	require.Contains(t, snapshot["go.mod"], "goa.design/goa/v3 "+preCompleteSourcesGoa)
	dir := writeModule(t, snapshot)
	layout(t, dir, map[string]string{"gen/orders/service.go": "old\n"})

	err := runGen([]string{"-dir", dir}, io.Discard, io.Discard)
	require.ErrorContains(t, err, "undefinedInDesign")
	assert.Equal(t, map[string]string{"gen/orders/service.go": "old\n"}, files(t, dir, "gen"))
	assertNothingLeft(t, dir, tmp)
}

// writeModule writes a module snapshot to a new directory and returns it.
func writeModule(t *testing.T, snapshot map[string]string) string {
	t.Helper()
	isolateLocalWork(t)
	dir := t.TempDir()
	layout(t, dir, snapshot)
	return dir
}

// assertNothingLeft checks that no staging directory is left in the module
// and no evaluator workspace in tmp.
func assertNothingLeft(t *testing.T, dir, tmp string) {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(dir, ".highbay-gen-*"))
	require.NoError(t, err)
	assert.Empty(t, stages, "no staging directory is left")
	workspaces, err := filepath.Glob(filepath.Join(tmp, "highbay-designeval-*"))
	require.NoError(t, err)
	assert.Empty(t, workspaces, "the evaluator's workspace is removed")
	_, err = os.Stat(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
}
