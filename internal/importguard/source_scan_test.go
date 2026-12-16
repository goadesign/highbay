// These tests exercise the typed service-source scan and the matching of
// recorded issues. guard_test.go owns the rules' package and client behavior.
package importguard

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScanServiceSourcesNamesEachRule checks that every static rule reports
// its typed identity, and that a whole-file refusal pins the file's content.
func TestScanServiceSourcesNamesEachRule(t *testing.T) {
	t.Parallel()
	dir := writeScanFixture(t)
	findings, err := ScanServiceSources(t.Context(), dir, scanInventory())
	require.NoError(t, err)

	content := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	const orders = "services/orders/orders.go"
	want := []SourceIssue{
		{Rule: RuleUnknownService, File: "services/ghost/ghost.go", Content: content("services/ghost/ghost.go")},
		{Rule: RuleClientLayout, Service: "orders", File: "services/orders/clients/billing/extra/extra.go",
			Content: content("services/orders/clients/billing/extra/extra.go")},
		{Rule: RuleInternalClientSource, Service: "orders", File: "services/orders/clients/billing/handwritten.go",
			Content: content("services/orders/clients/billing/handwritten.go")},
		{Rule: RuleMockLayout, Service: "orders", File: "services/orders/clients/billing/mocks/other.go",
			Content: content("services/orders/clients/billing/mocks/other.go")},
		{Rule: RuleLooseClientSource, Service: "orders", File: "services/orders/clients/loose.go",
			Content: content("services/orders/clients/loose.go")},
		{Rule: RuleUndeclaredClient, Service: "orders", File: "services/orders/clients/payments/client.go",
			Content: content("services/orders/clients/payments/client.go")},
		{Rule: RuleOtherService, Service: "orders", File: orders, Imported: "example.org/shop/services/billing"},
		{Rule: RuleAuthoredDesign, Service: "orders", File: orders, Imported: "example.org/shop/design"},
		{Rule: RuleForeignGenerated, Service: "orders", File: orders, Imported: "example.org/shop/gen/billing"},
		{Rule: RuleIgnoredSource, Service: "orders", File: orders, Imported: "example.org/shop/gen/.cache"},
		{Rule: RuleModulePackage, Service: "orders", File: orders, Imported: "example.org/shop/shared/enums"},
		{Rule: RuleModulePackage, Service: "orders", File: orders, Imported: "example.org/shop/shared/enums"},
		{Rule: RuleDirectPulse, Service: "orders", File: orders, Imported: "goa.design/pulse"},
	}
	got := make([]SourceIssue, len(findings))
	for i, f := range findings {
		got[i] = f.SourceIssue
		assert.NotEmpty(t, f.Message, "%+v", f.SourceIssue)
	}
	assert.Equal(t, want, got)

	// Check reports the same source findings with today's package and wording.
	checked, err := Check(t.Context(), writeScanFixtureWithoutClients(t), scanInventoryWithoutClients(), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []Finding{{
		Package: "services/orders", File: orders,
		Message: "imports module package example.org/shop/shared/enums outside this service's directory and generated contract",
	}}, checked)

	bad := writeScanFixtureWithoutClients(t)
	writeFixture(t, bad, "services/orders/broken.go", "package orders\nimport (\n")
	_, err = ScanServiceSources(t.Context(), bad, scanInventoryWithoutClients())
	assert.ErrorContains(t, err, "read source imports", "a file the scan cannot read is never a waivable finding")
}

