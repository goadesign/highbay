// This file formats plain-English summaries of evaluated Goa method, user-type,
// and Goa-AI tool JSON Schemas (including local $ref/$defs, maps, arrays,
// oneOf/anyOf unions, formats, scalar constraints, and security scopes) without
// rehydrating untyped map[string]any documents.
package controlplane

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// jsonSchemaNode recursively decodes evaluated Goa and Goa-AI JSON Schema
	// nodes (including $ref, definitions/$defs, properties, arrays, maps,
	// oneOf/anyOf unions, formats, and scalar constraints) without rehydrating
	// untyped map[string]any structures.
	jsonSchemaNode struct {
		// SchemaURI is the JSON Schema dialect URI when present at the root.
		SchemaURI string `json:"$schema"`
		// Ref is a local JSON Pointer reference ("#/definitions/..." or "#/$defs/...").
		Ref string `json:"$ref"`
		// Definitions holds Goa draft-04/07 named type schemas.
		Definitions map[string]jsonSchemaNode `json:"definitions"`
		// Defs holds Goa-AI draft 2020-12 named type schemas.
		Defs map[string]jsonSchemaNode `json:"$defs"`
		// Title is the schema title when present.
		Title string `json:"title"`
		// Description is the schema description when present.
		Description string `json:"description"`
		// Type is the JSON Schema primitive or container type ("object", "array", "string", etc.).
		Type string `json:"type"`
		// Format is the string/number format constraint (for example "uuid" or "date-time").
		Format string `json:"format"`
		// Properties maps object field names to nested JSON Schema nodes.
		Properties map[string]jsonSchemaNode `json:"properties"`
		// Required lists required object field names.
		Required []string `json:"required"`
		// Items describes array element schemas when Type is "array".
		Items *jsonSchemaNode `json:"items"`
		// AdditionalProperties holds either a boolean or a value-type schema for MapOf objects.
		AdditionalProperties json.RawMessage `json:"additionalProperties"`
		// OneOf lists union variant schemas.
		OneOf []jsonSchemaNode `json:"oneOf"`
		// AnyOf lists alternative variant schemas.
		AnyOf []jsonSchemaNode `json:"anyOf"`
		// MinLength is the minimum string length constraint when present.
		MinLength *int `json:"minLength"`
		// MaxLength is the maximum string length constraint when present.
		MaxLength *int `json:"maxLength"`
		// Minimum is the minimum numeric bound when present.
		Minimum *float64 `json:"minimum"`
		// Maximum is the maximum numeric bound when present.
		Maximum *float64 `json:"maximum"`
		// Pattern is the regular expression constraint when non-empty.
		Pattern string `json:"pattern"`
		// Enum lists allowed literal JSON values when constrained.
		Enum []json.RawMessage `json:"enum"`
	}

	// methodSecurityView decodes one Goa method security requirement in methodDecl JSON.
	methodSecurityView struct {
		// Schemes lists security scheme names required together.
		Schemes []string `json:"schemes"`
		// Scopes lists required authorization scopes.
		Scopes []string `json:"scopes"`
	}

	// methodErrorView decodes one Goa method error declaration in methodDecl JSON.
	methodErrorView struct {
		// Name is the Goa error name.
		Name string `json:"name"`
		// Schema is the error payload schema wrapper.
		Schema json.RawMessage `json:"schema"`
		// Temporary is true when Goa Temporary() is declared.
		Temporary bool `json:"temporary"`
		// Timeout is true when Goa Timeout() is declared.
		Timeout bool `json:"timeout"`
		// Fault is true when Goa Fault() is declared.
		Fault bool `json:"fault"`
	}

	// methodDeclarationView decodes compiler-emitted Service:<svc>/Method:<m> JSON.
	methodDeclarationView struct {
		// Description is the method description when declared.
		Description string `json:"description"`
		// Payload is the request schema wrapper.
		Payload json.RawMessage `json:"payload"`
		// StreamingPayload is the client-stream schema wrapper when declared.
		StreamingPayload json.RawMessage `json:"streaming_payload"`
		// Result is the response schema wrapper.
		Result json.RawMessage `json:"result"`
		// StreamingResult is the server-stream schema wrapper when declared.
		StreamingResult json.RawMessage `json:"streaming_result"`
		// Security lists declared authentication schemes and scopes.
		Security []methodSecurityView `json:"security"`
		// Errors lists declared method errors.
		Errors []methodErrorView `json:"errors"`
	}

	// typeDeclarationView decodes compiler-emitted Type:<Name> JSON for Pulse payloads.
	typeDeclarationView struct {
		// Name is the Goa user type name.
		Name string `json:"name"`
		// Description is the user type description when declared.
		Description string `json:"description"`
		// Schema is the evaluated schema wrapper of the type.
		Schema json.RawMessage `json:"schema"`
	}
)

