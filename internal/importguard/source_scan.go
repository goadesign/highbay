// This file names the static service-source rules and identifies each finding
// by fields a review can record, so a recorded issue matches only that exact
// import or file and never a new dependency with the same wording.
package importguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

type (
	// SourceRule names one static service-source rule. Message carries the
	// rule's explanation; SourceRule is the stable value a review records.
	SourceRule string

	// SourceIssue identifies one service-source finding. Every field is
	// compared exactly: a changed rule, service, file, imported package or
	// file content is a different issue.
	SourceIssue struct {
		// Rule is the rule the file breaks.
		Rule SourceRule `json:"rule"`
		// Service is the inventory key that owns File. It is empty only for
		// RuleUnknownService, where no designed service owns the file.
		Service string `json:"service"`
		// File is the module-relative, slash-separated source file.
		File string `json:"file"`
		// Imported is the import path an import rule refuses. It is empty for
		// whole-file rules.
		Imported string `json:"imported,omitempty"`
		// Content is the hex SHA-256 of File's bytes for a whole-file rule,
		// whose early refusal leaves the file's imports unjudged. Any edit,
		// including an added import, changes the issue. It is empty for import
		// rules.
		Content string `json:"content,omitempty"`
	}

	// SourceFinding is one service-source issue with its explanation.
	SourceFinding struct {
		SourceIssue
		// Message explains the rule and names the package involved. It is
		// for display only and never part of the issue's identity.
		Message string
	}
)

// Whole-file rules refuse a file's location before its imports are judged.
const (
	// RuleUnknownService refuses a file in a package no designed service owns.
	RuleUnknownService SourceRule = "unknown_service"
	// RuleLooseClientSource refuses a file directly in a service's clients folder.
	RuleLooseClientSource SourceRule = "loose_client_source"
	// RuleUndeclaredClient refuses a client folder with no declared C4 relationship.
	RuleUndeclaredClient SourceRule = "undeclared_client"
	// RuleClientLayout refuses a client subpackage other than the client and its mocks.
	RuleClientLayout SourceRule = "client_layout"
	// RuleMockLayout refuses a file other than mock_gen.go in a client's mocks package.
	RuleMockLayout SourceRule = "mock_layout"
	// RuleInternalClientSource refuses a hand-written file in an internal client package.
	RuleInternalClientSource SourceRule = "internal_client_source"
)

// Import rules refuse one import of an otherwise admitted file.
const (
	// RuleOtherService refuses an import of another service's package.
	RuleOtherService SourceRule = "other_service"
	// RuleAuthoredDesign refuses a runtime import of an authored design package.
	RuleAuthoredDesign SourceRule = "authored_design"
	// RuleIgnoredSource refuses an import from a fixture or ignored folder.
	RuleIgnoredSource SourceRule = "ignored_source"
	// RuleForeignGenerated refuses a generated package outside the service's contract.
	RuleForeignGenerated SourceRule = "foreign_generated"
	// RuleModulePackage refuses a module package outside the service and its contract.
	RuleModulePackage SourceRule = "module_package"
	// RuleDirectPulse refuses a direct Pulse import in business code.
	RuleDirectPulse SourceRule = "direct_pulse"
)

// ScanServiceSources reads every Go file in the service source trees under
// dir, including tests and files for other platforms. It uses only the
// supplied inventory and the module path and in-module replacements in dir's
// go.mod; it never runs the go command or reads the network. Nested modules
// are not scanned. A symbolic link, read, parse, go.mod or cancellation
// problem is an error, never a finding.
func ScanServiceSources(ctx context.Context, dir, entryDir string, inventory Inventory) (_ []SourceFinding, retErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open checked module: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	modules, err := readModuleImports(root, inventory, entryDir)
	if err != nil {
		return nil, err
	}
	return checkServiceSources(ctx, root, newSymlinkChecker(ctx, root), inventory, modules)
}

