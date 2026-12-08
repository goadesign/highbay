// This file provides bounded Go AST and manifest analysis helpers used during
// repository classification.
package repoclass

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	goaV3DSLImport          = "goa.design/goa/v3/dsl"
	goaAIDSLImport          = "goa.design/goa-ai/dsl"
	goaV3ModulePath         = "goa.design/goa/v3"
	storyDSLImport          = "github.com/goadesign/highbay/story/dsl"
	modelDSLImport          = "goa.design/model/dsl"
	goaModelPluginDSLImport = "goa.design/plugins/v3/model/dsl"
	goaPluginV3Prefix       = "goa.design/plugins/v3/"
	// generatedHeaderReadBytes bounds header-only reads used to check the Go
	// generated-file marker without loading multi-megabyte generated sources.
	generatedHeaderReadBytes = 1024
)

type (
	// goaServiceCall describes one Goa v3 Service(...) invocation in a design file.
	goaServiceCall struct {
		// name is the unquoted service name literal when passed directly.
		name string
		// constPkgDir and constName identify an in-module string constant
		// referenced as Service(constName, ...) or Service(pkg.ConstName, ...).
		constPkgDir string
		constName   string
		// annotationOnly is true only when the Service(...) call has an inline
		// function body containing exclusively Goa metadata or goa.design/model
		// annotation calls (never endpoints, methods, or uninspected helpers).
		annotationOnly bool
	}

	// goaDSLFileFacts summarizes Goa v3 DSL declarations found in one Go file.
	goaDSLFileFacts struct {
		declAPI      bool
		declService  bool
		customProtoc bool
		services     []goaServiceCall
	}

	// pkgStringConst records a package-level string constant and whether
	// multiple declarations in the package disagree or use non-literal values.
	pkgStringConst struct {
		value    string
		conflict bool
	}
)

var (
	// strongServingImports reliably indicate a Go backend server, RPC handler,
	// MCP server, or durable background worker without relying on port binding.
	strongServingImports = map[string]bool{
		"google.golang.org/grpc":                     true,
		"github.com/gin-gonic/gin":                   true,
		"github.com/labstack/echo/v4":                true,
		"github.com/labstack/echo":                   true,
		"github.com/go-chi/chi/v5":                   true,
		"github.com/go-chi/chi":                      true,
		"github.com/gofiber/fiber/v2":                true,
		"github.com/gofiber/fiber/v3":                true,
		"github.com/gorilla/mux":                     true,
		"connectrpc.com/connect":                     true,
		"github.com/modelcontextprotocol/go-sdk/mcp": true,
		"github.com/mark3labs/mcp-go/server":         true,
		"go.temporal.io/sdk/worker":                  true,
		"goa.design/pulse/pool":                      true,
		"goa.design/pulse/streaming":                 true,
		"github.com/nats-io/nats.go":                 true,
		"github.com/segmentio/kafka-go":              true,
		"github.com/IBM/sarama":                      true,
		"github.com/rabbitmq/amqp091-go":             true,
		"net/rpc":                                    true,
	}

	// httpServingSelectors distinguish real HTTP servers/handlers from outbound
	// HTTP clients (for example a CLI that only calls http.Get or http.NewRequest).
	httpServingSelectors = map[string]bool{
		"ListenAndServe":    true,
		"ListenAndServeTLS": true,
		"Serve":             true,
		"ServeTLS":          true,
		"ServeHTTP":         true,
		"Handle":            true,
		"HandleFunc":        true,
		"NewServeMux":       true,
		"Server":            true,
		"Handler":           true,
		"HandlerFunc":       true,
	}

	// nonGoManifestEcosystem maps well-known non-Go project manifests to an
	// ecosystem name shown when Highbay stops on a non-Go folder.
	nonGoManifestEcosystem = map[string]string{
		"package.json":     "node",
		"pyproject.toml":   "python",
		"requirements.txt": "python",
		"setup.py":         "python",
		"Pipfile":          "python",
		"Cargo.toml":       "rust",
		"pom.xml":          "java",
		"build.gradle":     "java",
		"build.gradle.kts": "java",
		"Gemfile":          "ruby",
		"composer.json":    "php",
		"mix.exs":          "elixir",
		"Package.swift":    "swift",
	}

	// goaServiceAnnotationCalls is the positive allowlist of Goa v3 DSL calls
	// allowed inside an annotation-only root design/ Service(...) block.
	goaServiceAnnotationCalls = map[string]bool{
		"Meta":        true,
		"Description": true,
		"Title":       true,
		"Docs":        true,
		"URL":         true,
	}

	// modelServiceAnnotationCalls is the positive allowlist of Goa model-plugin
	// annotation calls allowed inside an annotation-only root Service(...) block.
	modelServiceAnnotationCalls = map[string]bool{
		"ModelContainer": true,
		"ModelComponent": true,
	}

	// nonGoSourceExts are source extensions that prove a directory is a non-Go
	// code project rather than an empty or docs-only folder.
	nonGoSourceExts = map[string]string{
		".py":    "python",
		".ts":    "typescript",
		".tsx":   "typescript",
		".js":    "javascript",
		".jsx":   "javascript",
		".rs":    "rust",
		".java":  "java",
		".kt":    "kotlin",
		".rb":    "ruby",
		".php":   "php",
		".cs":    "dotnet",
		".swift": "swift",
		".ex":    "elixir",
		".exs":   "elixir",
	}
)

