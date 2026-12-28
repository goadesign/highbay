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

// TestScanServiceSourceChanges compares the same committed files after a
// design changes generated package ownership, with no completed Build.
func TestScanServiceSourceChanges(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const shared = "example.org/shop/gen/shared"
	const file = "app/orders/worker.go"
	const manifest = "module example.org/shop\n\ngo 1.24\n"
	writeFixture(t, dir, "go.mod", manifest)
	writeFixture(t, dir, file, `package orders
import (
	_ "example.org/shop/gen/shared"
	_ "example.org/shop/gen/shared"
	_ "goa.design/pulse"
)
`)
	writeFixture(t, dir, "cmd/orders/main.go", "package main\nimport _ \""+shared+"\"\n")
	writeFixture(t, dir, "cmd/orders/unrelated/broken.go", "not a Go file")
	writeFixture(t, dir, "app/orders/separate/go.mod", "module example.org/separate\n\ngo 1.24\n")
	writeFixture(t, dir, "app/orders/separate/broken.go", "not a Go file")
	original := ServiceSourceLayout{EntryDir: "api/public", Inventory: Inventory{
		"orders": {
			ServiceLocation: ServiceLocation{Composition: ProjectComposition, Implementation: "app/orders", Command: "cmd/orders"},
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/orders", Generated: []string{"gen/shared"}, Clients: []string{},
			},
		},
	}}
	proposed := ServiceSourceLayout{EntryDir: original.EntryDir, Inventory: Inventory{
		"orders": original.Inventory["orders"],
		"billing": {
			ServiceLocation: ServiceLocation{Composition: ProjectComposition, Implementation: "app/billing", Command: "cmd/billing"},
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/billing", Generated: []string{}, Clients: []string{},
			},
		},
	}}
	orders := proposed.Inventory["orders"]
	orders.Generated = []string{"gen/relocated"}
	proposed.Inventory["orders"] = orders
	first := ServiceSourceLayout{EntryDir: proposed.EntryDir, Inventory: Inventory{"billing": proposed.Inventory["billing"]}}
	beforeReturning, err := ScanServiceSourceChanges(t.Context(), dir, original, first, manifest, nil)
	require.NoError(t, err)
	assert.Empty(t, beforeReturning, "the first proposal does not cover the orders implementation")
	findings, err := ScanServiceSourceChanges(t.Context(), dir, original, proposed, manifest, nil)
	require.NoError(t, err)
	require.Len(t, findings, 2)
	want := SourceIssue{Rule: RuleForeignGenerated, Service: "orders", File: file, Imported: shared}
	assert.Equal(t, want, findings[0].SourceIssue)
	assert.Equal(t, want, findings[1].SourceIssue)

	writeFixture(t, dir, "app/orders/broken.go", "package orders\nimport (")
	findings, err = ScanServiceSourceChanges(t.Context(), dir, original, proposed, manifest, nil)
	assert.ErrorContains(t, err, "app/orders/broken.go")
	assert.Empty(t, findings)
}

// TestScanServiceSourcesNamesEachRule checks that every static rule reports
// its typed identity, and that a whole-file refusal pins the file's content.
func TestScanServiceSourcesNamesEachRule(t *testing.T) {
	t.Parallel()
	dir := writeScanFixture(t)
	findings, err := ScanServiceSources(t.Context(), dir, "design", scanInventory())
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
	remedies := map[SourceRule]string{
		RuleUnknownService:       "Declare its service and location in the design and regenerate the service inventory",
		RuleLooseClientSource:    "Put external client code in its declared package",
		RuleUndeclaredClient:     "Declare the call or how the service uses a stream or worker pool, then regenerate the service inventory",
		RuleClientLayout:         "Move helper packages outside clients/ into this service",
		RuleMockLayout:           "Move custom test code to the calling service outside clients/",
		RuleInternalClientSource: "Move custom logic into the calling service and use its generated client",
		RuleIgnoredSource:        "Read fixture data from files",
		RuleModulePackage:        "Share constants through a package that meets the shared constants rules",
	}
	got := make([]SourceIssue, len(findings))
	for i, f := range findings {
		got[i] = f.SourceIssue
		assert.NotEmpty(t, f.Message, "%+v", f.SourceIssue)
		if remedy, ok := remedies[f.Rule]; ok {
			assert.Contains(t, f.Message, remedy, "%+v", f.SourceIssue)
		}
	}
	assert.Equal(t, want, got)

	// Check reports the same source findings with today's package and wording.
	checked, err := Check(t.Context(), writeScanFixtureWithoutClients(t), "design", scanInventoryWithoutClients(), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []Finding{{
		Package: "services/orders", File: orders,
		Message: "imports module package example.org/shop/shared/enums outside this service's directory and generated contract. " +
			"Keep service logic in the service that owns it. Share constants through a package that meets the shared constants rules.",
	}}, checked)

	bad := writeScanFixtureWithoutClients(t)
	writeFixture(t, bad, "services/orders/broken.go", "package orders\nimport (\n")
	_, err = ScanServiceSources(t.Context(), bad, "design", scanInventoryWithoutClients())
	assert.ErrorContains(t, err, "read source imports", "a file the scan cannot read is never a waivable finding")
}