// ScanDesignImports checks authored service designs against the placements
// resolved for a proposal and the packages in its pinned project. It returns
// every finding the placements decide, such as an import of another service's
// runtime package or of a module package that is not shared constants. A
// design in a services/<folder>/design folder that no placement owns is judged
// by the same design rules with no service, as Build judges it. A caller
// needs an evaluated package inventory to report RuleForeignGenerated.
// The caller owns source. Inspection errors cannot be treated as reviewed imports.
func ScanDesignImports(
	ctx context.Context, authored map[string]string, goMod, entryDir string,
	locations map[string]ServiceLocation, source contractSource,
) ([]SourceFinding, error) {
	return scanDesignImports(ctx, authored, goMod, entryDir, locations, nil, source)
}

// ScanAuthoredServicePackageImports checks the proposed authored files with
// the actual generated package ownership alongside the service placements.
func ScanAuthoredServicePackageImports(
	ctx context.Context, authored map[string]string, goMod string,
	layout ServiceSourceLayout, source contractSource,
) ([]SourceFinding, error) {
	return scanDesignImports(ctx, authored, goMod, layout.EntryDir, layout.Inventory.Locations(), layout.Inventory, source)
}

// scanDesignImports applies the same source rules with the package facts
// available to the caller. Only the evaluated plan can decide generated ownership.
func scanDesignImports(
	ctx context.Context, authored map[string]string, goMod, entryDir string,
	locations map[string]ServiceLocation, inventory Inventory, source contractSource,
) ([]SourceFinding, error) {
	modules, err := parseModuleImports([]byte(goMod), locations, source, entryDir)
	if err != nil {
		return nil, err
	}
	var findings []SourceFinding
	for _, name := range slices.Sorted(maps.Keys(authored)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := path.Dir(name)
		key, local, owned := modules.serviceAt(dir)
		if !owned {
			local, owned = serviceDesignFolder(dir)
		}
		if !owned || !isDesign(local) && dir != entryDir ||
			slices.ContainsFunc(strings.Split(name, "/"), isSkippedPackageName) {
			continue
		}
		service := Service{ServiceLocation: locations[key]}
		if inventory != nil {
			service = inventory[key]
		}
		issues, err := modules.checkServiceImports(name, []byte(authored[name]), key, local, service, false)
		if err != nil {
			return nil, err
		}
		for _, issue := range issues {
			if inventory != nil || issue.Rule != RuleForeignGenerated {
				findings = append(findings, issue)
			}
		}
	}
	return findings, nil
}

// PartitionSourceFindings splits findings into those matched by a known issue
// and the rest, keeping their order. Each issue in known admits as many
// findings as it occurs there, so a repeated import or another file with the
// same whole-file refusal is unmatched. Message plays no part in matching.
func PartitionSourceFindings(findings []SourceFinding, known []SourceIssue) (matched, unmatched []SourceFinding) {
	remaining := make(map[SourceIssue]int, len(known))
	for _, issue := range known {
		remaining[issue]++
	}
	for _, finding := range findings {
		if remaining[finding.SourceIssue] > 0 {
			remaining[finding.SourceIssue]--
			matched = append(matched, finding)
			continue
		}
		unmatched = append(unmatched, finding)
	}
	return matched, unmatched
}

// ImportLines returns the line of every import of imported in one file's
// committed bytes, ascending. Lines are physical lines of data: a //line
// directive does not move them, so each number is a line the person reads.
// The caller passes the bytes the check read for a finding of an import rule;
// a file that does not parse, or that no longer imports imported, is an error
// because it cannot be the file the check judged.
func ImportLines(name string, data []byte, imported string) ([]int, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, name, data, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse imports of %s: %w", name, err)
	}
	var lines []int
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read import path in %s: %w", name, err)
		}
		if importPath == imported {
			lines = append(lines, files.PositionFor(spec.Path.Pos(), false).Line)
		}
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("%s does not import %s", name, imported)
	}
	return lines, nil
}