// sortGoEntriesByPriority orders design, diagram, and cmd Go files ahead of
// other packages so bounded scans always inspect contracts and entrypoints first.
func sortGoEntriesByPriority(entries []fileEntry) {
	sort.Slice(entries, func(i, j int) bool {
		pi, pj := goFilePriority(entries[i].RelPath), goFilePriority(entries[j].RelPath)
		if pi != pj {
			return pi < pj
		}
		return entries[i].RelPath < entries[j].RelPath
	})
}

// goFilePriority ranks contract, diagram, and entrypoint files before other Go files.
func goFilePriority(relPath string) int {
	switch {
	case strings.HasPrefix(relPath, "design/"),
		strings.Contains(relPath, "/design/"):
		return 0
	case strings.HasPrefix(relPath, "diagram/"):
		return 1
	case strings.HasPrefix(relPath, "cmd/"),
		strings.Contains(relPath, "/cmd/"):
		return 2
	default:
		return 3
	}
}

// owningNestedModule returns the deepest nested module directory owning relPath,
// or empty string when relPath belongs to the root module.
func owningNestedModule(relPath string, nestedModDirs map[string]fileEntry) string {
	dir := path.Dir(relPath)
	for dir != "." && dir != "" && dir != "/" {
		if _, ok := nestedModDirs[dir]; ok {
			return dir
		}
		dir = path.Dir(dir)
	}
	return ""
}

// serviceDesignKeyForPkg returns (<svc>, true) when pkgDir is services/<svc>/design.
func serviceDesignKeyForPkg(pkgDir string) (string, bool) {
	parts := strings.Split(pkgDir, "/")
	if len(parts) == 3 && parts[0] == "services" && parts[1] != "" && parts[2] == "design" {
		return parts[1], true
	}
	return "", false
}

// inspectGoaDSLFile inspects a Go AST importing Goa v3 or Goa-AI DSL for
// API(...), Service(...), and Meta("protoc:cmd", ...) calls bound to those
// imports (dot-imported or aliased). pkgDir and modulePath let package-level
// Service(...) calls resolve package-local or in-module string constants
// without relying on deprecated ast.Ident.Obj resolution.
func inspectGoaDSLFile(file *ast.File, pkgDir, modulePath string) goaDSLFileFacts {
	goaDot, goaAliases := dslImportsFor(file, goaV3DSLImport, goaAIDSLImport)
	if !goaDot && len(goaAliases) == 0 {
		return goaDSLFileFacts{}
	}
	modelDot, modelAliases := dslImportsFor(file, goaModelPluginDSLImport, modelDSLImport)
	localImports := moduleImportDirs(file, modulePath)
	topLevelCalls := topLevelVarServiceCalls(file)
	var facts goaDSLFileFacts
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, isDSL := goaDSLCallName(call.Fun, goaDot, goaAliases)
		if !isDSL {
			return true
		}
		switch name {
		case "API":
			facts.declAPI = true
		case "Service":
			facts.declService = true
			facts.services = append(facts.services, inspectGoaServiceCall(
				call, pkgDir, localImports, topLevelCalls[call], goaDot, goaAliases, modelDot, modelAliases,
			))
		case "Meta":
			if len(call.Args) >= 1 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if key, err := strconv.Unquote(lit.Value); err == nil && key == "protoc:cmd" {
						facts.customProtoc = true
					}
				}
			}
		}
		return true
	})
	return facts
}