// TestScanServiceSourcesJudgesDesignFoldersByRole checks that a file in a
// services/<folder>/design folder is judged by the design rules whether or not
// an inventory service owns the folder, tests, generated and tagged files
// included. Every other file that no service owns stays refused whole.
func TestScanServiceSourcesJudgesDesignFoldersByRole(t *testing.T) {
	t.Parallel()
	const (
		runtime = "example.org/shop/apps/orders"
		design  = "example.org/shop/services/orders/design"
	)
	imports := func(header string, paths ...string) string {
		source := header + "\n\nimport (\n"
		for _, imported := range paths {
			source += "\t_ \"" + imported + "\"\n"
		}
		return source + ")\n"
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":                 "module example.org/shop\n\ngo 1.24\n",
		"shared/enums/values.go": "package enums\n\nconst Paid = 1\n",
		// The runtime keeps its own refusal of a design package and its identity.
		"apps/orders/service.go": imports("package orders", design),
		// Split: the design lives apart from its implementation in apps/orders.
		"services/orders/design/design.go": imports("package design",
			"example.org/shop/shared/enums", "example.org/shop/services/reports/design"),
		"services/orders/design/design_test.go": imports("package design", runtime),
		"services/orders/design/tool.go":        imports("//go:build ignore\n\npackage main", runtime),
		"services/orders/design/types/types.go": imports("package types", runtime),
		"services/orders/design/zz_gen.go":      imports("package design", "example.org/shop/gen/reports"),
		"services/orders/design/_scratch.go":    imports("package design", runtime),
		"services/orders/design/testdata/x.go":  imports("package x", runtime),
		// A stale design whose service is gone still passes when it is valid.
		"services/legacy/design/design.go": imports("package design", "example.org/shop/shared/enums"),
		// Runtime files beside an unowned design stay refused whole.
		"services/orders/handler.go":        "package orders\n",
		"services/orders/x/design/x.go":     "package design\n",
		"services/reports/design/design.go": imports("package design", runtime),
		// A colocated design keeps its service and can read that service's
		// own runtime types, which its Builder then cannot edit.
		"services/reports/design/model.go": imports("package design", "example.org/shop/services/reports/model"),
		"services/reports/model/model.go":  "package model\n\ntype Report struct{}\n",
		"apps/orders/design/design.go":     imports("package design", runtime+"/model"),
		"apps/orders/model/model.go":       "package model\n\ntype Order struct{}\n",
	}
	for name, content := range files {
		writeFixture(t, dir, name, content)
	}
	inventory := Inventory{
		"orders": {
			ServiceLocation:         ServiceLocation{Composition: ProjectServiceWithoutCommand, Implementation: "apps/orders"},
			ServicePackageOwnership: ServicePackageOwnership{ServicePackage: "gen/orders", Generated: []string{}, Clients: []string{}},
		},
		"reports": {
			ServiceLocation:         HighbayServiceLocation("reports"),
			ServicePackageOwnership: ServicePackageOwnership{ServicePackage: "gen/reports", Generated: []string{}, Clients: []string{}},
		},
	}
	findings, err := ScanServiceSources(t.Context(), dir, "design", inventory)
	require.NoError(t, err)
	got := make([]SourceIssue, len(findings))
	for i, finding := range findings {
		got[i] = finding.SourceIssue
	}
	whole := func(name string) SourceIssue {
		sum := sha256.Sum256([]byte(files[name]))
		return SourceIssue{Rule: RuleUnknownService, File: name, Content: hex.EncodeToString(sum[:])}
	}
	assert.Equal(t, []SourceIssue{
		{Rule: RuleOtherService, Service: "orders", File: "apps/orders/service.go", Imported: design},
		{Rule: RuleOtherService, File: "services/orders/design/design_test.go", Imported: runtime},
		{Rule: RuleOtherService, File: "services/orders/design/tool.go", Imported: runtime},
		{Rule: RuleOtherService, File: "services/orders/design/types/types.go", Imported: runtime},
		{Rule: RuleForeignGenerated, File: "services/orders/design/zz_gen.go", Imported: "example.org/shop/gen/reports"},
		whole("services/orders/handler.go"),
		whole("services/orders/x/design/x.go"),
		{Rule: RuleOtherService, Service: "reports", File: "services/reports/design/design.go", Imported: runtime},
	}, got)
	assert.Contains(t, findings[1].Message, "which is service code, not a design")
	assert.Contains(t, findings[7].Message, "A design can import another service's design package")
}

