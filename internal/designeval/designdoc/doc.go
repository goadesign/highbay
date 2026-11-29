// Package designdoc parses modular Markdown design specifications under
// docs/design/ (plus legacy single-file docs/design.md) and validates @symbol
// cross-references and per-service specification completeness against the
// evaluated system inventory.
package designdoc

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

type (
	// SymbolKind classifies an @symbol anchor in a Markdown design document.
	SymbolKind string

	// SymbolRef records one parsed @symbol reference and its source location.
	SymbolRef struct {
		// File is the slash-separated repository-relative Markdown path.
		File string `json:"file"`
		// Line is the 1-based line number where the reference appears.
		Line int `json:"line"`
		// Kind is "service", "method", "event", "client", or "flow".
		Kind SymbolKind `json:"kind"`
		// Target is the referenced identifier (for example "orders" or "orders.place_order").
		Target string `json:"target"`
	}

	// ParsedDocs holds the parsed design document inventory and extracted @symbol anchors.
	ParsedDocs struct {
		// Files lists the sorted repository-relative Markdown paths under docs/design* included in the snapshot.
		Files []string `json:"files"`
		// HasModularIndex reports whether docs/design/index.md exists and is non-empty.
		HasModularIndex bool `json:"has_modular_index"`
		// HasLegacyDoc reports whether legacy v1 docs/design.md exists and is non-empty.
		HasLegacyDoc bool `json:"has_legacy_doc"`
		// ServiceDocs maps service key "<svc>" to its docs/design/<svc>.md path when non-empty.
		ServiceDocs map[string]string `json:"service_docs"`
		// DecisionDocs maps decision key "<key>" to its docs/design/decisions/<key>.md path when non-empty.
		DecisionDocs map[string]string `json:"decision_docs"`
		// Refs lists all extracted @symbol references outside fenced code blocks in file/line order.
		Refs []SymbolRef `json:"refs"`
	}

	// SymbolInventory holds the known cross-layer keys declared by the evaluated
	// Goa services, C4 model, Pulse streams/pools, and Story flows.
	SymbolInventory struct {
		// Services contains declared Goa Service / C4 service container keys ("orders").
		Services map[string]struct{}
		// Methods contains "service.method_or_tool" keys ("orders.place_order").
		Methods map[string]struct{}
		// Events contains "stream.topic" and "pool.job" keys ("order_events.order.placed").
		Events map[string]struct{}
		// Clients contains "caller.pkg" client wrapper keys ("gateway.orders").
		Clients map[string]struct{}
		// Flows contains declared Story Flow keys ("place-order").
		Flows map[string]struct{}
	}

	// Diagnostic reports a missing service specification or unresolved @symbol anchor.
	Diagnostic struct {
		// Code is CodeMissingServiceDoc or CodeMissingDocAnchor.
		Code string `json:"code"`
		// File is the repository-relative path associated with the diagnostic.
		File string `json:"file"`
		// Line is the 1-based line number for anchor diagnostics, or 0 for file-level checks.
		Line int `json:"line,omitempty"`
		// TargetKey is the missing service key or unresolved "@kind:target" symbol.
		TargetKey string `json:"target_key"`
		// Message is a plain-English explanation of what is missing and how to fix it.
		Message string `json:"message"`
	}
)

const (
	// SymbolService references a Goa Service / C4 Container (@service:<svc>).
	SymbolService SymbolKind = "service"
	// SymbolMethod references a service method or MCP tool (@method:<svc>.<op>).
	SymbolMethod SymbolKind = "method"
	// SymbolEvent references a Pulse stream topic or pool job (@event:<stream>.<topic>).
	SymbolEvent SymbolKind = "event"
	// SymbolClient references a generated isolated client package (@client:<caller>.<pkg>).
	SymbolClient SymbolKind = "client"
	// SymbolFlow references a Story Flow (@flow:<flow_key>).
	SymbolFlow SymbolKind = "flow"

	// CodeMissingServiceDoc reports that a declared service lacks docs/design/<svc>.md.
	CodeMissingServiceDoc = "missing_service_doc"
	// CodeMissingDocAnchor reports an @symbol anchor whose target does not exist in the evaluated design.
	CodeMissingDocAnchor = "missing_doc_anchor"
)

