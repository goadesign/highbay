package genpublish

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/importguard"
)

// TestPublishReportsWrittenFilesAndChanges checks the facts returned to CLI
// and MCP callers, including unchanged generated files and the root guide.
func TestPublishReportsWrittenFilesAndChanges(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{
		"go.mod": "module example.com/shop\n", "go.sum": "untouched\n",
		"gen/orders/service.go": "old\n",
		"gen/NOTES.md":          "mine\n", "gen/goa.json": "{\"goa_version\": \"test\"}\n",
		quickstartGuide: goaAgentTitle + "\n" + goaAgentGuide + "\n",
	})
	_, err := Publish(t.Context(), root, map[string][]byte{
		"gen/stale/old.go": []byte("old\n"),
	})
	require.NoError(t, err)
	generated := maps.Clone(generatedFiles)
	generated[quickstartGuide] = []byte("new guide\n")
	wantInput := maps.Clone(generated)
	result, err := Publish(t.Context(), root, generated)
	require.NoError(t, err)
	assert.Equal(t, []string{quickstartGuide, "gen/goa.json", "gen/orders/service.go"}, result.WrittenFiles)
	assert.Equal(t, []string{ManifestPath}, result.Added)
	assert.Equal(t, []string{OutputsPath, "gen/orders/service.go"}, result.Changed)
	assert.Equal(t, []string{"gen/stale/old.go"}, result.Removed)
	assert.Empty(t, result.Warnings)
	assert.Equal(t, wantInput, generated, "the caller retains the complete generated output")
	assert.Equal(t, map[string]string{
		"go.mod": "module example.com/shop\n", "go.sum": "untouched\n",
		"gen/orders/service.go": "package orders\n", "gen/NOTES.md": "mine\n",
		"gen/goa.json": "{\"goa_version\": \"test\"}\n", quickstartGuide: markdownMarker + "new guide\n",
		OutputsPath:  generatedRecord,
		ManifestPath: `{"AGENTS_QUICKSTART.md":""}` + "\n",
	}, files(t, dir, "."))
}

// TestPublishRejectsInvalidOutputBeforeWriting keeps every existing file when
// one generated path is outside the permitted output or cannot be staged.
func TestPublishRejectsInvalidOutputBeforeWriting(t *testing.T) {
	for _, name := range []string{
		"go.mod", "go.sum", "outside.go", "../escape.go", "/gen/a.go", "gen",
		"gen/", "gen/../a.go", "gen/a/../b.go", "gen//a.go", "gen/a\x00.go",
	} {
		t.Run(name, func(t *testing.T) {
			dir, root := moduleRoot(t)
			before := map[string]string{
				"gen/orders/service.go": "old\n", quickstartGuide: "old guide\n",
				"go.mod": "module example.com/shop\n", "go.sum": "untouched\n",
			}
			layout(t, dir, before)
			generated := maps.Clone(generatedFiles)
			generated[quickstartGuide] = []byte("new guide\n")
			generated[name] = []byte("invalid\n")
			result, err := Publish(t.Context(), root, generated)
			require.Error(t, err)
			assert.Empty(t, result.WrittenFiles)
			assert.Equal(t, before, files(t, dir, "."))
			assert.Empty(t, leftoverStages(root))
		})
	}
}

// TestPublishRejectsInvalidManifestBeforeWriting protects the existing tree
// when a record is not a file map or cannot prove command ownership.
func TestPublishRejectsInvalidManifestBeforeWriting(t *testing.T) {
	for _, test := range []struct {
		name, record, content, message string
	}{
		{"array instead of file map", ManifestPath, `[]`, "cannot unmarshal array"},
		{"generated file in side recovery", PendingManifestPath, `{"gen/shop/clients/orders/client_gen.go":""}`, "unmanaged file"},
		{"published command without digest", ManifestPath, `{"services/orders/cmd/orders/main.go":""}`, "invalid command digest"},
		{"pending command without digest", PendingManifestPath, `{"services/orders/dependencies_gen.go":""}`, "invalid command digest"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, root := moduleRoot(t)
			before := map[string]string{"gen/orders/service.go": "old\n", test.record: test.content}
			layout(t, dir, before)

			result, err := Publish(t.Context(), root, generatedFiles)
			assert.ErrorContains(t, err, test.message)
			assert.Empty(t, result.WrittenFiles)
			assert.Equal(t, before, files(t, dir, "."))
		})
	}
}

