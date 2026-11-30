// This file binds Markdown specifications to the symbols the Studio compiler
// resolved. The design document parser owns the Markdown and anchor grammar.
package designeval

import (
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
)

// bindDocs returns author-written documents and read-only design source with
// the unresolved references and missing service documents found by designdoc.
func (c *studioCompiler) bindDocs(authored map[string]string) {
	parsed := c.out.ParsedDocs
	doc := &genhighbay.StudioDesignDocsItem{
		Files: append([]string{}, parsed.Files...), HasModularIndex: parsed.HasModularIndex,
		ServiceDocs: parsed.ServiceDocs, DecisionDocs: parsed.DecisionDocs,
		Refs:          make([]*genhighbay.StudioDesignDocRefItem, 0, len(parsed.Refs)),
		MarkdownFiles: map[string]string{}, SourceFiles: map[string]string{},
	}
	for _, path := range parsed.Files {
		doc.MarkdownFiles[path] = authored[path]
	}
	for _, ref := range parsed.Refs {
		doc.Refs = append(doc.Refs, &genhighbay.StudioDesignDocRefItem{
			File: ref.File, Line: ref.Line, Kind: string(ref.Kind), Target: ref.Target,
		})
	}
	for _, service := range c.out.ServiceContracts {
		service.DocFile = optionalStudioText(parsed.ServiceDocs[service.ServiceKey])
	}
	legacy := true
	for path, content := range authored {
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		doc.SourceFiles[path] = content
		if strings.HasPrefix(path, "services/") || strings.HasPrefix(path, "diagram/") {
			legacy = false
		}
	}
	for _, entry := range designdoc.Validate(parsed, c.docSymbols(), legacy) {
		item := &genhighbay.StudioDesignDiagnosticItem{
			Code: entry.Code, TargetKey: optionalStudioText(entry.TargetKey),
			File: optionalStudioText(entry.File), Message: entry.Message,
		}
		if entry.Line > 0 {
			item.Line = &entry.Line
		}
		c.out.Diagnostics = append(c.out.Diagnostics, item)
	}
	c.out.StudioDocs = doc
}

// docSymbols collects the keys that document anchors address in the four
// layers after the system's contracts have been bound.
func (c *studioCompiler) docSymbols() designdoc.SymbolInventory {
	symbols := designdoc.SymbolInventory{
		Services: map[string]struct{}{}, Methods: map[string]struct{}{}, Events: map[string]struct{}{},
		Clients: map[string]struct{}{}, Flows: map[string]struct{}{},
	}
	for _, service := range c.out.ServiceContracts {
		symbols.Services[service.ServiceKey] = struct{}{}
		for _, method := range service.Methods {
			symbols.Methods[service.ServiceKey+"."+method.Name] = struct{}{}
		}
	}
	for _, stream := range c.out.PulseStreams {
		for topic := range stream.Topics {
			symbols.Events[stream.Key+"."+topic] = struct{}{}
		}
	}
	for _, pool := range c.out.PulsePools {
		for job := range pool.Jobs {
			symbols.Events[pool.Key+"."+job] = struct{}{}
		}
	}
	for key := range c.clients {
		symbols.Clients[key] = struct{}{}
	}
	for _, flow := range c.out.Flows {
		symbols.Flows[flow.Key] = struct{}{}
	}
	return symbols
}