// RemainingSourceIssues intersects one changed file's reviewed occurrences
// with its committed contents at the start of a later build. The caller groups
// the evidence by file and supplies a nonempty group. The candidate check
// still evaluates every rule. A version that does not parse cannot show that
// the reviewed imports survived it, so the file keeps none of them.
func RemainingSourceIssues(known []SourceIssue, data []byte) []SourceIssue {
	if known[0].Content != "" {
		if known[0].Content == contentDigest(data) {
			return known
		}
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), known[0].File, data, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	counts := make(map[string]int, len(file.Imports))
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil
		}
		counts[imported]++
	}
	var kept []SourceIssue
	for _, issue := range known {
		if counts[issue.Imported] > 0 {
			kept = append(kept, issue)
			counts[issue.Imported]--
		}
	}
	return kept
}

// ReviewedDesignIssues restates a review's accepted issues in the current
// rules. A check from before service design folders were judged by their role
// refused each file in a services/<folder>/design folder that no service owns
// as one RuleUnknownService issue pinned to the file's bytes, and the person
// could leave that file as it is. No check reports that issue any more, so it
// is replaced by the import issues the current check finds in the same file
// within the reviewed project, which source reads at the reviewed commit.
// Every other issue is returned unchanged. A finding that a later commit
// causes, such as an import whose package stopped being shared constants, is
// not among the replacements, so it still needs review. The caller passes
// only issues whose file has not changed since the review; a file whose bytes
// differ from its issue is an error.
func ReviewedDesignIssues(
	reviewed []SourceIssue, source contractSource, selectEntry func() (string, error),
) ([]SourceIssue, error) {
	if !slices.ContainsFunc(reviewed, unownedDesignIssue) {
		return reviewed, nil
	}
	mod, err := readSource(source, "go.mod")
	if err != nil {
		return nil, err
	}
	raw, err := readSource(source, InventoryPath)
	if err != nil {
		return nil, err
	}
	inventory, err := ParseInventory(raw)
	if err != nil {
		return nil, err
	}
	entryDir, err := selectEntry()
	if err != nil {
		return nil, err
	}
	modules, err := parseModuleImports(mod, inventory.Locations(), source, entryDir)
	if err != nil {
		return nil, err
	}
	issues := make([]SourceIssue, 0, len(reviewed))
	for _, issue := range reviewed {
		if !unownedDesignIssue(issue) {
			issues = append(issues, issue)
			continue
		}
		data, err := readSource(source, issue.File)
		if err != nil {
			return nil, err
		}
		if contentDigest(data) != issue.Content {
			return nil, fmt.Errorf("reviewed file %s differs from its check record", issue.File)
		}
		findings, err := checkServiceSource(modules, issue.File, data, inventory)
		if err != nil {
			return nil, err
		}
		for _, finding := range findings {
			issues = append(issues, finding.SourceIssue)
		}
	}
	return issues, nil
}

// finding presents a source finding in the form Check and CheckService
// return, naming the file's package.
func (f SourceFinding) finding() Finding {
	return Finding{Package: path.Dir(f.File), File: f.File, Message: f.Message}
}

// sourceFindings presents source findings in the form Check returns.
func sourceFindings(findings []SourceFinding) []Finding {
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.finding())
	}
	return out
}

// contentDigest returns the hex SHA-256 of a source file's bytes.
func contentDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// unownedDesignIssue reports whether issue is the whole-file refusal an
// earlier check gave a file in a service design folder no service owned.
func unownedDesignIssue(issue SourceIssue) bool {
	_, design := serviceDesignFolder(path.Dir(issue.File))
	return issue.Rule == RuleUnknownService && design
}

// readSource reads one regular module file in full from source.
func readSource(source contractSource, name string) ([]byte, error) {
	input, err := source.OpenFile(name)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(input)
	if err := errors.Join(err, input.Close()); err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return data, nil
}
