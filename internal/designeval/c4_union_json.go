// This file writes the JSON mapping for caller-owned OneOf values exchanged
// as MCP arguments or as Pulse data.
package designeval

import (
	"cmp"
	"fmt"
	"strings"

	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/expr"
)

// renderUnionJSON chooses the Goa design's tagged, flattened, or untagged
// layout before emitting the marshaler and unmarshaler.
func (t *c4Types) renderUnionJSON(
	out *strings.Builder, declared *codegen.UnionDeclaration, attribute *expr.AttributeExpr,
) error {
	union := expr.AsUnion(attribute.Type)
	name := declared.Name()
	typeKey := cmp.Or(union.TypeKey, "type")
	valueKey := cmp.Or(union.ValueKey, "value")

	fmt.Fprintf(out, "\n// MarshalJSON encodes a selected %s.\nfunc (v %s) MarshalJSON() ([]byte, error) {\n", name, name)
	fmt.Fprintln(out, "var value json.RawMessage\nvar err error\nswitch v.kind {\ncase \"\": return []byte(\"null\"), nil")
	for _, branch := range union.Values {
		d, err := t.pkg.UnionBranch(attribute, branch.Name)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "case %s: value, err = json.Marshal(v.value%s)\n", d.KindConst(), codegen.Goify(branch.Name, true))
	}
	fmt.Fprintf(out, "default: return nil, fmt.Errorf(%q, v.kind)\n}\n", "unknown "+name+" case %q")
	fmt.Fprintln(out, "if err != nil { return nil, err }")
	switch {
	case union.Untagged:
		fmt.Fprintln(out, "return value, nil")
	case union.Flatten:
		fmt.Fprintln(out, "var object map[string]json.RawMessage\nif err := json.Unmarshal(value, &object); err != nil { return nil, err }")
		fmt.Fprintln(out, "if object == nil { return nil, errors.New(\"selected OneOf case must contain an object\") }")
		fmt.Fprintln(out, "kind, err := json.Marshal(v.kind)\nif err != nil { return nil, err }")
		fmt.Fprintf(out, "object[%q] = kind\nreturn json.Marshal(object)\n", typeKey)
	default:
		fmt.Fprintf(out, "kind, err := json.Marshal(v.kind)\nif err != nil { return nil, err }\nreturn json.Marshal(map[string]json.RawMessage{%q:kind, %q:value})\n", typeKey, valueKey)
	}
	fmt.Fprintln(out, "}")

	fmt.Fprintf(out, "\n// UnmarshalJSON decodes one %s value.\nfunc (v *%s) UnmarshalJSON(data []byte) error {\n", name, name)
	fmt.Fprintf(out, "data = bytes.TrimSpace(data)\nif bytes.Equal(data, []byte(\"null\")) { *v = %s{}; return nil }\n", name)
	switch {
	case union.Untagged:
		fmt.Fprintln(out, "if len(data) == 0 { return io.ErrUnexpectedEOF }")
		fmt.Fprintln(out, "kind := data[0]\nif kind == '-' || kind >= '0' && kind <= '9' { kind = '0' }\nif kind == 'f' { kind = 't' }")
		fmt.Fprintln(out, "switch kind {")
	default:
		fmt.Fprintln(out, "var object map[string]json.RawMessage\nif err := json.Unmarshal(data, &object); err != nil { return err }")
		fmt.Fprintf(out, "var kind string\nif err := json.Unmarshal(object[%q], &kind); err != nil { return err }\n", typeKey)
		if union.Flatten {
			fmt.Fprintf(out, "delete(object,%q)\nbody, err := json.Marshal(object)\nif err != nil { return err }\ndata = body\n", typeKey)
		} else {
			fmt.Fprintf(out, "data = object[%q]\n", valueKey)
		}
		fmt.Fprintln(out, "switch kind {")
	}
	for _, branch := range union.Values {
		if union.Untagged {
			fmt.Fprintf(out, "case %q:\n", rune(expr.JSONKind(branch.Attribute.Type)))
		} else {
			fmt.Fprintf(out, "case %q:\n", branch.Name)
		}
		fmt.Fprintf(out, "var value %s\n", t.pkg.Scope().GoTypeRef(branch.Attribute))
		fmt.Fprintln(out, "if err := json.Unmarshal(data, &value); err != nil { return err }")
		fmt.Fprintf(out, "v.Set%s(value)\nreturn nil\n", codegen.Goify(branch.Name, true))
	}
	fmt.Fprintf(out, "}\nreturn fmt.Errorf(%q, kind)\n}\n", "unknown "+name+" case %v")
	return nil
}