// summarizeMethodDeclaration formats payload/result schemas, auth security
// requirements, and error contracts from compiler-emitted methodDecl JSON.
func summarizeMethodDeclaration(declJSON string) string {
	if strings.TrimSpace(declJSON) == "" {
		return ""
	}
	var decl methodDeclarationView
	if err := json.Unmarshal([]byte(declJSON), &decl); err != nil {
		return ""
	}
	var parts []string
	if len(decl.Security) > 0 {
		secItems := make([]string, 0, len(decl.Security))
		for _, sec := range decl.Security {
			label := strings.Join(sec.Schemes, "+")
			if len(sec.Scopes) > 0 {
				label += " [" + strings.Join(sec.Scopes, ", ") + "]"
			}
			if label != "" {
				secItems = append(secItems, label)
			}
		}
		if len(secItems) > 0 {
			parts = append(parts, "auth: "+strings.Join(secItems, " | "))
		}
	}
	if p := summarizeJSONSchemaRaw(decl.Payload); p != "" && p != "null" {
		parts = append(parts, "payload: "+p)
	}
	if sp := summarizeJSONSchemaRaw(decl.StreamingPayload); sp != "" && sp != "null" {
		parts = append(parts, "stream payload: "+sp)
	}
	if r := summarizeJSONSchemaRaw(decl.Result); r != "" && r != "null" {
		parts = append(parts, "result: "+r)
	}
	if sr := summarizeJSONSchemaRaw(decl.StreamingResult); sr != "" && sr != "null" {
		parts = append(parts, "stream result: "+sr)
	}
	if len(decl.Errors) > 0 {
		errs := make([]string, 0, len(decl.Errors))
		for _, e := range decl.Errors {
			if e.Name == "" {
				continue
			}
			label := e.Name
			var flags []string
			if e.Temporary {
				flags = append(flags, "temporary")
			}
			if e.Timeout {
				flags = append(flags, "timeout")
			}
			if e.Fault {
				flags = append(flags, "fault")
			}
			if es := summarizeJSONSchemaRaw(e.Schema); es != "" && es != "null" {
				flags = append(flags, es)
			}
			if len(flags) > 0 {
				label += " (" + strings.Join(flags, ", ") + ")"
			}
			errs = append(errs, label)
		}
		if len(errs) > 0 {
			parts = append(parts, "errors: "+strings.Join(errs, ", "))
		}
	}
	if strings.TrimSpace(decl.Description) != "" {
		parts = append(parts, strings.TrimSpace(decl.Description))
	}
	return strings.Join(parts, " -> ")
}

