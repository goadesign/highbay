// Package goldenpath embeds and serves the public Golden Path architecture
// playbook (`GOLDEN_PATH.md`) for building multi-service agentic platforms on
// the Goa Design suite (goa, goa-ai, pulse, clue, model, and chorus).
//
// Highbay serves the embedded playbook at the `highbay://golden-path` MCP
// resource so coding agents read it before drafting or reviewing a system design.
package goldenpath

//go:generate go run ./modelguide

import (
	_ "embed"
)

const (
	// ResourceURI is the canonical MCP resource URI serving the Golden Path playbook.
	ResourceURI = "highbay://golden-path"
)

var (
	// playbookMarkdown holds the embedded contents of GOLDEN_PATH.md.
	//
	//go:embed GOLDEN_PATH.md
	playbookMarkdown string

	// modelDiagramMarkdown describes the Model DSL as used by Highbay's evaluator.
	//
	//go:embed MODEL_DIAGRAM_WRITING.md
	modelDiagramMarkdown string
)

// ResourceMarkdown returns the Markdown the `highbay://golden-path` MCP resource
// and the `GET /golden-path` route serve.
func ResourceMarkdown() string {
	return playbookMarkdown
}

// ModelDiagramMarkdown returns the Highbay-specific model-writing guide served
// to the Architect and Skeptic.
func ModelDiagramMarkdown() string {
	return modelDiagramMarkdown
}