var (
	// symbolTokenPattern matches @kind:target tokens preceded by start-of-line or
	// delimiter punctuation/whitespace so email addresses (user@service:x) never match.
	symbolTokenPattern = regexp.MustCompile(`(?:^|[\s(\[` + "`" + `|,>;:])@(service|method|event|client|flow):([a-zA-Z0-9][a-zA-Z0-9._/-]*)`)
)

// Parse inspects a map of repository-relative file contents, indexing modular
// docs/design/**/*.md files (and legacy docs/design.md) and extracting all
// @symbol anchors outside fenced Markdown code blocks.
func Parse(files map[string]string) *ParsedDocs {
	out := &ParsedDocs{
		ServiceDocs:  make(map[string]string),
		DecisionDocs: make(map[string]string),
	}
	var docPaths []string
	for rawPath, content := range files {
		clean := path.Clean(strings.TrimPrefix(rawPath, "./"))
		if !isDesignDocPath(clean) {
			continue
		}
		docPaths = append(docPaths, clean)
		trimmed := strings.TrimSpace(content)
		switch {
		case clean == "docs/design.md":
			out.HasLegacyDoc = trimmed != ""
		case clean == "docs/design/index.md":
			out.HasModularIndex = trimmed != ""
		case strings.HasPrefix(clean, "docs/design/decisions/"):
			base := strings.TrimSuffix(path.Base(clean), ".md")
			if path.Dir(clean) == "docs/design/decisions" && base != "" && trimmed != "" {
				out.DecisionDocs[base] = clean
			}
		case path.Dir(clean) == "docs/design":
			base := strings.TrimSuffix(path.Base(clean), ".md")
			if base != "" && base != "index" && trimmed != "" {
				out.ServiceDocs[base] = clean
			}
		}
	}
	slices.Sort(docPaths)
	out.Files = docPaths

	for _, docPath := range docPaths {
		out.Refs = append(out.Refs, extractRefs(docPath, files[docPath])...)
	}
	return out
}

// Validate checks parsed design documents against symbols. When v1Layout is
// true and legacy docs/design.md is present without modular docs/design/,
// per-service file requirements are waived while any @symbol anchors present
// are still verified.
func Validate(parsed *ParsedDocs, symbols SymbolInventory, v1Layout bool) []Diagnostic {
	if parsed == nil {
		parsed = &ParsedDocs{}
	}
	var diags []Diagnostic

	// Check every extracted @symbol anchor against the evaluated inventory.
	for _, ref := range parsed.Refs {
		if !symbolExists(ref, symbols) {
			diags = append(diags, Diagnostic{
				Code:      CodeMissingDocAnchor,
				File:      ref.File,
				Line:      ref.Line,
				TargetKey: fmt.Sprintf("@%s:%s", ref.Kind, ref.Target),
				Message:   fmt.Sprintf("%s:%d references @%s:%s, which is not declared in the evaluated design", ref.File, ref.Line, ref.Kind, ref.Target),
			})
		}
	}

	// Enforce modular service specification coverage unless running on a pure v1 single-doc repo.
	if v1Layout && parsed.HasLegacyDoc && !parsed.HasModularIndex && len(parsed.ServiceDocs) == 0 {
		return sortDiagnostics(diags)
	}

	serviceKeys := make([]string, 0, len(symbols.Services))
	for svc := range symbols.Services {
		serviceKeys = append(serviceKeys, svc)
	}
	slices.Sort(serviceKeys)

	if len(serviceKeys) > 0 && !parsed.HasModularIndex {
		diags = append(diags, Diagnostic{
			Code:      CodeMissingServiceDoc,
			File:      "docs/design/index.md",
			TargetKey: "index",
			Message:   "system design overview docs/design/index.md is missing or empty",
		})
	}

	serviceAnchoredInFile := make(map[string]map[string]bool)
	for _, ref := range parsed.Refs {
		if ref.Kind != SymbolService {
			continue
		}
		if serviceAnchoredInFile[ref.File] == nil {
			serviceAnchoredInFile[ref.File] = make(map[string]bool)
		}
		serviceAnchoredInFile[ref.File][ref.Target] = true
	}

	for _, svc := range serviceKeys {
		expectedFile := "docs/design/" + svc + ".md"
		docFile, ok := parsed.ServiceDocs[svc]
		if !ok {
			diags = append(diags, Diagnostic{
				Code:      CodeMissingServiceDoc,
				File:      expectedFile,
				TargetKey: svc,
				Message:   fmt.Sprintf("service %q has no specification file at %s", svc, expectedFile),
			})
			continue
		}
		if !serviceAnchoredInFile[docFile][svc] {
			diags = append(diags, Diagnostic{
				Code:      CodeMissingServiceDoc,
				File:      docFile,
				TargetKey: svc,
				Message:   fmt.Sprintf("%s must include @service:%s to bind its specification to service %q", docFile, svc, svc),
			})
		}
	}

	return sortDiagnostics(diags)
}

