// This file selects the Goa package a generator imports from a module snapshot.
package repoclass

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

// StandardDesignDir is the conventional entry package for a Goa module.
const StandardDesignDir = "design"

// GoaDesignEntry selects the package to import from one module's captured
// Go files. The snapshot reader excludes nested modules. An established
// design/ package takes precedence, including one that only imports authored
// service packages. A package clause and comments alone leave discovery open.
// Discovery requires one API package, or one service package when there is no
// API package. No source is executed.
func GoaDesignEntry(files map[string]string) (string, error) {
	names := slices.Sorted(maps.Keys(files))
	fset := token.NewFileSet()
	for _, name := range names {
		if path.Dir(name) != StandardDesignDir || !eligibleDesignSource(name) {
			continue
		}
		file, err := parser.ParseFile(fset, name, files[name], parser.SkipObjectResolution)
		if err != nil || len(file.Decls) != 0 {
			// Leave build constraints and compiler diagnostics for the
			// established entry to the generator.
			return StandardDesignDir, nil
		}
	}
	apis := make(map[string]bool)
	services := make(map[string]bool)
	for _, name := range names {
		dir := path.Dir(name)
		if dir == StandardDesignDir || !eligibleDesignSource(name) {
			continue
		}
		source := files[name]
		header, err := parser.ParseFile(fset, name, source, parser.ImportsOnly)
		// Even a partial header can identify a Goa import. The full
		// parse below reports a malformed candidate.
		if header == nil || header.Name.Name == "main" {
			continue
		}
		dot, aliases := dslImportsFor(header, goaV3DSLImport, goaAIDSLImport)
		if !dot && len(aliases) == 0 {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read Goa design declarations in %s: %w", name, err)
		}
		file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
		if err != nil {
			return "", fmt.Errorf("read Goa design declarations in %s: %w", name, err)
		}
		for call := range topLevelVarCalls(file) {
			dsl, ok := goaDSLCallName(call.Fun, dot, aliases)
			if !ok {
				continue
			}
			switch dsl {
			case "API":
				apis[dir] = true
			case "Service":
				services[dir] = true
			}
		}
	}
	candidates := apis
	if len(candidates) == 0 {
		candidates = services
	}
	switch len(candidates) {
	case 0:
		return "", fmt.Errorf("no Goa design package found; provide %s/*.go or a single package declaring the Goa API or service", StandardDesignDir)
	case 1:
		for dir := range candidates {
			return dir, nil
		}
	}
	return "", fmt.Errorf("more than one Goa design package can be the entry: %s", strings.Join(slices.Sorted(maps.Keys(candidates)), ", "))
}

// eligibleDesignSource excludes generated, hidden, and test sources that
// cannot select the authored entry to import.
func eligibleDesignSource(name string) bool {
	if !fs.ValidPath(name) || strings.ContainsRune(name, '\\') || strings.HasPrefix(name, "gen/") ||
		!strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return false
	}
	for segment := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(segment, ".") || strings.HasPrefix(segment, "_") ||
			segment == "testdata" || segment == "vendor" {
			return false
		}
	}
	return true
}