// summarizeToolContract formats consumer-bound or provider model inputs,
// lookup-key inputs, injected fields, and execution flags.
func summarizeToolContract(tc *genhighbay.ToolContract) string {
	var parts []string
	argsRaw := tc.ArgsSchema
	injected := tc.InjectedFields
	var lookupRaw string
	if tc.InputBinding != nil {
		if tc.InputBinding.ArgsSchema != "" {
			argsRaw = tc.InputBinding.ArgsSchema
		}
		injected = tc.InputBinding.InjectedFields
		if tc.InputBinding.LookupArgsSchema != nil {
			lookupRaw = *tc.InputBinding.LookupArgsSchema
		}
	}
	if argsRaw != "" {
		if args := summarizeJSONSchemaRaw(json.RawMessage(argsRaw)); args != "" && args != "null" {
			parts = append(parts, "inputs: "+args)
		}
	}
	if lookupRaw != "" {
		if lk := summarizeJSONSchemaRaw(json.RawMessage(lookupRaw)); lk != "" && lk != "null" {
			parts = append(parts, "lookup: "+lk)
		}
	}
	if len(injected) > 0 {
		parts = append(parts, "injected: "+strings.Join(injected, ", "))
	}
	if tc.BoundedResult {
		parts = append(parts, "bounded result")
	}
	if tc.RequiresConfirmation {
		parts = append(parts, "requires confirmation")
	}
	if tc.RequiresUI {
		parts = append(parts, "requires UI")
	}
	return strings.Join(parts, " · ")
}

