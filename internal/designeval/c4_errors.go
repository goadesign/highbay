// This file converts declared Goa errors to types owned by the calling service.
package designeval

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"goa.design/goa/v3/codegen"
	genservice "goa.design/goa/v3/codegen/service"
	"goa.design/goa/v3/expr"
)

type (
	// c4RPCError binds one authored error to a caller-owned declaration.
	c4RPCError struct {
		// name is the Go name selected alongside the other local types.
		name *codegen.TypeDeclaration
		// shape is the original service error payload.
		shape *expr.AttributeExpr
		// raw marks Goa's common error result, whose fields are known.
		raw bool
	}

	// c4ErrorOrder makes collisions with local payload names deterministic.
	c4ErrorOrder string
)

// ComparePackageName sorts error declarations by owning scope and error name.
func (o c4ErrorOrder) ComparePackageName(other codegen.PackageNameOrder) int {
	return strings.Compare(string(o), string(other.(c4ErrorOrder)))
}

// planErrors reserves each local failure type independently of the transport.
func (r *c4RPC) planErrors(method *expr.MethodExpr) error {
	for scope, group := range map[string][]*expr.ErrorExpr{
		"api": r.root.Errors, "service": r.service.Errors, "method:" + method.Name: method.Errors,
	} {
		for _, declared := range group {
			if _, exists := r.errors[declared]; exists {
				continue
			}
			raw := expr.IsErrorResult(declared.AttributeExpr.Type)
			if !raw {
				if err := r.types.plan(declared.AttributeExpr); err != nil {
					return err
				}
				if err := r.imports.AddRecursiveTypeReferences(declared.AttributeExpr); err != nil {
					return err
				}
			}
			name, err := r.types.pkg.DeclareGeneratedType(declared.Name+"Error", c4ErrorOrder(scope+"/"+declared.Name))
			if err != nil {
				return err
			}
			r.errors[declared] = c4RPCError{name: name, shape: declared.AttributeExpr, raw: raw}
		}
	}
	return nil
}

// renderErrorMapping uses the linked method's exposed errors in precedence
// order. The fallback wraps unexpected transport and context errors.
func (r *c4RPC) renderErrorMapping(
	out *strings.Builder, method *expr.MethodExpr, md *genservice.MethodData,
	local, remote *codegen.AttributeContext,
) error {
	fmt.Fprintf(out, "\nfunc map%sError(err error) error {\n", md.VarName)
	for i, remoteError := range md.Errors {
		declared := method.Error(remoteError.ErrName)
		if declared == nil {
			declared = r.root.Error(remoteError.ErrName)
		}
		localError, found := r.errors[declared]
		if !found {
			return fmt.Errorf("Goa did not expose the declaration for error %q", remoteError.ErrName)
		}
		cause := fmt.Sprintf("cause%d", i)
		if localError.raw {
			fmt.Fprintf(out, "var %s *goa.ServiceError\n", cause)
			fmt.Fprintf(out, "if errors.As(err, &%s) && %s.Name == %q {\n", cause, cause, declared.Name)
			fmt.Fprintf(out, "return &%s{Message:%s.Message, ID:%s.ID, Temporary:%s.Temporary, Timeout:%s.Timeout, Fault:%s.Fault}\n}\n",
				localError.name.Name(), cause, cause, cause, cause, cause)
		} else {
			fmt.Fprintf(out, "var %s %s\n", cause, remote.Scope.Ref(localError.shape, ""))
			fmt.Fprintf(out, "if errors.As(err, &%s) && %s.GoaErrorName() == %q {\n", cause, cause, declared.Name)
			if err := r.transform(out, "error"+md.VarName+codegen.Goify(declared.Name, true), localError.shape,
				r.types.graph.Copy(localError.shape), cause, "value", remote, local); err != nil {
				return err
			}
			fmt.Fprintf(out, "return &%s{Message:%s.Error(), Value:value}\n}\n", localError.name.Name(), cause)
		}
	}
	fmt.Fprintf(out, "return fmt.Errorf(%q, err)\n}\n", r.service.Name+"."+method.Name+": %w")
	return nil
}

// renderErrors defines the data business code can inspect with errors.As.
func (r *c4RPC) renderErrors(out *strings.Builder) {
	errorTypes := slices.SortedFunc(maps.Values(r.errors), func(a, b c4RPCError) int {
		return strings.Compare(a.name.Name(), b.name.Name())
	})
	for _, declared := range errorTypes {
		name := declared.name.Name()
		fmt.Fprintf(out, "\n// %s is a declared failure from %s.\ntype %s struct {\nMessage string\n", name, r.service.Name, name)
		if declared.raw {
			fmt.Fprintln(out, "ID string\nTemporary bool\nTimeout bool\nFault bool")
		} else {
			fmt.Fprintf(out, "Value %s\n", r.localRef(declared.shape))
		}
		fmt.Fprintf(out, "}\n\n// Error returns the remote failure's message.\nfunc (e *%s) Error() string { return e.Message }\n", name)
	}
}