// TestPublishCancellationLeavesGenUntouched checks that cancellation prevents
// the exchange even after all generated files can be staged successfully.
func TestPublishCancellationLeavesGenUntouched(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{"gen/orders/service.go": "old\n"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := Publish(ctx, root, generatedFiles)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, result.WrittenFiles)
	assert.Equal(t, map[string]string{"gen/orders/service.go": "old\n"}, files(t, dir, "."))
	assert.Empty(t, leftoverStages(root))
}

// TestPublishExchangeFailureLeavesGenUntouched checks that the public call
// removes its unpublished stage and reports the exchange error to its caller.
func TestPublishExchangeFailureLeavesGenUntouched(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{"gen/orders/service.go": "old\n"})
	exchangeNames = func(int, string, int, string) error { return syscall.EIO }
	t.Cleanup(func() { exchangeNames = defaultExchangeNames })
	result, err := Publish(t.Context(), root, generatedFiles)
	require.ErrorIs(t, err, syscall.EIO)
	assert.Empty(t, result.WrittenFiles)
	assert.Equal(t, map[string]string{"gen/orders/service.go": "old\n"}, files(t, dir, "."))
}

// TestPublishRefusesHandwrittenSideOutput preserves both the handwritten
// guide and the last usable generated tree.
func TestPublishRefusesHandwrittenSideOutput(t *testing.T) {
	dir, root := moduleRoot(t)
	before := map[string]string{quickstartGuide: "the author's guide\n", "gen/orders/service.go": "old\n"}
	layout(t, dir, before)
	generated := maps.Clone(generatedFiles)
	generated[quickstartGuide] = []byte("guide\n")
	_, err := Publish(t.Context(), root, generated)
	require.ErrorContains(t, err, "without Highbay generation provenance")
	assert.Equal(t, before, files(t, dir, "."))
}

// TestPublishCleanupFailureIsAWarning checks success after another process
// renames the held stage and replaces its old name immediately after exchange.
func TestPublishCleanupFailureIsAWarning(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{"gen/orders/service.go": "old\n"})
	exchangeNames = func(fromfd int, from string, tofd int, to string) error {
		if err := defaultExchangeNames(fromfd, from, tofd, to); err != nil {
			return err
		}
		stages := leftoverStages(root)
		require.Len(t, stages, 1)
		require.NoError(t, root.Rename(stages[0], ".moved-stage"))
		layout(t, dir, map[string]string{stages[0] + "/keep.txt": "theirs\n"})
		return nil
	}
	t.Cleanup(func() { exchangeNames = defaultExchangeNames })
	result, err := Publish(t.Context(), root, generatedFiles)
	require.NoError(t, err)
	assert.Equal(t, []string{"gen/goa.json", "gen/orders/service.go"}, result.WrittenFiles)
	require.Len(t, result.Warnings, 1)
	assert.Contains(t, result.Warnings[0], "no longer names the staging directory")
	assert.Equal(t, "package orders\n", files(t, dir, "gen")["gen/orders/service.go"])
	assert.Empty(t, files(t, dir, ".moved-stage"), "the held directory's old gen/ was removed")
	stages := leftoverStages(root)
	require.Len(t, stages, 1)
	keep, err := root.ReadFile(stages[0] + "/keep.txt")
	require.NoError(t, err)
	assert.Equal(t, "theirs\n", string(keep))
}

