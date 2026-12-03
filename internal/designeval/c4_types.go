// This file plans and renders the caller-owned shapes used by C4 clients.
// The copied type graph lets Goa's converter link the two package scopes.
package designeval

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/expr"
)

type (
	// c4Types holds the local declarations assigned before generation freezes.
	c4Types struct {
		// pkg owns the names declared in the caller's client package.
		pkg *codegen.GeneratedPackage
		// graph keeps nested and recursive local declarations shared.
		graph *expr.AttributeGraphCopier
		// types and unions are precisely the shapes reached by selected operations.
		types  map[*codegen.TypeDeclaration]expr.UserType
		unions map[*codegen.UnionDeclaration]*expr.AttributeExpr
		// wireJSON adds serialization where callers exchange values outside Goa.
		wireJSON bool
	}

	// c4TypeScope resolves copied service attributes from the client package.
	c4TypeScope struct {
		*codegen.AttributeScope
		// pkg provides constructor names chosen by the same planning pass.
		pkg *codegen.GeneratedPackage
	}

	// c4TypeOrder assigns unique names when independent source types use the
	// same Go spelling or a name reserved by the wrapper.
	c4TypeOrder int
)

// ComparePackageName preserves the deterministic order of planned types.
func (o c4TypeOrder) ComparePackageName(other codegen.PackageNameOrder) int {
	return cmp.Compare(o, other.(c4TypeOrder))
}

// newC4Types reserves private declaration space in the caller's package.
func newC4Types(pkg *codegen.GeneratedPackage, wireJSON bool) (*c4Types, error) {
	for _, name := range []string{"Client", "New", "client"} {
		kind := codegen.NameType
		if name == "New" {
			kind = codegen.NameFunction
		}
		if err := pkg.DeclareName(codegen.NewExactName(kind, name)); err != nil {
			return nil, err
		}
	}
	return &c4Types{
		pkg: pkg, graph: expr.NewAttributeGraphCopier(), wireJSON: wireJSON,
		types:  make(map[*codegen.TypeDeclaration]expr.UserType),
		unions: make(map[*codegen.UnionDeclaration]*expr.AttributeExpr),
	}, nil
}