// topLevelVarServiceCalls returns every call expression placed directly as a
// package-level var initializer in file. Go forbids function-local shadowing at
// package scope, so constant references there can be resolved without a type
// checker or deprecated ast.Ident.Obj pointers.
func topLevelVarServiceCalls(file *ast.File) map[*ast.CallExpr]bool {
	var out map[*ast.CallExpr]bool
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, val := range vs.Values {
				if call, ok := val.(*ast.CallExpr); ok {
					if out == nil {
						out = make(map[*ast.CallExpr]bool)
					}
					out[call] = true
				}
			}
		}
	}
	return out
}

// moduleImportDirs maps each imported local package selector in file to its
// module-relative directory when the import belongs to modulePath.
func moduleImportDirs(file *ast.File, modulePath string) map[string]string {
	if modulePath == "" {
		return nil
	}
	prefix := modulePath + "/"
	dirs := make(map[string]string)
	for _, spec := range file.Imports {
		impPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !strings.HasPrefix(impPath, prefix) {
			continue
		}
		relDir := strings.TrimPrefix(impPath, prefix)
		switch {
		case spec.Name == nil:
			dirs[path.Base(impPath)] = relDir
		case spec.Name.Name != "_" && spec.Name.Name != ".":
			dirs[spec.Name.Name] = relDir
		}
	}
	return dirs
}

// extractStringConsts merges every top-level package declaration in file into
// dst, marking any constant name whose declarations conflict or use non-literal
// values so ambiguous package constants stay unresolved.
func extractStringConsts(file *ast.File, dst map[string]pkgStringConst) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if name.Name == "_" {
					continue
				}
				if gen.Tok != token.CONST || i >= len(vs.Values) {
					dst[name.Name] = pkgStringConst{conflict: true}
					continue
				}
				val, ok := stringLiteralValue(vs.Values[i])
				if !ok {
					dst[name.Name] = pkgStringConst{conflict: true}
					continue
				}
				if existing, seen := dst[name.Name]; seen {
					if existing.conflict || existing.value != val {
						dst[name.Name] = pkgStringConst{conflict: true}
					}
					continue
				}
				dst[name.Name] = pkgStringConst{value: val}
			}
		}
	}
}

// stringLiteralValue unquotes a string literal or string("...") conversion.
func stringLiteralValue(expr ast.Expr) (string, bool) {
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "string" {
			expr = call.Args[0]
		}
	}
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	val, err := strconv.Unquote(lit.Value)
	return val, err == nil
}

// resolveReferencedStringConsts parses only the in-module packages referenced by
// constant-named Service(...) calls so root design/ annotations can match exact
// unambiguous declared service names without guessing from directory names. If
// any file in a referenced package cannot be read or parsed, that package stays
// unresolved.
func resolveReferencedStringConsts(
	fset *token.FileSet, entries []fileEntry, readFile func(fileEntry) ([]byte, error),
	callSets ...[]goaServiceCall,
) map[string]map[string]pkgStringConst {
	neededDirs := make(map[string]bool)
	for _, calls := range callSets {
		for _, sc := range calls {
			if sc.name == "" && sc.constName != "" {
				neededDirs[sc.constPkgDir] = true
			}
		}
	}
	if len(neededDirs) == 0 {
		return nil
	}
	constsByDir := make(map[string]map[string]pkgStringConst, len(neededDirs))
	unreadableDir := make(map[string]bool)
	for _, entry := range entries {
		pkgDir := path.Dir(entry.RelPath)
		if pkgDir == "." {
			pkgDir = ""
		}
		if !neededDirs[pkgDir] || unreadableDir[pkgDir] {
			continue
		}
		src, err := readFile(entry)
		var parsed *ast.File
		if err == nil {
			parsed, err = parser.ParseFile(fset, entry.RelPath, src, 0)
		}
		if err != nil {
			unreadableDir[pkgDir] = true
			delete(constsByDir, pkgDir)
			continue
		}
		if constsByDir[pkgDir] == nil {
			constsByDir[pkgDir] = make(map[string]pkgStringConst)
		}
		extractStringConsts(parsed, constsByDir[pkgDir])
	}
	return constsByDir
}

