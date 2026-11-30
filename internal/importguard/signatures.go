// This file checks the public types of an isolated client. Its private
// implementation can import generated packages to translate a request.
package importguard

import (
	"fmt"
	"go/types"
	"strings"

	"golang.org/x/tools/go/packages"
)

// signatureCheck follows types from one exported declaration, avoiding loops
// through recursive structs, embedded interfaces, and method receivers.
type signatureCheck struct {
	// generated is the full import path prefix guarded at the client boundary.
	generated string
	// seen contains the types already visited for the current declaration.
	seen map[types.Type]bool
}

// checkClientSignatures reports exported client declarations that expose a
// generated type through an alias, nested field, parameter, result, or method.
func checkClientSignatures(pkg *packages.Package, rel, generated string) []Finding {
	var findings []Finding
	scope := pkg.Types.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		check := signatureCheck{generated: generated, seen: make(map[types.Type]bool)}
		if leaked := check.generatedType(obj.Type()); leaked != "" {
			findings = append(findings, Finding{
				Package: rel, Symbol: name,
				Message: fmt.Sprintf("exposes generated type %s. Define the client-facing type in this package", leaked),
			})
		}
	}
	return findings
}

// generatedType returns the first generated declaration reachable through t.
func (check *signatureCheck) generatedType(t types.Type) string {
	if t == nil || check.seen[t] {
		return ""
	}
	check.seen[t] = true
	first := func(values ...types.Type) string {
		for _, v := range values {
			if leaked := check.generatedType(v); leaked != "" {
				return leaked
			}
		}
		return ""
	}
	switch v := t.(type) {
	case *types.Alias:
		if leaked := check.generatedObject(v.Obj()); leaked != "" {
			return leaked
		}
		if leaked := check.typeArguments(v.TypeArgs()); leaked != "" {
			return leaked
		}
		if leaked := check.typeParameters(v.TypeParams()); leaked != "" {
			return leaked
		}
		return check.generatedType(v.Rhs())
	case *types.Named:
		if leaked := check.generatedObject(v.Obj()); leaked != "" {
			return leaked
		}
		if leaked := check.typeArguments(v.TypeArgs()); leaked != "" {
			return leaked
		}
		if leaked := check.typeParameters(v.TypeParams()); leaked != "" {
			return leaked
		}
		if leaked := check.generatedType(v.Underlying()); leaked != "" {
			return leaked
		}
		for i := range v.NumMethods() {
			method := v.Method(i)
			if method.Exported() {
				if leaked := check.generatedType(method.Type()); leaked != "" {
					return leaked
				}
			}
		}
	case *types.Signature:
		if leaked := check.typeParameters(v.TypeParams()); leaked != "" {
			return leaked
		}
		return first(v.Params(), v.Results())
	case *types.Tuple:
		for i := range v.Len() {
			if leaked := check.generatedType(v.At(i).Type()); leaked != "" {
				return leaked
			}
		}
	case *types.Struct:
		for i := range v.NumFields() {
			field := v.Field(i)
			if !field.Exported() && !field.Embedded() {
				continue
			}
			if leaked := check.generatedType(field.Type()); leaked != "" {
				return leaked
			}
		}
	case *types.Interface:
		for i := range v.NumExplicitMethods() {
			if leaked := check.generatedType(v.ExplicitMethod(i).Type()); leaked != "" {
				return leaked
			}
		}
		for i := range v.NumEmbeddeds() {
			if leaked := check.generatedType(v.EmbeddedType(i)); leaked != "" {
				return leaked
			}
		}
	case *types.Union:
		for i := range v.Len() {
			if leaked := check.generatedType(v.Term(i).Type()); leaked != "" {
				return leaked
			}
		}
	case *types.TypeParam:
		return check.generatedType(v.Constraint())
	case *types.Pointer:
		return check.generatedType(v.Elem())
	case *types.Array:
		return check.generatedType(v.Elem())
	case *types.Slice:
		return check.generatedType(v.Elem())
	case *types.Chan:
		return check.generatedType(v.Elem())
	case *types.Map:
		return first(v.Key(), v.Elem())
	}
	return ""
}

// generatedObject returns the original import path and name before an alias
// can erase the owner of the declaration.
func (check *signatureCheck) generatedObject(obj types.Object) string {
	if pkg := obj.Pkg(); pkg != nil && (pkg.Path() == check.generated || strings.HasPrefix(pkg.Path(), check.generated+"/")) {
		return pkg.Path() + "." + obj.Name()
	}
	return ""
}

// typeArguments checks actual types inside an instantiated type.
func (check *signatureCheck) typeArguments(args *types.TypeList) string {
	for i := range args.Len() {
		if leaked := check.generatedType(args.At(i)); leaked != "" {
			return leaked
		}
	}
	return ""
}

// typeParameters checks constraints of a declared generic type or function.
func (check *signatureCheck) typeParameters(params *types.TypeParamList) string {
	for i := range params.Len() {
		if leaked := check.generatedType(params.At(i)); leaked != "" {
			return leaked
		}
	}
	return ""
}