// TestGoaEntryUsesTheDesignImportBoundary checks that a selected package is
// available to design code while business code and project wiring use contracts.
func TestGoaEntryUsesTheDesignImportBoundary(t *testing.T) {
	t.Parallel()
	for _, entryDir := range []string{"design", "api/public"} {
		t.Run(entryDir, func(t *testing.T) {
			dir := t.TempDir()
			const business = "services/orders/orders.go"
			const command = "cmd/orders/main.go"
			const design = "services/orders/design/design.go"
			const module = "example.org/shop"
			entryImport := module + "/" + entryDir
			writeFixture(t, dir, "go.mod", "module "+module+"\n")
			writeFixture(t, dir, entryDir+"/contract.go", "package api\n")
			writeFixture(t, dir, "api/enums/values.go", "package enums\nconst Paid = 1\n")
			writeFixture(t, dir, "api/flags/values.go", "package flags\nvar Enabled bool\n")
			writeFixture(t, dir, business, "package orders\nimport (\n_ \""+entryImport+"\"\n_ \""+module+"/api/enums\"\n)\n")
			writeFixture(t, dir, command, "package main\nimport (\n_ \""+entryImport+"\"\n_ \""+module+"/api/flags\"\n)\n")
			writeFixture(t, dir, design, "package design\nimport (\n_ \""+entryImport+"\"\n_ \""+module+"/api/enums\"\n_ \""+module+"/api/flags\"\n)\n")
			inventory := Inventory{"orders": {ServiceLocation: ServiceLocation{
				Composition: ProjectComposition, Implementation: "services/orders", Command: "cmd/orders",
			}}}
			findings, err := ScanServiceSources(t.Context(), dir, entryDir, inventory)
			require.NoError(t, err)
			var got []SourceIssue
			for _, finding := range findings {
				got = append(got, finding.SourceIssue)
			}
			assert.ElementsMatch(t, []SourceIssue{
				{Rule: RuleAuthoredDesign, Service: "orders", File: business, Imported: entryImport},
				{Rule: RuleAuthoredDesign, Service: "orders", File: command, Imported: entryImport},
				{Rule: RuleModulePackage, Service: "orders", File: design, Imported: module + "/api/flags"},
			}, got)
		})
	}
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
	// invoicing and legacy have design folders but no placement: design rules,
	// no service.
	const unowned = "services/invoicing/design/design.go"
	authored := map[string]string{
		file:                                 ordersSource(refused),
		unowned:                              ordersSource(refused),
		"services/legacy/design/design.go":   "package design\n\nimport _ \"example.org/shop/shared/enums\"\n",
		"design/design.go":                   ordersSource(refused),
		"diagram/model/model.go":             ordersSource(refused),
		"services/orders/design/_ignored.go": ordersSource(refused),
		"services/orders/design/peer.go":     "package design\n\nimport _ \"example.org/shop/services/billing/design\"\n",
	}
	locations := scanInventory().Locations()
	findings, err := ScanDesignImports(t.Context(), authored, mod, "design", locations, localContracts{root})
	require.NoError(t, err)
	issues := make([]SourceIssue, 0, len(findings))
	for _, finding := range findings {
		issues = append(issues, finding.SourceIssue)
	}
	// gen/orders and gen/billing need the generated inventory, so Build
	// judges them. Another service's design package is allowed.
	assert.Equal(t, []SourceIssue{
		{Rule: RuleOtherService, File: unowned, Imported: "example.org/shop/services/billing"},
		{Rule: RuleIgnoredSource, File: unowned, Imported: "example.org/shop/gen/.cache"},
		{Rule: RuleModulePackage, File: unowned, Imported: refused},
		{Rule: RuleDirectPulse, File: unowned, Imported: "goa.design/pulse"},
		{Rule: RuleOtherService, Service: "orders", File: file, Imported: "example.org/shop/services/billing"},
		{Rule: RuleIgnoredSource, Service: "orders", File: file, Imported: "example.org/shop/gen/.cache"},
		{Rule: RuleModulePackage, Service: "orders", File: file, Imported: refused},
		{Rule: RuleDirectPulse, Service: "orders", File: file, Imported: "goa.design/pulse"},
	}, issues)
	assert.Contains(t, findings[0].Message, "which is service code, not a design")
	assert.Contains(t, findings[4].Message, "A design can import another service's design package")

	authored[file] = ordersSource("example.org/shop/unrelated")
	_, err = ScanDesignImports(t.Context(), authored, mod, "design", locations, localContracts{root})
	require.ErrorContains(t, err, "unrelated/bad.go contains invalid Go syntax")
	assert.ErrorContains(t, err, file)
}

