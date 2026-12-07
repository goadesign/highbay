// Package designdoc parses modular Markdown design specifications under
// docs/design/ and validates @symbol cross-references and per-service
// specification completeness against the evaluated system inventory.
package designdoc

import (
	"bytes"
	"cmp"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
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
		// Files lists the sorted repository-relative Markdown paths under docs/design/ included in the snapshot.
		Files []string `json:"files"`
		// HasModularIndex reports whether docs/design/index.md exists and is non-empty.
		HasModularIndex bool `json:"has_modular_index"`
		// ServiceDocs maps each service key to its non-empty specification path.
		// The overview can specify the index service with @service:index.
		ServiceDocs map[string]string `json:"service_docs"`
		// DecisionDocs maps decision key "<key>" to its docs/design/decisions/<key>.md path when non-empty.
		DecisionDocs map[string]string `json:"decision_docs"`
		// Refs lists all extracted @symbol references outside block code/comments in file/line order.
		Refs []SymbolRef `json:"refs"`
		// firstLocalLinkFile identifies the first file containing a link to a machine-local path.
		firstLocalLinkFile string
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
	// modularIndexPath is the system overview and the specification path
	// for a service keyed index when the file also binds that service.
	modularIndexPath = "docs/design/index.md"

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

	// maxSymbolKindLen bounds the prefix scan after '@' ("service" is 7 bytes).
	maxSymbolKindLen = len("service")
)

