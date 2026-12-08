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
	goaV3DSLImport    = "goa.design/goa/v3/dsl"
	goaAIDSLImport    = "goa.design/goa-ai/dsl"
	goaV3ModulePath   = "goa.design/goa/v3"
	storyDSLImport    = "github.com/goadesign/highbay/story/dsl"
	modelDSLImport    = "goa.design/model/dsl"
	goaPluginV3Prefix = "goa.design/plugins/v3/"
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

// inspectGoaDSLFile inspects a Go AST importing Goa v3 DSL for API(...),
// Service(...), and Meta("protoc:cmd", ...) calls.
func inspectGoaDSLFile(file *ast.File) (declAPI, declService, customProtoc bool) {
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := callFuncName(call.Fun)
		switch name {
		case "API":
			declAPI = true
		case "Service":
			declService = true
		case "Meta":
			if len(call.Args) >= 1 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if key, err := strconv.Unquote(lit.Value); err == nil && key == "protoc:cmd" {
						customProtoc = true
					}
				}
			}
		}
		return true
	})
	return declAPI, declService, customProtoc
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

// callFuncName returns the unqualified identifier name of a call expression's
// function (either `Foo` or `pkg.Foo`).
func callFuncName(expr ast.Expr) string {
	switch fn := expr.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	default:
		return ""
	}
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
	limit := min(len(src), 1024)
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