// plan claims the local types reached by one request, stream item, response or
// error. Package placement on the remote shape never selects client type placement.
func (t *c4Types) plan(remote *expr.AttributeExpr) error {
	if !c4HasType(remote) {
		return nil
	}
	local := t.graph.Copy(remote)
	var unions []*expr.AttributeExpr
	if err := codegen.Walk(local, func(att *expr.AttributeExpr) error {
		delete(att.Meta, "struct:pkg:path")
		switch typ := att.Type.(type) {
		case expr.UserType:
			if typ == expr.Empty || expr.IsErrorResult(typ) {
				return nil
			}
			delete(typ.Attribute().Meta, "struct:pkg:path")
			if _, err := t.pkg.Type(typ); err == nil {
				return nil
			}
			decl, err := t.pkg.DeclareGeneratedType(typ.Name(), c4TypeOrder(len(t.types)))
			if err != nil {
				return err
			}
			if err := t.pkg.BindGeneratedType(typ, decl); err != nil {
				return err
			}
			t.types[decl] = typ
		case *expr.Union:
			unions = append(unions, att)
		case *expr.Object:
			for _, field := range *typ {
				attribute := field.Attribute
				if attribute.Meta == nil {
					attribute.Meta = make(expr.MetaExpr)
				}
				if len(attribute.Meta["struct:tag:json"]) == 0 && len(attribute.Meta["struct:tag:json:name"]) == 0 {
					name := field.Name
					if !att.IsRequired(name) {
						name += ",omitzero"
					}
					attribute.Meta["struct:tag:json"] = []string{name}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	// Goa keys a union by its branches' generated Go layout. Finish removing
	// service package locations before registering any union declaration.
	for _, attribute := range unions {
		decl, err := t.pkg.DeclareUnion(attribute)
		if err != nil {
			return err
		}
		t.unions[decl] = attribute
	}
	return nil
}

// context formats the local copy with Goa's service pointer and default rules.
func (t *c4Types) context() *codegen.AttributeContext {
	return &codegen.AttributeContext{
		UseDefault: true,
		Scope:      &c4TypeScope{AttributeScope: codegen.NewAttributeScope(t.pkg.Scope()), pkg: t.pkg},
	}
}

// render writes the local types before the wrappers that use them.
func (t *c4Types) render(out *strings.Builder) error {
	scope := t.pkg.Scope()
	decls := slices.SortedFunc(maps.Keys(t.types), func(a, b *codegen.TypeDeclaration) int {
		return strings.Compare(a.Name(), b.Name())
	})
	for _, decl := range decls {
		typ := t.types[decl]
		comment := decl.Name() + " is the client representation of " + typ.Name() + "."
		fmt.Fprintf(out, "%s\ntype %s %s\n\n", codegen.Comment(comment), decl.Name(),
			scope.GoTypeDef(typ.Attribute(), false, true))
	}
	unions := slices.SortedFunc(maps.Keys(t.unions), func(a, b *codegen.UnionDeclaration) int {
		return strings.Compare(a.Name(), b.Name())
	})
	for _, decl := range unions {
		attribute := t.unions[decl]
		if err := t.renderUnion(out, decl, attribute); err != nil {
			return err
		}
		if t.wireJSON {
			if err := t.renderUnionJSON(out, decl, attribute); err != nil {
				return err
			}
		}
	}
	return nil
}

// renderUnion emits a typed sum whose zero value represents an absent field.
// Goa's transforms consume the same Kind, As and Set methods on both sides.
func (t *c4Types) renderUnion(
	out *strings.Builder, d *codegen.UnionDeclaration, att *expr.AttributeExpr,
) error {
	name, kind := d.Name(), d.KindName()
	values := expr.AsUnion(att.Type).Values
	fmt.Fprintf(out, "// %s identifies the selected %s case.\ntype %s string\n", kind, name, kind)
	fmt.Fprintln(out, "const (")
	for _, branch := range values {
		decl, err := t.pkg.UnionBranch(att, branch.Name)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s %s = %q\n", decl.KindConst(), kind, branch.Name)
	}
	fmt.Fprintf(out, ")\n\n// %s holds the selected case.\ntype %s struct {\nkind %s\n", name, name, kind)
	for _, branch := range values {
		fmt.Fprintf(out, "value%s %s\n", codegen.Goify(branch.Name, true), t.pkg.Scope().GoTypeRef(branch.Attribute))
	}
	fmt.Fprintf(out, "}\n\n// Kind returns the selected case.\nfunc (v %s) Kind() %s { return v.kind }\n", name, kind)
	for _, branch := range values {
		decl, err := t.pkg.UnionBranch(att, branch.Name)
		if err != nil {
			return err
		}
		field := codegen.Goify(branch.Name, true)
		ref := t.pkg.Scope().GoTypeRef(branch.Attribute)
		fmt.Fprintf(out, "\n// %s selects the %s case.\n", decl.Constructor(), branch.Name)
		fmt.Fprintf(out, "func %s(value %s) %s { return %s{kind:%s, value%s:value} }\n",
			decl.Constructor(), ref, name, name, decl.KindConst(), field)
		fmt.Fprintf(out, "\n// Set%s replaces the current case.\nfunc (v *%s) Set%s(value %s) { *v = %s(value) }\n",
			field, name, field, ref, decl.Constructor())
		fmt.Fprintf(out, "\n// As%s returns the value and whether this case is active.\n", field)
		fmt.Fprintf(out, "func (v %s) As%s() (%s, bool) { return v.value%s, v.kind == %s }\n",
			name, field, ref, field, decl.KindConst())
	}
	return nil
}

// UnionConstructor allows Goa's type conversion to select the local constructor.
func (s *c4TypeScope) UnionConstructor(att *expr.AttributeExpr, branch string) (string, error) {
	decl, err := s.pkg.UnionBranch(att, branch)
	if err != nil {
		return "", err
	}
	return decl.Constructor(), nil
}

// Enter keeps copied declarations in the caller package at every depth.
func (s *c4TypeScope) Enter(*expr.AttributeExpr) codegen.Attributor { return s }

// c4HasType identifies method sections that have a runtime Go argument or result.
func c4HasType(att *expr.AttributeExpr) bool {
	return att != nil && att.Type != nil && att.Type != expr.Empty
}