// TestPublishExchangeHandleCloseFailureIsAWarning checks that a descriptor
// close error after the exchange cannot make a successful publication fail.
func TestPublishExchangeHandleCloseFailureIsAWarning(t *testing.T) {
	dir, root := moduleRoot(t)
	noReplace = func(fromfd int, from string, tofd int, to string) error {
		if err := defaultNoReplace(fromfd, from, tofd, to); err != nil {
			return err
		}
		// Close the exchange's temporary handle before exchange closes it.
		// Its held stage handle remains open for reporting and cleanup.
		require.NoError(t, unix.Close(fromfd))
		return nil
	}
	t.Cleanup(func() { noReplace = defaultNoReplace })
	result, err := Publish(t.Context(), root, generatedFiles)
	require.NoError(t, err)
	require.Len(t, result.Warnings, 1)
	assert.Contains(t, result.Warnings[0], "gen/ was updated; closing exchange directory handles failed:")
	assert.Equal(t, "package orders\n", files(t, dir, "gen")["gen/orders/service.go"])
	assert.Empty(t, leftoverStages(root))
}

// TestPublishLeavesEarlierStagesAlone warns about earlier interrupted work
// without reading or deleting its files.
func TestPublishLeavesEarlierStagesAlone(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{".highbay-gen-earlier/gen/keep.txt": "keep\n"})
	result, err := Publish(t.Context(), root, generatedFiles)
	require.NoError(t, err)
	require.Len(t, result.Warnings, 1)
	assert.Contains(t, result.Warnings[0], ".highbay-gen-earlier")
	got, err := os.ReadFile(filepath.Join(dir, ".highbay-gen-earlier/gen/keep.txt"))
	require.NoError(t, err)
	assert.Equal(t, "keep\n", string(got))
}

// TestPublishRecoversSideOutputsAfterGenExchange starts with the disk state
// left by a crash after gen and one wrapper were written, before commit of
// the new manifest. A later generation prunes both recorded stale wrappers.
func TestPublishRecoversSideOutputsAfterGenExchange(t *testing.T) {
	dir, root := moduleRoot(t)
	const old = "services/orders/clients/old/client_gen.go"
	const partial = "services/orders/clients/partial/client_gen.go"
	layout(t, dir, map[string]string{
		"gen/orders/service.go":                 "interrupted\n",
		"gen/orders/extra/data":                 "project\n",
		"gen/goa.json":                          string(generatedFiles["gen/goa.json"]),
		OutputsPath:                             generatedRecord,
		PendingManifestPath:                     `{"` + old + `":"","` + partial + `":""}` + "\n",
		old:                                     goMarker + "package old\n",
		partial:                                 goMarker + "package partial\n",
		"services/orders/clients/old/client.go": "package old\n",
	})
	require.NoError(t, root.Chmod("gen/orders/extra", 0o700))
	next := maps.Clone(generatedFiles)
	delete(next, "gen/goa.json")
	_, err := Publish(t.Context(), root, next)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "gen/goa.json"))
	assert.Equal(t, "project\n", files(t, dir, "gen")["gen/orders/extra/data"])
	private, err := root.Stat("gen/orders/extra")
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), private.Mode().Perm())
	assert.NoFileExists(t, filepath.Join(dir, old))
	assert.NoFileExists(t, filepath.Join(dir, partial))
	assert.NoFileExists(t, filepath.Join(dir, PendingManifestPath))
	assert.NoFileExists(t, filepath.Join(dir, ManifestPath))
	assert.FileExists(t, filepath.Join(dir, "services/orders/clients/old/client.go"))
	assert.Equal(t, "package orders\n", files(t, dir, "gen")["gen/orders/service.go"])
}