// isDesignDocPath reports whether cleanPath is legacy docs/design.md or a Markdown file under docs/design/.
func isDesignDocPath(cleanPath string) bool {
	if cleanPath == "docs/design.md" {
		return true
	}
	return strings.HasPrefix(cleanPath, "docs/design/") && strings.HasSuffix(cleanPath, ".md")
}

// extractRefs scans Markdown lines, skipping fenced code blocks (``` or ~~~)
// while extracting @kind:target anchors in prose, headings, lists, tables, and inline code spans.
func extractRefs(file, content string) []SymbolRef {
	lines := strings.Split(content, "\n")
	var (
		refs      []SymbolRef
		inFence   bool
		fenceChar byte
		fenceLen  int
	)
	for idx, rawLine := range lines {
		trimmed := strings.TrimLeft(rawLine, " \t")
		if ch, n, ok := leadingFence(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
				continue
			}
		}
		if inFence {
			continue
		}
		matches := symbolTokenPattern.FindAllStringSubmatch(rawLine, -1)
		for _, m := range matches {
			target := strings.TrimRight(m[2], ".,;:)]`")
			if target == "" {
				continue
			}
			refs = append(refs, SymbolRef{
				File:   file,
				Line:   idx + 1,
				Kind:   SymbolKind(m[1]),
				Target: target,
			})
		}
	}
	return refs
}

// leadingFence detects a CommonMark fenced code block delimiter of >= 3 backticks or tildes.
func leadingFence(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// Backtick info strings cannot contain additional backticks on the opening fence line;
	// if they do, it is an inline code span such as ``` `@service:orders` ``` on one line.
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

// symbolExists checks whether ref resolves in the evaluated SymbolInventory.
func symbolExists(ref SymbolRef, symbols SymbolInventory) bool {
	var ok bool
	switch ref.Kind {
	case SymbolService:
		_, ok = symbols.Services[ref.Target]
	case SymbolMethod:
		_, ok = symbols.Methods[ref.Target]
	case SymbolEvent:
		_, ok = symbols.Events[ref.Target]
	case SymbolClient:
		_, ok = symbols.Clients[ref.Target]
	case SymbolFlow:
		_, ok = symbols.Flows[ref.Target]
	}
	return ok
}

// sortDiagnostics orders diagnostics deterministically by File, Line, Code, and TargetKey.
func sortDiagnostics(diags []Diagnostic) []Diagnostic {
	slices.SortFunc(diags, func(a, b Diagnostic) int {
		if c := cmp.Compare(a.File, b.File); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Line, b.Line); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Code, b.Code); c != 0 {
			return c
		}
		return cmp.Compare(a.TargetKey, b.TargetKey)
	})
	return diags
}