// summarizeToolContractDetail formats return schema, provider/text-only input
// variants, toolset route, and description when primary tool inputs match.
func summarizeToolContractDetail(tc *genhighbay.ToolContract) string {
	var parts []string
	if tc.ReturnSchema != "" {
		if ret := summarizeJSONSchemaRaw(json.RawMessage(tc.ReturnSchema)); ret != "" && ret != "null" {
			parts = append(parts, "returns: "+ret)
		}
	}
	if tc.InputBinding != nil && tc.ArgsSchema != "" {
		if prov := summarizeJSONSchemaRaw(json.RawMessage(tc.ArgsSchema)); prov != "" && prov != "null" {
			parts = append(parts, "provider inputs: "+prov)
		}
	}
	var textOnlyRaw string
	var lookupTextOnlyRaw string
	if tc.InputBinding != nil {
		if tc.InputBinding.TextOnlyArgsSchema != nil {
			textOnlyRaw = *tc.InputBinding.TextOnlyArgsSchema
		}
		if tc.InputBinding.LookupTextOnlyArgsSchema != nil {
			lookupTextOnlyRaw = *tc.InputBinding.LookupTextOnlyArgsSchema
		}
	} else if tc.TextOnlyArgsSchema != nil {
		textOnlyRaw = *tc.TextOnlyArgsSchema
	}
	if textOnlyRaw != "" {
		if to := summarizeJSONSchemaRaw(json.RawMessage(textOnlyRaw)); to != "" && to != "null" {
			parts = append(parts, "text-only: "+to)
		}
	}
	if lookupTextOnlyRaw != "" {
		if lto := summarizeJSONSchemaRaw(json.RawMessage(lookupTextOnlyRaw)); lto != "" && lto != "null" {
			parts = append(parts, "lookup text-only: "+lto)
		}
	}
	if tc.Toolset != "" {
		parts = append(parts, "toolset: "+tc.Toolset)
	}
	switch tc.Work.Kind() {
	case genhighbay.ToolWorkKindAgent:
		work, _ := tc.Work.AsAgent()
		parts = append(parts, "handled by "+work.Name)
	case genhighbay.ToolWorkKindMethod:
		work, _ := tc.Work.AsMethod()
		parts = append(parts, "calls "+work.ServiceKey+"."+work.Method)
	case genhighbay.ToolWorkKindMcp:
		work, _ := tc.Work.AsMcp()
		parts = append(parts, "calls "+work.ServiceKey+" over MCP")
	case genhighbay.ToolWorkKindOutsideDesign:
		work, _ := tc.Work.AsOutsideDesign()
		text := "handled outside this design"
		if work.Provider != nil {
			text = "handled by " + *work.Provider + " outside this design"
		}
		parts = append(parts, text)
	case genhighbay.ToolWorkKindUnspecified:
		parts = append(parts, "design doesn’t say what runs this")
	}
	if strings.TrimSpace(tc.Description) != "" {
		parts = append(parts, strings.TrimSpace(tc.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeTypeDeclarationMap formats sorted topic/job payload schemas when a Type changes.
func summarizeTypeDeclarationMap(decls map[string]string) string {
	if len(decls) == 0 {
		return ""
	}
	keys := make([]string, 0, len(decls))
	for k := range decls {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	items := make([]string, 0, len(keys))
	for _, k := range keys {
		raw := strings.TrimSpace(decls[k])
		if raw == "" {
			continue
		}
		var td typeDeclarationView
		if json.Unmarshal([]byte(raw), &td) == nil && len(td.Schema) > 0 {
			if fields := summarizeJSONSchemaRaw(td.Schema); fields != "" {
				if strings.TrimSpace(td.Description) != "" {
					fields += " — " + strings.TrimSpace(td.Description)
				}
				items = append(items, k+": "+fields)
				continue
			}
		}
		if fallback := summarizeJSONSchemaRaw(json.RawMessage(raw)); fallback != "" {
			items = append(items, k+": "+fallback)
			continue
		}
		items = append(items, k)
	}
	return strings.Join(items, "; ")
}

// summarizeJSONSchemaRaw unwraps schemaDecl {"schema": ...} wrappers when
// present and formats recursive jsonSchemaNode definitions and constraints.
func summarizeJSONSchemaRaw(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	unwrapped := raw
	var wrapper struct {
		Schema json.RawMessage `json:"schema"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && len(bytes.TrimSpace(wrapper.Schema)) > 0 {
		unwrapped = wrapper.Schema
	}
	var node jsonSchemaNode
	if json.Unmarshal(unwrapped, &node) != nil {
		return ""
	}
	return summarizeJSONSchemaNode(node, node.Definitions, node.Defs, 0, false)
}

// summarizeJSONSchemaNode recursively formats objects, maps, arrays, unions,
// local $ref targets, formats, and scalar bounds without untyped map[string]any decoding.
func summarizeJSONSchemaNode(
	s jsonSchemaNode,
	definitions, defs map[string]jsonSchemaNode,
	depth int,
	nested bool,
) string {
	if depth > 4 {
		return cmp.Or(s.Title, s.Type)
	}
	definitions = cmpSchemaMap(s.Definitions, definitions)
	defs = cmpSchemaMap(s.Defs, defs)

	if s.Ref != "" {
		if target, name, ok := lookupLocalSchemaRef(s.Ref, definitions, defs); ok {
			if depth <= 3 {
				if inner := summarizeJSONSchemaNode(target, definitions, defs, depth+1, false); inner != "" {
					if !nested {
						return inner
					}
					return name + "{" + inner + "}"
				}
			}
			return name
		}
	}

	var parts []string
	hasStructure := false

	if len(s.Properties) > 0 {
		hasStructure = true
		req := make(map[string]bool, len(s.Required))
		for _, r := range s.Required {
			req[r] = true
		}
		names := make([]string, 0, len(s.Properties))
		for name := range s.Properties {
			names = append(names, name)
		}
		slices.Sort(names)
		fields := make([]string, 0, len(names))
		for _, name := range names {
			label := name
			if req[name] {
				label += "*"
			}
			if fDesc := summarizeJSONSchemaNode(s.Properties[name], definitions, defs, depth+1, true); fDesc != "" {
				label += " (" + fDesc + ")"
			}
			fields = append(fields, label)
		}
		objText := strings.Join(fields, ", ")
		if nested {
			objText = "{" + objText + "}"
		}
		parts = append(parts, objText)
	}

	if trimmedAP := bytes.TrimSpace(s.AdditionalProperties); len(trimmedAP) > 0 && trimmedAP[0] == '{' {
		var valNode jsonSchemaNode
		if json.Unmarshal(trimmedAP, &valNode) == nil {
			hasStructure = true
			valText := cmp.Or(summarizeJSONSchemaNode(valNode, definitions, defs, depth+1, true), "json")
			parts = append(parts, "map<string, "+valText+">")
		}
	}

	if s.Type == "array" && s.Items != nil {
		hasStructure = true
		elem := cmp.Or(summarizeJSONSchemaNode(*s.Items, definitions, defs, depth+1, true), "item")
		parts = append(parts, "[]"+elem)
	}

	if len(s.OneOf) > 0 {
		hasStructure = true
		parts = append(parts, "oneOf("+joinSchemaBranches(s.OneOf, definitions, defs, depth+1)+")")
	}
	if len(s.AnyOf) > 0 {
		hasStructure = true
		parts = append(parts, "anyOf("+joinSchemaBranches(s.AnyOf, definitions, defs, depth+1)+")")
	}

	var quals []string
	if s.Type != "" && (!hasStructure || (s.Type != "object" && s.Type != "array")) {
		quals = append(quals, s.Type)
	}
	if s.Format != "" {
		quals = append(quals, "format="+s.Format)
	}
	if s.MinLength != nil {
		quals = append(quals, fmt.Sprintf("minLength=%d", *s.MinLength))
	}
	if s.MaxLength != nil {
		quals = append(quals, fmt.Sprintf("maxLength=%d", *s.MaxLength))
	}
	if s.Minimum != nil {
		quals = append(quals, fmt.Sprintf("min=%g", *s.Minimum))
	}
	if s.Maximum != nil {
		quals = append(quals, fmt.Sprintf("max=%g", *s.Maximum))
	}
	if s.Pattern != "" {
		quals = append(quals, "pattern="+s.Pattern)
	}
	if len(s.Enum) > 0 {
		vals := make([]string, 0, len(s.Enum))
		for _, rawVal := range s.Enum {
			var strVal string
			if json.Unmarshal(rawVal, &strVal) == nil {
				vals = append(vals, strVal)
			} else {
				vals = append(vals, strings.TrimSpace(string(rawVal)))
			}
		}
		quals = append(quals, "enum="+strings.Join(vals, "|"))
	}
	if len(quals) > 0 {
		parts = append(parts, strings.Join(quals, ", "))
	}

	if len(parts) > 0 {
		return strings.Join(parts, " · ")
	}
	if s.SchemaURI != "" || strings.TrimSpace(s.Description) != "" || s.Title != "" {
		if desc := strings.TrimSpace(cmp.Or(s.Title, s.Description)); desc != "" {
			return "json (" + desc + ")"
		}
		return "json"
	}
	return ""
}

// joinSchemaBranches formats union variant schemas separated by " | ".
func joinSchemaBranches(
	branches []jsonSchemaNode,
	definitions, defs map[string]jsonSchemaNode,
	depth int,
) string {
	items := make([]string, 0, len(branches))
	for _, br := range branches {
		if b := summarizeJSONSchemaNode(br, definitions, defs, depth, true); b != "" {
			items = append(items, b)
		}
	}
	return strings.Join(items, " | ")
}

// lookupLocalSchemaRef resolves "#/definitions/<Name>" or "#/$defs/<Name>".
func lookupLocalSchemaRef(
	ref string,
	definitions, defs map[string]jsonSchemaNode,
) (jsonSchemaNode, string, bool) {
	if name, ok := strings.CutPrefix(ref, "#/definitions/"); ok && name != "" {
		if target, exists := definitions[name]; exists {
			return target, name, true
		}
		return jsonSchemaNode{}, name, true
	}
	if name, ok := strings.CutPrefix(ref, "#/$defs/"); ok && name != "" {
		if target, exists := defs[name]; exists {
			return target, name, true
		}
		return jsonSchemaNode{}, name, true
	}
	return jsonSchemaNode{}, "", false
}

// cmpSchemaMap returns primary when non-empty, otherwise fallback.
func cmpSchemaMap(primary, fallback map[string]jsonSchemaNode) map[string]jsonSchemaNode {
	if len(primary) > 0 {
		return primary
	}
	return fallback
}