// TestPublishPreservesReplacementsAtObsoletePaths verifies that an obsolete
// generated path is no longer owned when its current entry is a link or folder.
func TestPublishPreservesReplacementsAtObsoletePaths(t *testing.T) {
	dir, root := moduleRoot(t)
	const linked = "services/orders/clients/old/client_gen.go"
	layout(t, dir, map[string]string{
		ManifestPath:   `{"` + linked + `":"","` + quickstartGuide + `":""}` + "\n",
		"mine/README":  "my guide\n",
		"mine/side.go": goMarker + "package mine\n",
	})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(linked)), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "mine/side.go"), filepath.Join(dir, linked)))
	require.NoError(t, os.Mkdir(filepath.Join(dir, quickstartGuide), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, quickstartGuide, "README"), []byte("my guide\n"), 0o644))

	_, err := Publish(t.Context(), root, generatedFiles)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, ManifestPath))
	assert.NoFileExists(t, filepath.Join(dir, PendingManifestPath))
	assert.FileExists(t, filepath.Join(dir, linked))
	assert.FileExists(t, filepath.Join(dir, "mine/side.go"))
	assert.FileExists(t, filepath.Join(dir, quickstartGuide, "README"))
}

// TestPublishExternalClientScaffoldOnlyCreates preserves an authored client
// when an editor wins before publication and when its C4 edge is removed.
func TestPublishExternalClientScaffoldOnlyCreates(t *testing.T) {
	dir, root := moduleRoot(t)
	const (
		client = "services/orders/clients/payments/client.go"
		mock   = "services/orders/clients/payments/mocks/mock_gen.go"
	)
	output := maps.Clone(generatedFiles)
	output[client] = []byte("package payments\n")
	output[mock] = []byte("package mocks\n")
	result, err := Publish(t.Context(), root, output)
	require.NoError(t, err)
	assert.Contains(t, result.WrittenFiles, client)
	assert.Equal(t, "package payments\n", files(t, dir, ".")[client])

	const edited = "package payments\n\n// My client implementation.\n"
	require.NoError(t, root.WriteFile(client, []byte(edited), 0o600))
	before := files(t, dir, ".")
	_, err = Publish(t.Context(), root, output)
	require.ErrorIs(t, err, unix.EEXIST)
	assert.Equal(t, before, files(t, dir, "."), "a competing edit leaves the generated tree alone")

	_, err = Publish(t.Context(), root, generatedFiles)
	require.NoError(t, err)
	after := files(t, dir, ".")
	assert.Equal(t, edited, after[client])
	assert.NotContains(t, after, mock)
}