// resolveServiceCallName returns the resolved unambiguous string service name
// for sc, or empty when sc references an unresolved or conflicting expression.
func resolveServiceCallName(sc goaServiceCall, constsByDir map[string]map[string]pkgStringConst) string {
	if sc.name != "" {
		return sc.name
	}
	if sc.constName == "" {
		return ""
	}
	c, ok := constsByDir[sc.constPkgDir][sc.constName]
	if !ok || c.conflict {
		return ""
	}
	return c.value
}

// dslImportsFor collects dot-import status and package aliases for the named
// DSL import paths in file.
func dslImportsFor(file *ast.File, targets ...string) (dotImport bool, aliases map[string]bool) {
	aliases = make(map[string]bool)
	for _, spec := range file.Imports {
		impPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !slices.Contains(targets, impPath) {
			continue
		}
		switch {
		case spec.Name == nil:
			aliases[path.Base(impPath)] = true
		case spec.Name.Name == ".":
			dotImport = true
		case spec.Name.Name != "_":
			aliases[spec.Name.Name] = true
		}
	}
	return dotImport, aliases
}

// goaDSLCallName reports whether expr invokes a function from a Goa DSL import
// and returns the function name.
func goaDSLCallName(expr ast.Expr, dotImport bool, aliases map[string]bool) (string, bool) {
	switch fn := expr.(type) {
	case *ast.Ident:
		return fn.Name, dotImport
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok && aliases[pkg.Name] {
			return fn.Sel.Name, true
		}
	}
	return "", false
}

// inspectGoaServiceCall extracts the service name literal (or, for top-level
// var initializers where local shadowing cannot occur, an in-module string
// constant reference) and reports whether the Service(...) call is strictly an
// annotation-only block (containing only allowlisted Goa metadata or
// goa.design/model calls).
func inspectGoaServiceCall(
	call *ast.CallExpr, pkgDir string, localImports map[string]string, allowConstRef bool,
	goaDot bool, goaAliases map[string]bool, modelDot bool, modelAliases map[string]bool,
) goaServiceCall {
	var sc goaServiceCall
	if len(call.Args) >= 1 {
		arg := call.Args[0]
		if conv, ok := arg.(*ast.CallExpr); ok && len(conv.Args) == 1 {
			if id, ok := conv.Fun.(*ast.Ident); ok && id.Name == "string" {
				arg = conv.Args[0]
			}
		}
		switch expr := arg.(type) {
		case *ast.BasicLit:
			if val, ok := stringLiteralValue(expr); ok {
				sc.name = val
			}
		case *ast.Ident:
			if allowConstRef {
				sc.constPkgDir = pkgDir
				sc.constName = expr.Name
			}
		case *ast.SelectorExpr:
			if allowConstRef {
				if pkg, ok := expr.X.(*ast.Ident); ok {
					if dir, found := localImports[pkg.Name]; found {
						sc.constPkgDir = dir
						sc.constName = expr.Sel.Name
					}
				}
			}
		}
	}
	if len(call.Args) != 2 {
		return sc
	}
	fn, ok := call.Args[1].(*ast.FuncLit)
	if !ok || fn.Body == nil || len(fn.Body.List) == 0 {
		return sc
	}
	onlyAnnotations := true
	sawCall := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if !onlyAnnotations {
			return false
		}
		inner, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sawCall = true
		if name, isGoa := goaDSLCallName(inner.Fun, goaDot, goaAliases); isGoa && goaServiceAnnotationCalls[name] {
			return true
		}
		if name, isModel := goaDSLCallName(inner.Fun, modelDot, modelAliases); isModel && modelServiceAnnotationCalls[name] {
			return true
		}
		onlyAnnotations = false
		return false
	})
	sc.annotationOnly = sawCall && onlyAnnotations
	return sc
}

