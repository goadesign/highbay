package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
)

// compileSchemaPatterns checks schema regexes with the parser used by JavaScript clients.
const compileSchemaPatterns = `
import { readFileSync } from "node:fs";

function check(pattern, path) {
  try {
    new RegExp(pattern, "u");
  } catch (error) {
    console.error(path + ": " + error.message);
    process.exitCode = 1;
  }
}

function visit(value, path) {
  if (value === null || typeof value !== "object") return;
  if (typeof value.pattern === "string") check(value.pattern, path + ".pattern");
  for (const pattern of Object.keys(value.patternProperties ?? {})) {
    check(pattern, path + ".patternProperties[" + JSON.stringify(pattern) + "]");
  }
  for (const [key, child] of Object.entries(value)) visit(child, path + "." + key);
}

for (const [name, schema] of Object.entries(JSON.parse(readFileSync(0, "utf8")))) {
  visit(schema, name);
}
`

// TestGeneratedSchemaPatternsCompileInNode checks the generated HTTP documents
// and MCP tool catalog that clients read, including tool output schemas.
func TestGeneratedSchemaPatternsCompileInNode(t *testing.T) {
	documents := make(map[string]json.RawMessage)
	for _, dir := range []string{"gen/http", "internal/targetprompt/gen/http"} {
		for _, name := range []string{"openapi.json", "openapi3.json", "openapi3.2.json"} {
			path := filepath.Join(dir, name)
			data, err := os.ReadFile(filepath.Join("..", "..", "..", path))
			if err != nil {
				t.Fatal(err)
			}
			documents[path] = data
		}
	}

	// The generated list is static. It needs no application endpoints to serve schemas.
	adapter := genmcphighbay.NewMCPAdapter(nil, nil)
	catalog, err := adapter.ToolsList(t.Context(), &genmcphighbay.ToolsListPayload{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog.Tools {
		documents["MCP "+tool.Name+" inputSchema"] = tool.InputSchema
		if len(tool.OutputSchema) > 0 {
			documents["MCP "+tool.Name+" outputSchema"] = tool.OutputSchema
		}
	}

	input, err := json.Marshal(documents)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", compileSchemaPatterns)
	cmd.Stdin = bytes.NewReader(input)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("check generated schema patterns: %v\n%s", err, output)
	}
}
