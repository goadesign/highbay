// Package designdoc parses modular Markdown design specifications under
// docs/design/ and validates @symbol cross-references and per-service
// specification completeness against the evaluated system inventory.
package designdoc

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
)

type (
	// SymbolKind classifies an @symbol anchor in a Markdown design document.
	SymbolKind string

	// SymbolRef records one parsed @symbol reference and its source location.
	SymbolRef struct {
		// File is the clean slash-separated repository-relative Markdown path.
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
		// HasLegacyDoc reports whether temporary pre-cutover docs/design.md exists and is non-empty.
		HasLegacyDoc bool `json:"has_legacy_doc"`
		// ServiceDocs maps service key "<svc>" to its docs/design/<svc>.md path when non-empty.
		ServiceDocs map[string]string `json:"service_docs"`
		// DecisionDocs maps decision key "<key>" to its docs/design/decisions/<key>.md path when non-empty.
		DecisionDocs map[string]string `json:"decision_docs"`
		// Refs lists all extracted @symbol references outside block code/comments in file/line order.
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
	// validSymbolKinds lists the supported @<kind>:<target> prefixes.
	validSymbolKinds = []string{"service", "method", "event", "client", "flow"}
)

// Parse inspects a map of repository-relative file contents, normalizing paths
// (such as "./docs/design/orders.md" -> "docs/design/orders.md"), indexing
// modular docs/design/**/*.md files, and extracting all @symbol anchors in
// visible Markdown text and inline code spans while skipping fenced/indented
// code blocks (including inside blockquotes and lists) and HTML comments.
func Parse(files map[string]string) *ParsedDocs {
	out := &ParsedDocs{
		ServiceDocs:  make(map[string]string),
		DecisionDocs: make(map[string]string),
	}
	cleanFiles := make(map[string]string, len(files))
	rawKeys := make([]string, 0, len(files))
	for k := range files {
		rawKeys = append(rawKeys, k)
	}
	slices.Sort(rawKeys)

	for _, rawPath := range rawKeys {
		clean := path.Clean(strings.TrimPrefix(rawPath, "./"))
		if !isDesignDocPath(clean) {
			continue
		}
		content := files[rawPath]
		cleanFiles[clean] = content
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

	docPaths := make([]string, 0, len(cleanFiles))
	for clean := range cleanFiles {
		docPaths = append(docPaths, clean)
	}
	slices.Sort(docPaths)
	out.Files = docPaths

	for _, docPath := range docPaths {
		out.Refs = append(out.Refs, extractRefs(docPath, cleanFiles[docPath])...)
	}
	return out
}

// Validate checks parsed design documents against symbols. When legacySingleDoc
// is true (temporary bridge for pre-cutover in-repo fixtures), docs/design.md
// satisfies file presence while any @symbol anchors present are still verified.
func Validate(parsed *ParsedDocs, symbols SymbolInventory, legacySingleDoc bool) []Diagnostic {
	if parsed == nil {
		parsed = &ParsedDocs{}
	}
	var diags []Diagnostic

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

	if legacySingleDoc && parsed.HasLegacyDoc && !parsed.HasModularIndex && len(parsed.ServiceDocs) == 0 {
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

// isDesignDocPath reports whether cleanPath is docs/design.md or a Markdown file under docs/design/.
func isDesignDocPath(cleanPath string) bool {
	if cleanPath == "docs/design.md" {
		return true
	}
	return strings.HasPrefix(cleanPath, "docs/design/") && strings.HasSuffix(cleanPath, ".md")
}

// extractRefs strips HTML comments (preserving line numbers) and scans
// CommonMark lines, skipping fenced code blocks (including inside blockquotes
// and list items) and 4-space indented code blocks while extracting @kind:target
// references from visible text, emphasis (**@service:x**), links, tables, and inline code spans.
func extractRefs(file, content string) []SymbolRef {
	stripped := maskHTMLComments(content)
	lines := strings.Split(stripped, "\n")
	var (
		refs            []SymbolRef
		inFence         bool
		fenceChar       byte
		fenceLen        int
		fenceQuoteDepth int
		prevBlank       = true
		inIndentedCode  bool
	)
	for idx, rawLine := range lines {
		unquoted, quoteDepth := stripBlockquoteMarkers(rawLine)
		// CommonMark §5.1: leaving the blockquote depth that opened a fenced
		// code block closes that block automatically before evaluating the new line.
		if inFence && quoteDepth < fenceQuoteDepth {
			inFence = false
		}

		bodyAfterContainers := stripListMarker(unquoted)
		trimmedLeft := strings.TrimLeft(bodyAfterContainers, " ")
		leadingSpaces := expandedIndentWidth(unquoted)

		if !inFence {
			if inIndentedCode {
				if strings.TrimSpace(unquoted) == "" {
					continue
				}
				if leadingSpaces >= 4 {
					continue
				}
				inIndentedCode = false
			} else if prevBlank && leadingSpaces >= 4 && strings.TrimSpace(unquoted) != "" {
				inIndentedCode = true
				prevBlank = false
				continue
			}
		}

		if leadingSpaces-expandedIndentWidth(bodyAfterContainers) < 4 || inFence {
			if ch, n, ok := leadingFence(trimmedLeft); ok {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = n
					fenceQuoteDepth = quoteDepth
					prevBlank = false
					continue
				}
				if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmedLeft[n:]) == "" {
					inFence = false
					prevBlank = false
					continue
				}
			}
		}
		if inFence {
			continue
		}

		prevBlank = strings.TrimSpace(unquoted) == ""
		refs = append(refs, scanInlineSymbols(file, idx+1, unquoted)...)
	}
	return refs
}

// maskHTMLComments replaces <!-- ... --> regions with spaces while preserving
// newline characters so line numbers remain exact.
func maskHTMLComments(s string) string {
	if !strings.Contains(s, "<!--") {
		return s
	}
	buf := []byte(s)
	i := 0
	for i < len(buf) {
		start := strings.Index(string(buf[i:]), "<!--")
		if start < 0 {
			break
		}
		start += i
		endRel := strings.Index(string(buf[start+4:]), "-->")
		end := len(buf)
		if endRel >= 0 {
			end = start + 4 + endRel + 3
		}
		for k := start; k < end; k++ {
			if buf[k] != '\n' {
				buf[k] = ' '
			}
		}
		i = end
	}
	return string(buf)
}

// stripBlockquoteMarkers strips leading CommonMark `>` markers (with up to 3
// leading spaces each) and returns the remaining text plus blockquote depth.
func stripBlockquoteMarkers(line string) (string, int) {
	rest := line
	depth := 0
	for {
		trimmed := strings.TrimLeft(rest, " ")
		if len(rest)-len(trimmed) > 3 || !strings.HasPrefix(trimmed, ">") {
			return rest, depth
		}
		depth++
		rest = trimmed[1:]
		if strings.HasPrefix(rest, " ") {
			rest = rest[1:]
		} else if strings.HasPrefix(rest, "\t") {
			rest = rest[1:]
		}
	}
}

// stripListMarker removes a single leading bullet (-, *, +) or ordered (1., 1))
// list marker when followed by whitespace so fenced blocks inside list items are recognized.
func stripListMarker(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 2 {
		return line
	}
	if (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && (trimmed[1] == ' ' || trimmed[1] == '\t') {
		return trimmed[2:]
	}
	n := 0
	for n < len(trimmed) && n < 9 && trimmed[n] >= '0' && trimmed[n] <= '9' {
		n++
	}
	if n > 0 && n+1 < len(trimmed) && (trimmed[n] == '.' || trimmed[n] == ')') && (trimmed[n+1] == ' ' || trimmed[n+1] == '\t') {
		return trimmed[n+2:]
	}
	return line
}

// expandedIndentWidth computes leading indentation in spaces (tabs count as 4).
func expandedIndentWidth(s string) int {
	w := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			w++
		case '\t':
			w += 4
		default:
			return w
		}
	}
	return w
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
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

// scanInlineSymbols scans a visible Markdown line for @<kind>:<target> anchors,
// supporting inline code spans (`@service:orders`), emphasis (**@service:orders**),
// links, and tables while rejecting escaped \@ and email/URL substrings (a@service:x).
func scanInlineSymbols(file string, lineNum int, line string) []SymbolRef {
	var (
		refs       []SymbolRef
		inCodeSpan bool
		codeTicks  int
	)
	for i := 0; i < len(line); {
		if line[i] == '`' {
			ticks := 0
			for i+ticks < len(line) && line[i+ticks] == '`' {
				ticks++
			}
			if !inCodeSpan {
				// Only enter code span if a matching closing run of `ticks` backticks exists on this line.
				if hasClosingBackticks(line[i+ticks:], ticks) {
					inCodeSpan = true
					codeTicks = ticks
				}
			} else if ticks == codeTicks {
				inCodeSpan = false
				codeTicks = 0
			}
			i += ticks
			continue
		}
		if !inCodeSpan && line[i] == '\\' && i+1 < len(line) {
			i += 2
			continue
		}
		if line[i] != '@' {
			i++
			continue
		}
		if i > 0 && isEmailOrPathPrefixByte(line[i-1]) {
			i++
			continue
		}
		kind, target, consumed, ok := parseSymbolAt(line[i+1:])
		if !ok {
			i++
			continue
		}
		refs = append(refs, SymbolRef{
			File:   file,
			Line:   lineNum,
			Kind:   SymbolKind(kind),
			Target: target,
		})
		i += 1 + consumed
	}
	return refs
}

// hasClosingBackticks reports whether rest contains an exact run of want backticks.
func hasClosingBackticks(rest string, want int) bool {
	for i := 0; i < len(rest); {
		if rest[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(rest) && rest[i+n] == '`' {
			n++
		}
		if n == want {
			return true
		}
		i += n
	}
	return false
}

// isEmailOrPathPrefixByte reports whether b precedes @ in an email address,
// URL credential, or composite token rather than Markdown punctuation/whitespace.
func isEmailOrPathPrefixByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '.' || b == '+' || b == '-' || b == '/' || b == ':' || b == '@'
}

// parseSymbolAt parses "<kind>:<target>" starting right after '@'.
func parseSymbolAt(rest string) (string, string, int, bool) {
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 {
		return "", "", 0, false
	}
	kind := rest[:colon]
	if !slices.Contains(validSymbolKinds, kind) {
		return "", "", 0, false
	}
	after := rest[colon+1:]
	if len(after) == 0 || !isTargetStartByte(after[0]) {
		return "", "", 0, false
	}
	end := 1
	for end < len(after) && isTargetBodyByte(after[end]) {
		end++
	}
	rawTarget := after[:end]
	target := strings.TrimRight(rawTarget, ".-/_")
	if target == "" {
		return "", "", 0, false
	}
	return kind, target, colon + 1 + len(target), true
}

// isTargetStartByte checks the first character of a symbol target.
func isTargetStartByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// isTargetBodyByte checks subsequent characters of a symbol target.
// Note that '*' and '`' are excluded so **@service:orders** and `@service:orders`
// stop cleanly at the closing delimiter.
func isTargetBodyByte(b byte) bool {
	return isTargetStartByte(b) || b == '.' || b == '_' || b == '-' || b == '/'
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