// TestScanDesignImports refuses every import the resolved placements decide.
// Only generated packages wait for Build, which knows the generated inventory.
func TestScanDesignImports(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFixture(t, dir, "shared/enums/values.go", "package enums\nconst Paid = 1\n")
	writeFixture(t, dir, "shared/flags/values.go", "package flags\nvar Enabled bool\n")
	writeFixture(t, dir, "unrelated/bad.go", "package invalid\nfunc")
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { assert.NoError(t, root.Close()) }()
	const mod = "module example.org/shop\n"
	const file = "services/orders/design/types/status_plan9.go"
	const refused = "example.org/shop/shared/flags"
	authored := map[string]string{
		file:                                 ordersSource(refused),
		"design/design.go":                   ordersSource(refused),
		"diagram/model/model.go":             ordersSource(refused),
		"services/orders/design/_ignored.go": ordersSource(refused),
		"services/orders/design/peer.go":     "package design\n\nimport _ \"example.org/shop/services/billing/design\"\n",
	}
	locations := scanInventory().Locations()
	findings, err := ScanDesignImports(t.Context(), authored, mod, locations, localContracts{root})
	require.NoError(t, err)
	issues := make([]SourceIssue, 0, len(findings))
	for _, finding := range findings {
		issues = append(issues, finding.SourceIssue)
	}
	// gen/orders and gen/billing need the generated inventory, so Build
	// judges them. Another service's design package is allowed.
	assert.Equal(t, []SourceIssue{
		{Rule: RuleOtherService, Service: "orders", File: file, Imported: "example.org/shop/services/billing"},
		{Rule: RuleIgnoredSource, Service: "orders", File: file, Imported: "example.org/shop/gen/.cache"},
		{Rule: RuleModulePackage, Service: "orders", File: file, Imported: refused},
		{Rule: RuleDirectPulse, Service: "orders", File: file, Imported: "goa.design/pulse"},
	}, issues)
	assert.Contains(t, findings[0].Message, "A design can import another service's design package")

	authored[file] = ordersSource("example.org/shop/unrelated")
	_, err = ScanDesignImports(t.Context(), authored, mod, locations, localContracts{root})
	require.ErrorContains(t, err, "unrelated/bad.go contains invalid Go syntax")
	assert.ErrorContains(t, err, file)
}

// TestPartitionSourceFindings matches only exact recorded issues, counts
// repeats, and ignores wording.
func TestPartitionSourceFindings(t *testing.T) {
	t.Parallel()
	dir := writeScanFixture(t)
	before, err := ScanServiceSources(t.Context(), dir, scanInventory())
	require.NoError(t, err)
	known := make([]SourceIssue, len(before))
	for i, f := range before {
		known[i] = f.SourceIssue
	}
	matched, unmatched := PartitionSourceFindings(before, known)
	assert.Equal(t, before, matched)
	assert.Empty(t, unmatched)

	reworded := slices.Clone(before)
	reworded[0].Message = "different wording"
	matched, unmatched = PartitionSourceFindings(reworded, known)
	assert.Len(t, matched, len(before))
	assert.Empty(t, unmatched)

	// A second import of a recorded package is new, and so is a changed
	// import in the same file and an import hidden by a whole-file refusal.
	writeFixture(t, dir, "services/orders/orders.go", ordersSource("example.org/shop/shared/flags"))
	writeFixture(t, dir, "services/ghost/ghost.go", "package ghost\n\nimport _ \"example.org/shop/services/orders\"\n")
	after, err := ScanServiceSources(t.Context(), dir, scanInventory())
	require.NoError(t, err)
	matched, unmatched = PartitionSourceFindings(after, known)
	assert.Len(t, matched, len(before)-2)
	require.Len(t, unmatched, 2)
	assert.Equal(t, RuleUnknownService, unmatched[0].Rule)
	assert.Equal(t, SourceIssue{
		Rule: RuleModulePackage, Service: "orders", File: "services/orders/orders.go", Imported: "example.org/shop/shared/flags",
	}, unmatched[1].SourceIssue)

	once := slices.DeleteFunc(slices.Clone(known), func(issue SourceIssue) bool {
		return issue.Imported == "example.org/shop/shared/enums"
	})
	once = append(once, SourceIssue{
		Rule: RuleModulePackage, Service: "orders", File: "services/orders/orders.go", Imported: "example.org/shop/shared/enums",
	})
	_, unmatched = PartitionSourceFindings(before, once)
	require.Len(t, unmatched, 1, "one record admits one of the two identical imports")
	assert.Equal(t, "example.org/shop/shared/enums", unmatched[0].Imported)

	// An edited file can retain an import while losing another occurrence.
	// The removed copy must not become permission for a future addition.
	orderIssues := slices.DeleteFunc(slices.Clone(known), func(issue SourceIssue) bool {
		return issue.File != "services/orders/orders.go"
	})
	kept := RemainingSourceIssues(orderIssues, []byte(ordersSource("example.org/shop/shared/flags")))
	assert.Len(t, kept, len(orderIssues)-1)
	assert.Contains(t, kept, once[len(once)-1])
	ghost := slices.IndexFunc(known, func(issue SourceIssue) bool { return issue.Rule == RuleUnknownService })
	require.NotEqual(t, -1, ghost)
	assert.Empty(t, RemainingSourceIssues(known[ghost:ghost+1], []byte("package ghost\n// Changed\n")))
	// A version that does not parse cannot prove any occurrence survived it.
	assert.Empty(t, RemainingSourceIssues(orderIssues, []byte("package orders\nimport (\n")))

	// Check leaves out exactly the recorded source findings.
	plain := writeScanFixtureWithoutClients(t)
	inventory := scanInventoryWithoutClients()
	findings, err := ScanServiceSources(t.Context(), plain, inventory)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	checked, err := Check(t.Context(), plain, inventory, nil, []SourceIssue{findings[0].SourceIssue})
	require.NoError(t, err)
	assert.Empty(t, checked)
	writeFixture(t, plain, "services/orders/more.go", "package orders\n\nimport _ \"example.org/shop/shared/enums\"\n")
	checked, err = CheckService(t.Context(), plain, os.Environ(), inventory, "orders", nil,
		[]SourceIssue{findings[0].SourceIssue})
	require.NoError(t, err)
	require.Len(t, checked, 1)
	assert.Equal(t, "services/orders/more.go", checked[0].File)
}