// TestPublishExternalMocks verifies that PublishExternalMocks updates only
// generated services/<svc>/clients/<ext>/mocks/mock_gen.go files without
// touching gen/ or gen/highbay_manifest.json, rejects non-mock paths, and
// refuses to overwrite a handwritten mock lacking Highbay provenance.
func TestPublishExternalMocks(t *testing.T) {
	dir, root := moduleRoot(t)
	const mock = "apps/orders/clients/payments/mocks/mock_gen.go"
	service := importguard.Service{
		ServiceLocation:         importguard.ServiceLocation{Implementation: "apps/orders"},
		ServicePackageOwnership: importguard.ServicePackageOwnership{ExternalClients: []string{"payments"}},
	}
	publishMocks := func(ctx context.Context, mocks map[string][]byte) (Result, error) {
		return PublishExternalMocks(ctx, root, service, mocks)
	}
	initial := maps.Clone(generatedFiles)
	initial[importguard.InventoryPath] = []byte(`{"orders":{
		"service_package":"gen/orders","composition":"project",
		"implementation_dir":"apps/orders","command_dir":"cmd/orders",
		"generated":[],"clients":["payments"],"external_clients":["payments"]
	}}`)
	initial[mock] = []byte("package mocks\n\n// v1\n")
	_, err := Publish(t.Context(), root, initial)
	require.NoError(t, err)
	beforeAll := files(t, dir, ".")

	// 1. Updating a generated mock leaves gen/ and gen/highbay_manifest.json untouched.
	res, err := publishMocks(t.Context(), map[string][]byte{
		mock: []byte("package mocks\n\n// v2\n"),
	})
	require.NoError(t, err)
	assert.Equal(t, []string{mock}, res.WrittenFiles)
	afterAll := files(t, dir, ".")
	assert.Equal(t, goMarker+"package mocks\n\n// v2\n", afterAll[mock])
	assert.Equal(t, beforeAll[ManifestPath], afterAll[ManifestPath])
	assert.Equal(t, beforeAll[OutputsPath], afterAll[OutputsPath])
	assert.Equal(t, beforeAll["gen/orders/service.go"], afterAll["gen/orders/service.go"])

	// 2. Non-mock paths are rejected before touching disk.
	_, err = publishMocks(t.Context(), map[string][]byte{
		"gen/service.go": []byte("package gen\n"),
	})
	require.ErrorContains(t, err, "outside generated external client mock paths")
	_, err = publishMocks(t.Context(), map[string][]byte{
		"services/orders/clients/payments/client.go": []byte("package payments\n"),
	})
	require.ErrorContains(t, err, "outside generated external client mock paths")

	// 3. Handwritten mock lacking Highbay provenance marker is refused.
	require.NoError(t, root.WriteFile(mock, []byte("package mocks\n\n// handwritten\n"), 0o600))
	_, err = publishMocks(t.Context(), map[string][]byte{
		mock: []byte("package mocks\n\n// v3\n"),
	})
	require.ErrorIs(t, err, ErrHandwrittenOutput)
	require.ErrorContains(t, err, "without Highbay generation provenance")
	assert.Equal(t, "package mocks\n\n// handwritten\n", files(t, dir, ".")[mock])

	// 4. Symlink and directory obstructions at destination mock are refused with
	// ErrInvalidOutputTarget without touching targets.
	outside := filepath.Join(t.TempDir(), "secret.go")
	require.NoError(t, os.WriteFile(outside, []byte(goMarker+"package secret\n"), 0o600))
	require.NoError(t, root.Remove(mock))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, filepath.FromSlash(mock))))
	_, err = publishMocks(t.Context(), map[string][]byte{
		mock: []byte("package mocks\n\n// symlink-overwrite\n"),
	})
	require.ErrorIs(t, err, ErrInvalidOutputTarget)
	outsideAfter, readErr := os.ReadFile(outside)
	require.NoError(t, readErr)
	assert.Equal(t, goMarker+"package secret\n", string(outsideAfter))
	require.NoError(t, root.Remove(mock))
	require.NoError(t, root.Mkdir(mock, 0o700))
	_, err = publishMocks(t.Context(), map[string][]byte{
		mock: []byte("package mocks\n\n// dir-overwrite\n"),
	})
	require.ErrorIs(t, err, ErrInvalidOutputTarget)

	// 5. Empty map returns cleanly; canceled context is refused even on empty map.
	emptyRes, err := publishMocks(t.Context(), map[string][]byte{})
	require.NoError(t, err)
	assert.Empty(t, emptyRes.WrittenFiles)
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = publishMocks(canceledCtx, map[string][]byte{})
	require.ErrorIs(t, err, context.Canceled)
}

// TestPublishClientsInAdoptedDirectory checks that declared clients publish
// beside their implementation and cannot use a different directory.
func TestPublishClientsInAdoptedDirectory(t *testing.T) {
	dir, root := moduleRoot(t)
	const linked = "apps/orders/clients/payments/client_gen.go"
	const elsewhere = "apps/billing/clients/payments/client_gen.go"
	generated := maps.Clone(generatedFiles)
	generated["gen/highbay_imports.json"] = []byte(`{"orders":{
		"service_package":"gen/orders","composition":"project",
		"implementation_dir":"apps/orders","command_dir":"cmd/orders",
		"generated":[],"clients":["payments"]
	}}`)
	generated[linked] = []byte("package payments\n")
	generated[elsewhere] = []byte("package payments\n")
	_, err := Publish(t.Context(), root, generated)
	require.ErrorContains(t, err, elsewhere)
	assert.NoFileExists(t, filepath.Join(dir, linked))

	delete(generated, elsewhere)
	_, err = Publish(t.Context(), root, generated)
	require.NoError(t, err)
	assert.Equal(t, goMarker+"package payments\n", files(t, dir, ".")[linked])

	delete(generated, linked)
	_, err = Publish(t.Context(), root, generated)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, linked))
}