var (
	// markdownParser parses CommonMark + GFM tables/autolinks so @symbol extraction
	// walks only visible AST text and inline code spans.
	markdownParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()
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
		if !strings.HasPrefix(clean, "docs/design/") || !strings.HasSuffix(clean, ".md") {
			continue
		}
		content := files[rawPath]
		cleanFiles[clean] = content
		trimmed := strings.TrimSpace(content)
		switch {
		case clean == modularIndexPath:
			out.HasModularIndex = trimmed != ""
		case strings.HasPrefix(clean, "docs/design/decisions/"):
			base := strings.TrimSuffix(path.Base(clean), ".md")
			if path.Dir(clean) == "docs/design/decisions" && base != "" && trimmed != "" {
				out.DecisionDocs[base] = clean
			}
		case path.Dir(clean) == "docs/design":
			base := strings.TrimSuffix(path.Base(clean), ".md")
			if base != "" && trimmed != "" {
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
		refs, localLink := inspectMarkdown(docPath, cleanFiles[docPath])
		out.Refs = append(out.Refs, refs...)
		if localLink && out.firstLocalLinkFile == "" {
			out.firstLocalLinkFile = docPath
		}
		if docPath == modularIndexPath && slices.ContainsFunc(refs, func(ref SymbolRef) bool {
			return ref.Kind == SymbolService && ref.Target == "index"
		}) {
			out.ServiceDocs["index"] = docPath
		}
	}
	return out
}

// ValidatePortableLinks refuses a local link before the evaluator publishes a design.
// The error names the document without quoting the author's private destination.
func (p *ParsedDocs) ValidatePortableLinks() error {
	if p.firstLocalLinkFile != "" {
		return fmt.Errorf("%s links to a local file. Use a shared URL or a path inside the repository", p.firstLocalLinkFile)
	}
	return nil
}

// IsLocalReference reports whether a path or link depends on this machine.
// Relative paths start at the directory of file. Use "." for paths relative
// to the repository root. Shared URLs and paths inside the repository are portable.
func IsLocalReference(file, reference string) bool {
	scheme, suffix, hasScheme := strings.Cut(reference, ":")
	if hasScheme && (strings.EqualFold(scheme, "file") || len(scheme) == 1 &&
		(strings.HasPrefix(suffix, "/") || strings.HasPrefix(suffix, `\`))) {
		return true
	}
	if u, err := url.Parse(reference); err == nil {
		if u.IsAbs() {
			return false
		}
		if u.Host != "" {
			return true
		}
		reference = u.Path
	}
	target := strings.ReplaceAll(reference, `\`, "/")
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, "~/") {
		return true
	}
	joined := path.Join(path.Dir(file), target)
	return joined == ".." || strings.HasPrefix(joined, "../")
}

// Validate checks the modular overview, service specifications, and their
// references against the symbols declared by the evaluated system.
func Validate(parsed *ParsedDocs, symbols SymbolInventory) []Diagnostic {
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

	serviceKeys := make([]string, 0, len(symbols.Services))
	for svc := range symbols.Services {
		serviceKeys = append(serviceKeys, svc)
	}
	slices.Sort(serviceKeys)

	if len(serviceKeys) > 0 && !parsed.HasModularIndex {
		diags = append(diags, Diagnostic{
			Code:      CodeMissingServiceDoc,
			File:      modularIndexPath,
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
		if !ok && svc == "index" && parsed.HasModularIndex {
			docFile, ok = modularIndexPath, true
		}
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

// inspectMarkdown parses content as CommonMark + GFM and walks the AST, checking
// link destinations separately from prose and extracting
// @kind:target references only from visible ast.Text nodes (including inline
// ast.CodeSpan children, emphasis, headings, lists, blockquotes, GFM tables,
// and visible link labels) while skipping fenced/indented code blocks, HTML
// blocks/inline HTML comments, autolinks, and link/image URL destinations.
func inspectMarkdown(file, content string) ([]SymbolRef, bool) {
	source := []byte(content)
	if len(source) == 0 {
		return nil, false
	}
	newlines := indexNewlines(source)
	doc := markdownParser.Parse(text.NewReader(source))

	var refs []SymbolRef
	var localLink bool
	if err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			localLink = localLink || IsLocalReference(file, string(node.URL(source)))
			return ast.WalkSkipChildren, nil
		case *ast.Link:
			localLink = localLink || IsLocalReference(file, string(node.Destination))
		case *ast.Image:
			localLink = localLink || IsLocalReference(file, string(node.Destination))
		case *ast.Text:
			if isContinuationOfPrevText(node) {
				return ast.WalkContinue, nil
			}
			inCodeSpan := node.Parent() != nil && node.Parent().Kind() == ast.KindCodeSpan
			refs = append(refs, scanTextSegment(file, source, newlines, coalesceAdjacentText(node), inCodeSpan)...)
		}
		return ast.WalkContinue, nil
	}); err != nil {
		// The visitor above never returns a non-nil error.
		panic(fmt.Sprintf("walk design doc AST for %s: %v", file, err))
	}
	return refs, localLink
}

// isContinuationOfPrevText reports whether node is immediately contiguous in
// source with its preceding sibling *ast.Text (goldmark splits text segments
// at candidate '_'/'*' delimiters during inline scanning).
func isContinuationOfPrevText(node *ast.Text) bool {
	prev, ok := node.PreviousSibling().(*ast.Text)
	if !ok {
		return false
	}
	return prev.Segment.Stop == node.Segment.Start &&
		!prev.SoftLineBreak() &&
		!prev.HardLineBreak() &&
		prev.IsRaw() == node.IsRaw()
}

// coalesceAdjacentText merges contiguous sibling *ast.Text segments into a
// single source byte range so snake_case identifiers like orders.unknown_rpc
// are scanned whole while outer emphasis delimiters remain stripped.
func coalesceAdjacentText(first *ast.Text) text.Segment {
	seg := first.Segment
	cur := first
	for {
		next, ok := cur.NextSibling().(*ast.Text)
		if !ok || cur.Segment.Stop != next.Segment.Start || cur.SoftLineBreak() || cur.HardLineBreak() || cur.IsRaw() != next.IsRaw() {
			return seg
		}
		seg.Stop = next.Segment.Stop
		cur = next
	}
}

// indexNewlines returns the byte offsets of every '\n' in source so AST byte
// offsets map to exact 1-based line numbers via binary search.
func indexNewlines(source []byte) []int {
	var offsets []int
	for i, b := range source {
		if b == '\n' {
			offsets = append(offsets, i)
		}
	}
	return offsets
}

// lineForOffset returns the 1-based line number containing byte offset pos.
func lineForOffset(newlines []int, pos int) int {
	idx, _ := slices.BinarySearch(newlines, pos)
	return idx + 1
}

// isEscapedAt reports whether source[absPos] is preceded by an odd number of
// backslash escape bytes outside a code span.
func isEscapedAt(source []byte, absPos int) bool {
	slashes := 0
	for i := absPos - 1; i >= 0 && source[i] == '\\'; i-- {
		slashes++
	}
	return slashes%2 == 1
}

// scanTextSegment extracts @<kind>:<target> references from one ast.Text byte
// segment while rejecting backslash-escaped \@ (outside code spans) and
// email/path substrings such as support@service:example.com.
func scanTextSegment(file string, source []byte, newlines []int, seg text.Segment, inCodeSpan bool) []SymbolRef {
	segmentBytes := seg.Value(source)
	var refs []SymbolRef
	for i := 0; i < len(segmentBytes); {
		if segmentBytes[i] != '@' {
			i++
			continue
		}
		absPos := seg.Start + i
		if !inCodeSpan && isEscapedAt(source, absPos) {
			i++
			continue
		}
		if i > 0 && isEmailOrPathPrefixByte(segmentBytes[i-1]) {
			i++
			continue
		}
		kind, target, consumed, ok := parseSymbolAt(segmentBytes[i+1:])
		if !ok {
			i++
			continue
		}
		refs = append(refs, SymbolRef{
			File:   file,
			Line:   lineForOffset(newlines, absPos),
			Kind:   kind,
			Target: target,
		})
		i += 1 + consumed
	}
	return refs
}

// isEmailOrPathPrefixByte reports whether b precedes @ in an email address,
// URL credential, or composite token rather than Markdown punctuation/whitespace.
func isEmailOrPathPrefixByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '.' || b == '+' || b == '-' || b == '/' || b == ':' || b == '@'
}

// parseSymbolAt parses "<kind>:<target>" starting right after '@' in O(target)
// bytes without allocating strings for unmatched '@' characters.
func parseSymbolAt(rest []byte) (SymbolKind, string, int, bool) {
	prefixWindow := rest[:min(len(rest), maxSymbolKindLen+1)]
	colon := bytes.IndexByte(prefixWindow, ':')
	if colon <= 0 {
		return "", "", 0, false
	}
	kind, ok := matchSymbolKind(rest[:colon])
	if !ok {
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
	trimmedEnd := end
	for trimmedEnd > 0 && (after[trimmedEnd-1] == '.' || after[trimmedEnd-1] == '-' || after[trimmedEnd-1] == '/') {
		trimmedEnd--
	}
	if trimmedEnd == 0 {
		return "", "", 0, false
	}
	return kind, string(after[:trimmedEnd]), colon + 1 + trimmedEnd, true
}

// matchSymbolKind matches raw kind bytes against the 5 supported symbol kinds
// with zero heap allocation.
func matchSymbolKind(raw []byte) (SymbolKind, bool) {
	switch string(raw) {
	case "service":
		return SymbolService, true
	case "method":
		return SymbolMethod, true
	case "event":
		return SymbolEvent, true
	case "client":
		return SymbolClient, true
	case "flow":
		return SymbolFlow, true
	default:
		return "", false
	}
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