// TestPartitionSourceFindings matches only exact recorded issues, counts
// repeats, and ignores wording.
func TestPartitionSourceFindings(t *testing.T) {
	t.Parallel()
	dir := writeScanFixture(t)
	before, err := ScanServiceSources(t.Context(), dir, "design", scanInventory())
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
	after, err := ScanServiceSources(t.Context(), dir, "design", scanInventory())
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
	findings, err := ScanServiceSources(t.Context(), plain, "design", inventory)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	checked, err := Check(t.Context(), plain, "design", inventory, nil, []SourceIssue{findings[0].SourceIssue})
	require.NoError(t, err)
	assert.Empty(t, checked)
	writeFixture(t, plain, "services/orders/more.go", "package orders\n\nimport _ \"example.org/shop/shared/enums\"\n")
	checked, err = CheckService(t.Context(), plain, os.Environ(), inventory, "orders", "design", nil,
		[]SourceIssue{findings[0].SourceIssue})
	require.NoError(t, err)
	require.Len(t, checked, 1)
	assert.Equal(t, "services/orders/more.go", checked[0].File)
}

// TestReviewedDesignIssues checks that a review which left an unowned design
// file as it is keeps exactly what today's check refuses in that file of the
// reviewed project, and that every other accepted issue is kept unchanged.
func TestReviewedDesignIssues(t *testing.T) {
	selectEntry := func() (string, error) { return "design", nil }
	t.Parallel()
	const (
		design  = "services/orders/design/design.go"
		ghost   = "services/ghost/ghost.go"
		handler = "apps/orders/handler.go"
		runtime = "example.org/shop/apps/orders"
	)
	dir := t.TempDir()
	designSource := "package design\n\nimport (\n\t_ \"" + runtime + "\"\n\t_ \"example.org/shop/shared/enums\"\n)\n"
	writeFixture(t, dir, "go.mod", "module example.org/shop\n\ngo 1.24\n")
	writeFixture(t, dir, InventoryPath, `{"orders": {"composition": "project_without_command",`+
		`"implementation_dir": "apps/orders", "service_package": "gen/orders", "generated": [], "clients": []}}`)
	writeFixture(t, dir, "shared/enums/values.go", "package enums\n\nconst Paid = 1\n")
	writeFixture(t, dir, "shared/flags/values.go", "package flags\n\nvar Enabled bool\n")
	writeFixture(t, dir, handler, "package orders\n\nimport _ \"example.org/shop/shared/flags\"\n")
	writeFixture(t, dir, ghost, "package ghost\n")
	writeFixture(t, dir, design, designSource)
	digest := func(content string) string {
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:])
	}
	ordinary := SourceIssue{Rule: RuleModulePackage, Service: "orders", File: handler, Imported: "example.org/shop/shared/flags"}
	unrelated := SourceIssue{Rule: RuleUnknownService, File: ghost, Content: digest("package ghost\n")}
	// The check before folder roles refused the design file whole.
	reviewed := []SourceIssue{
		ordinary, unrelated, {Rule: RuleUnknownService, File: design, Content: digest(designSource)},
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { assert.NoError(t, root.Close()) }()
	issues, err := ReviewedDesignIssues(reviewed, localContracts{root}, selectEntry)
	require.NoError(t, err)
	assert.Equal(t, []SourceIssue{
		ordinary, unrelated, {Rule: RuleOtherService, File: design, Imported: runtime},
	}, issues, "the shared constants import was never refused, so it gains nothing")

	// Unchanged, the project keeps every accepted file. A review that never
	// accepted the design file leaves its import to be reviewed.
	findings, err := ScanServiceSources(t.Context(), dir, "design", Inventory{"orders": {
		ServiceLocation:         ServiceLocation{Composition: ProjectServiceWithoutCommand, Implementation: "apps/orders"},
		ServicePackageOwnership: ServicePackageOwnership{ServicePackage: "gen/orders", Generated: []string{}, Clients: []string{}},
	}})
	require.NoError(t, err)
	_, unmatched := PartitionSourceFindings(findings, issues)
	assert.Empty(t, unmatched)
	_, unmatched = PartitionSourceFindings(findings, []SourceIssue{ordinary, unrelated})
	require.Len(t, unmatched, 1)
	assert.Equal(t, design, unmatched[0].File)
	same, err := ReviewedDesignIssues([]SourceIssue{ordinary, unrelated}, localContracts{root}, selectEntry)
	require.NoError(t, err)
	assert.Equal(t, []SourceIssue{ordinary, unrelated}, same)

	// Bytes that differ from the record cannot carry the decision.
	writeFixture(t, dir, design, designSource+"// Edited\n")
	_, err = ReviewedDesignIssues(reviewed, localContracts{root}, selectEntry)
	assert.ErrorContains(t, err, "differs from its check record")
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
		"orders": {
			ServiceLocation: HighbayServiceLocation("orders"),
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/orders",
				Generated:      []string{},
				Clients:        []string{"billing"},
			},
		},
		"billing": {
			ServiceLocation: HighbayServiceLocation("billing"),
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/billing",
				Generated:      []string{},
				Clients:        []string{},
			},
		},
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
	return Inventory{
		"orders": {
			ServiceLocation: HighbayServiceLocation("orders"),
			ServicePackageOwnership: ServicePackageOwnership{
				ServicePackage: "gen/orders",
				Generated:      []string{},
				Clients:        []string{},
			},
		},
	}
}

// TestImportLines checks that every import of the recorded path is located on
// the physical line the person reads, and that bytes the check could not have
// judged are refused.
func TestImportLines(t *testing.T) {
	t.Parallel()
	const refused = "example.org/shop/services/billing/rates"
	source := "package shipping\n\n" +
		"import (\n" +
		"\t\"fmt\"\n" +
		"//line generated.go:500\n" +
		"\t\"" + refused + "\"\n" +
		"\tagain \"" + refused + "\"\n" +
		")\n"
	cases := []struct {
		name, source string
		lines        []int
		err          string
	}{
		{name: "every occurrence on its physical line", source: source, lines: []int{6, 7}},
		{name: "a single import", source: "package shipping\n\nimport \"" + refused + "\"\n", lines: []int{3}},
		{name: "the import is gone", source: "package shipping\n\nimport \"fmt\"\n", err: "does not import"},
		{name: "unparsable bytes", source: "package shipping\nimport (\n", err: "parse imports"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := ImportLines("services/shipping/refunds.go", []byte(tc.source), refused)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.lines, lines)
		})
	}
}