// writeScanFixture writes a module that breaks every static source rule once,
// except one package imported twice by the same file.
func writeScanFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/shop\n\ngo 1.24\n")
	writeFixture(t, dir, "services/orders/orders.go", ordersSource("example.org/shop/shared/enums"))
	writeFixture(t, dir, "services/ghost/ghost.go", "package ghost\n")
	writeFixture(t, dir, "services/orders/clients/loose.go", "package clients\n")
	writeFixture(t, dir, "services/orders/clients/payments/client.go", "package payments\n")
	writeFixture(t, dir, "services/orders/clients/billing/client_gen.go", "package billing\n")
	writeFixture(t, dir, "services/orders/clients/billing/handwritten.go", "package billing\n")
	writeFixture(t, dir, "services/orders/clients/billing/extra/extra.go", "package extra\n")
	writeFixture(t, dir, "services/orders/clients/billing/mocks/mock_gen.go", "package mocks\n")
	writeFixture(t, dir, "services/orders/clients/billing/mocks/other.go", "package mocks\n")
	return dir
}

// ordersSource imports one package of each refused kind, shared twice.
func ordersSource(shared string) string {
	return "package orders\n\nimport (\n" +
		"\t_ \"fmt\"\n" +
		"\t_ \"example.org/shop/gen/orders\"\n" +
		"\t_ \"example.org/shop/services/billing\"\n" +
		"\t_ \"example.org/shop/design\"\n" +
		"\t_ \"example.org/shop/gen/billing\"\n" +
		"\t_ \"example.org/shop/gen/.cache\"\n" +
		"\tfirst \"example.org/shop/shared/enums\"\n" +
		"\tsecond \"" + shared + "\"\n" +
		"\t_ \"goa.design/pulse\"\n" +
		")\n\nvar _, _ = first.X, second.X\n"
}

// scanInventory declares orders with an internal billing client and billing.
func scanInventory() Inventory {
	return Inventory{
		"orders": {ServiceLocation: HighbayServiceLocation("orders"), ServicePackage: "gen/orders",
			Generated: []string{}, Clients: []string{"billing"}},
		"billing": {ServiceLocation: HighbayServiceLocation("billing"), ServicePackage: "gen/billing",
			Generated: []string{}, Clients: []string{}},
	}
}

// writeScanFixtureWithoutClients writes one service whose only finding is a
// module package import, so Check needs no client package loading.
func writeScanFixtureWithoutClients(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFixture(t, dir, "go.mod", "module example.org/shop\n\ngo 1.24\n")
	writeFixture(t, dir, "services/orders/orders.go",
		"package orders\n\nimport _ \"example.org/shop/shared/enums\"\n")
	return dir
}

// scanInventoryWithoutClients declares only orders, with no clients.
func scanInventoryWithoutClients() Inventory {
	return Inventory{"orders": {ServiceLocation: HighbayServiceLocation("orders"), ServicePackage: "gen/orders",
		Generated: []string{}, Clients: []string{}}}
}
