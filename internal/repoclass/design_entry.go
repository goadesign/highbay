// This file selects the Goa package a generator imports from a module snapshot.
package repoclass

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/gomod"
)

// designEntrySource lists and opens files in the same captured module.
type designEntrySource interface {
	ReadDir(string) ([]gomod.Entry, error)
	OpenFile(string) (io.ReadCloser, error)
}

// StandardDesignDir is the conventional entry package for a Goa module.
const StandardDesignDir = "design"

// ErrNoGoaDesignEntry means the source contains no conventional design,
// explicit Goa API, or Goa service package.
var ErrNoGoaDesignEntry = errors.New("no Goa design package found")

// GoaDesignEntry selects the package to import from one module's captured
// Go files. The snapshot reader excludes nested modules. An established
// design/ package takes precedence, including one that only imports authored
// service packages. A package clause and comments alone leave discovery open.
// Discovery requires one API package, or one service package when there is no
// API package. No source is executed.
func GoaDesignEntry(files map[string]string) (string, error) {
	return GoaDesignEntryFromPaths(slices.Sorted(maps.Keys(files)), func(name string) (string, error) {
		return files[name], nil
	})
}

// GoaDesignEntryFromPaths selects from the regular files belonging to one
// captured module. The caller supplies sorted paths and reads their bytes from
// the same source, which lets a Git tree walk and its blob reader be reused.
func GoaDesignEntryFromPaths(names []string, read func(string) (string, error)) (string, error) {
	conventional, err := hasConventionalGoaEntry(names, read)
	if err != nil {
		return "", err
	}
	if conventional {
		return StandardDesignDir, nil
	}
	return discoverGoaDesignEntry(names, read)
}

// GoaDesignEntryFromSource selects the entry from a pinned module without
// loading nested modules, following links, or retaining application source.
func GoaDesignEntryFromSource(ctx context.Context, source designEntrySource) (string, error) {
	read := func(name string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		file, err := source.OpenFile(name)
		if err != nil {
			return "", err
		}
		raw, err := io.ReadAll(file)
		return string(raw), errors.Join(err, file.Close())
	}
	entries, err := source.ReadDir(".")
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name != StandardDesignDir || !entry.Type.IsDir() {
			continue
		}
		children, err := source.ReadDir(StandardDesignDir)
		if err != nil {
			return "", err
		}
		if entriesContainModule(children) {
			break
		}
		var names []string
		for _, child := range children {
			if child.Type.IsRegular() {
				names = append(names, path.Join(StandardDesignDir, child.Name))
			}
		}
		if conventional, err := hasConventionalGoaEntry(names, read); conventional || err != nil {
			return StandardDesignDir, err
		}
		break
	}
	names, err := goaDesignSourcePaths(ctx, source, ".")
	if err != nil {
		return "", err
	}
	slices.Sort(names)
	return discoverGoaDesignEntry(names, read)
}

// goaDesignSourcePaths enumerates Go files in the module's own directories.
func goaDesignSourcePaths(ctx context.Context, source designEntrySource, dir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := source.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if dir != "." && entriesContainModule(entries) {
		return nil, nil
	}
	var names []string
	for _, entry := range entries {
		name := path.Join(dir, entry.Name)
		if entry.Type.IsDir() {
			if name == "gen" || !eligibleDesignPath(name) {
				continue
			}
			children, err := goaDesignSourcePaths(ctx, source, name)
			if err != nil {
				return nil, err
			}
			names = append(names, children...)
		} else if entry.Type.IsRegular() && eligibleDesignSource(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// entriesContainModule checks a directory boundary before reading its source.
func entriesContainModule(entries []gomod.Entry) bool {
	return slices.ContainsFunc(entries, func(entry gomod.Entry) bool {
		return gomod.IsModuleManifest(entry.Name, entry.Type.IsDir())
	})
}

// hasConventionalGoaEntry preserves the established design package before
// searching for candidates elsewhere in the module.
func hasConventionalGoaEntry(names []string, readFile func(string) (string, error)) (bool, error) {
	fset := token.NewFileSet()
	for _, name := range names {
		if path.Dir(name) != StandardDesignDir || !eligibleDesignSource(name) {
			continue
		}
		source, err := readFile(name)
		if err != nil {
			return false, fmt.Errorf("read Goa design source %s: %w", name, err)
		}
		file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
		if err != nil || len(file.Decls) != 0 {
			// Leave build constraints and compiler diagnostics for the
			// established entry to the generator.
			return true, nil
		}
	}
	return false, nil
}

// discoverGoaDesignEntry finds a single entry when design/ has none.
func discoverGoaDesignEntry(names []string, readFile func(string) (string, error)) (string, error) {
	fset := token.NewFileSet()
	apis := make(map[string]bool)
	services := make(map[string]bool)
	for _, name := range names {
		dir := path.Dir(name)
		if dir == StandardDesignDir || !eligibleDesignSource(name) || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		source, err := readFile(name)
		if err != nil {
			return "", fmt.Errorf("read Goa design source %s: %w", name, err)
		}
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
		return "", fmt.Errorf("%w; provide %s/*.go or a single package declaring the Goa API or service", ErrNoGoaDesignEntry, StandardDesignDir)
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
	return eligibleDesignPath(name) && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
}

// eligibleDesignPath keeps discovery in the module's authored directories.
func eligibleDesignPath(name string) bool {
	if !fs.ValidPath(name) || strings.ContainsRune(name, '\\') || strings.HasPrefix(name, "gen/") {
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