// TestPublishPreservesEditedServiceComposition proves that changing a main
// transfers the command and its dependencies to the project.
func TestPublishPreservesEditedServiceComposition(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })

	main, dependencies := compositionFiles("worker")
	generated := map[string][]byte{
		main:         []byte("package main\nfunc main() {}\n"),
		dependencies: []byte("package worker\ntype Dependencies struct{}\n"),
	}
	_, err = Publish(t.Context(), root, generated)
	require.NoError(t, err)
	managed, _, err := ServiceOwnership(root)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"worker": true}, managed)

	mainBytes := []byte(goMarker + "package main\nfunc main() {}\n// Use the project's wiring.\n")
	require.NoError(t, root.WriteFile(main, mainBytes, 0o644))
	depsBytes, err := root.ReadFile(dependencies)
	require.NoError(t, err)
	managed, _, err = ServiceOwnership(root)
	require.NoError(t, err)
	assert.Empty(t, managed)

	_, err = Publish(t.Context(), root, generated)
	assert.ErrorIs(t, err, ErrHandwrittenOutput)
	_, err = Publish(t.Context(), root, map[string][]byte{"gen/worker/service.go": []byte("package worker\n")})
	require.NoError(t, err)

	actualMain, err := root.ReadFile(main)
	require.NoError(t, err)
	actualDeps, err := root.ReadFile(dependencies)
	require.NoError(t, err)
	assert.Equal(t, mainBytes, actualMain)
	assert.Equal(t, depsBytes, actualDeps)
}

// TestPublishFinishesPruningServiceComposition resumes an interrupted
// publication that had proved ownership and removed one composition file.
func TestPublishFinishesPruningServiceComposition(t *testing.T) {
	dir, root := moduleRoot(t)
	main, dependencies := compositionFiles("worker")
	_, err := Publish(t.Context(), root, map[string][]byte{
		main:         []byte("package main\nfunc main() {}\n"),
		dependencies: []byte("package worker\ntype Dependencies struct{}\n"),
	})
	require.NoError(t, err)
	next := map[string][]byte{"gen/orders/service.go": []byte("package orders\n")}
	side, err := planSidePublication(root, next)
	require.NoError(t, err)
	require.NoError(t, side.prepare(root))
	require.NoError(t, root.Remove(ManifestPath))
	require.NoError(t, root.Remove(dependencies))

	_, err = Publish(t.Context(), root, next)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, main))
	assert.NoFileExists(t, filepath.Join(dir, PendingManifestPath))
}

// TestPublishFinishesInitialServiceComposition resumes a generation that
// published its plan and wrote one of two new composition files.
func TestPublishFinishesInitialServiceComposition(t *testing.T) {
	dir, root := moduleRoot(t)
	main, dependencies := compositionFiles("worker")
	generated := map[string][]byte{
		main:         []byte("package main\nfunc main() {}\n"),
		dependencies: []byte("package worker\ntype Dependencies struct{}\n"),
	}
	side, err := planSidePublication(root, generated)
	require.NoError(t, err)
	require.NoError(t, side.prepare(root))
	require.NoError(t, root.MkdirAll("gen", 0o700))
	require.NoError(t, writeManifest(root, ManifestPath, side.next))
	require.NoError(t, writeSideFile(root, main, append([]byte(goMarker), generated[main]...)))

	managed, _, err := ServiceOwnership(root)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"worker": true}, managed)
	_, err = Publish(t.Context(), root, generated)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, dependencies))
	assert.NoFileExists(t, filepath.Join(dir, PendingManifestPath))
}