// fileHasHTTPServingSignal checks whether a file importing net/http or net
// registers or serves incoming requests rather than only making client calls.
func fileHasHTTPServingSignal(file *ast.File) bool {
	httpAliases := make(map[string]bool)
	netAliases := make(map[string]bool)
	httpDot := false
	netDot := false
	for _, spec := range file.Imports {
		impPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch impPath {
		case "net/http":
			if spec.Name == nil {
				httpAliases["http"] = true
			} else if spec.Name.Name == "." {
				httpDot = true
			} else if spec.Name.Name != "_" {
				httpAliases[spec.Name.Name] = true
			}
		case "net":
			if spec.Name == nil {
				netAliases["net"] = true
			} else if spec.Name.Name == "." {
				netDot = true
			} else if spec.Name.Name != "_" {
				netAliases[spec.Name.Name] = true
			}
		}
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found {
			return false
		}
		switch node := n.(type) {
		case *ast.SelectorExpr:
			if ident, ok := node.X.(*ast.Ident); ok {
				if (httpAliases[ident.Name] && httpServingSelectors[node.Sel.Name]) ||
					(netAliases[ident.Name] && node.Sel.Name == "Listen") {
					found = true
					return false
				}
			}
		case *ast.CallExpr:
			if ident, ok := node.Fun.(*ast.Ident); ok {
				if (httpDot && httpServingSelectors[ident.Name]) ||
					(netDot && ident.Name == "Listen") {
					found = true
					return false
				}
			}
		case *ast.FuncDecl:
			if node.Recv != nil && node.Name != nil && node.Name.Name == "ServeHTTP" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// detectAnyServingSignal checks whether any Go file in a candidate nested module
// contains a concrete server or worker signal.
func detectAnyServingSignal(
	files []fileEntry, readFile func(fileEntry) ([]byte, error), maxFiles int,
) bool {
	fset := token.NewFileSet()
	checked := 0
	for _, entry := range files {
		if checked >= maxFiles {
			return false
		}
		src, err := readFile(entry)
		if err != nil {
			continue
		}
		checked++
		impFile, err := parser.ParseFile(fset, entry.RelPath, src, parser.ImportsOnly)
		if err != nil {
			continue
		}
		importsHTTPOrNet := false
		for _, spec := range impFile.Imports {
			impPath, unqErr := strconv.Unquote(spec.Path.Value)
			if unqErr != nil {
				continue
			}
			if strongServingImports[impPath] || impPath == goaV3DSLImport || impPath == goaAIDSLImport {
				return true
			}
			if impPath == "net/http" || impPath == "net" {
				importsHTTPOrNet = true
			}
		}
		if importsHTTPOrNet {
			fullFile, err := parser.ParseFile(fset, entry.RelPath, src, 0)
			if err == nil && fileHasHTTPServingSignal(fullFile) {
				return true
			}
		}
	}
	return false
}

// isLegacyGoaDSLImport reports whether impPath is a pre-v3 Goa v1 or v2 DSL import.
func isLegacyGoaDSLImport(impPath string) bool {
	return impPath == "github.com/goadesign/goa/design" ||
		impPath == "github.com/goadesign/goa/design/apidsl" ||
		impPath == "goa.design/goa/dsl" ||
		impPath == "goa.design/goa/design" ||
		impPath == "goa.design/goa/http/design" ||
		impPath == "goa.design/goa/http/dsl" ||
		impPath == "goa.design/goa/grpc/design" ||
		impPath == "goa.design/goa/grpc/dsl"
}

// isLocalReplacePath reports whether a go.mod replace target refers to a local
// filesystem path rather than a versioned module path.
func isLocalReplacePath(target string) bool {
	return strings.HasPrefix(target, "./") ||
		strings.HasPrefix(target, "../") ||
		target == "." ||
		target == ".." ||
		filepath.IsAbs(target)
}

// hasGeneratedGoHeader checks the Go convention (`// Code generated ... DO NOT EDIT.`)
// in the leading comment block of a Go source file.
func hasGeneratedGoHeader(src []byte) bool {
	limit := min(len(src), generatedHeaderReadBytes)
	head := src[:limit]
	return bytes.Contains(head, []byte("// Code generated")) && bytes.Contains(head, []byte("DO NOT EDIT"))
}

// topDir returns the first path segment of a slash-separated relative path.
func topDir(relPath string) string {
	first, _, _ := strings.Cut(relPath, "/")
	return first
}

// sortedKeys returns the keys of m in sorted lexicographic order.
func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
