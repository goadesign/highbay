// This file compiles a Studio evaluator against its adjacent authored system.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"strings"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/repoclass"
)

// GenerateSystemSuite uses the adjacent system's authored design and
// finished Story flows to compile its evaluator. The caller holds both roots
// while compilation runs and publishes the returned eval-relative paths,
// including the generated Story table. The evaluator directory must be the
// immediate, non-symlink eval child of parent. The supplied files and both
// modules remain untouched.
func (e *Evaluator) GenerateSystemSuite(
	ctx context.Context, parent, suite *os.Root, files map[string]string, parentModule string,
) (map[string][]byte, error) {
	adjacent, err := parent.Lstat(gomod.TestModuleDir)
	if err != nil {
		return nil, fmt.Errorf("read the adjacent eval directory: %w", err)
	}
	held, err := suite.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("read the evaluator directory: %w", err)
	}
	if !adjacent.IsDir() || !os.SameFile(adjacent, held) {
		return nil, fmt.Errorf("the evaluator must be the adjacent eval directory of the Studio system")
	}
	authored, manifests, err := ReadSystemDesignFromRoot(parent)
	if err != nil {
		return nil, fmt.Errorf("read the Studio system design: %w", err)
	}
	mod, err := parseSnapshotModule(manifests, nil)
	if err != nil {
		return nil, fmt.Errorf("read the Studio system module: %w", err)
	}
	if actual := mod.Module.Mod.Path; actual != parentModule {
		return nil, fmt.Errorf("the module at .. is %q, but eval/go.mod names %q", actual, parentModule)
	}
	source := SourceFromRoot(parent)
	entryDir, err := repoclass.GoaDesignEntryFromSource(ctx, source)
	if errors.Is(err, repoclass.ErrNoGoaDesignEntry) {
		entryDir = repoclass.StandardDesignDir
	} else if err != nil {
		return nil, fmt.Errorf("select the Studio system Goa package: %w", err)
	}
	if entryDir != repoclass.StandardDesignDir {
		entry, err := ReadDesignFilesFromRoot(parent.Name(), parent, entryDir)
		if err != nil {
			return nil, fmt.Errorf("read the Studio system Goa package: %w", err)
		}
		maps.Copy(authored, entry)
	}
	system, err := e.EvaluateSystem(ctx, SystemSnapshot{
		Authored: authored, Manifests: manifests, Source: source, EntryDir: entryDir,
	})
	if err != nil {
		return nil, fmt.Errorf("evaluate the Studio system design: %w", err)
	}
	if len(system.Diagnostics) > 0 {
		first := system.Diagnostics[0]
		return nil, fmt.Errorf("the Studio system design has a diagnostic (%s): %s", first.Code, first.Message)
	}
	closure := make(map[string]string)
	// Suite generation loads the authored DSL. The generated evaluator
	// imports published Go contracts only when it is compiled later.
	for name, content := range authored {
		if IsContractClosurePath(name, entryDir) {
			closure[name] = content
		}
	}
	table, _, err := StoryTests(suite.FS(), system.Stories)
	if err != nil {
		return nil, fmt.Errorf("render the evaluator's Story tests: %w", err)
	}
	suiteFiles := make(map[string]string, len(files)+1)
	maps.Copy(suiteFiles, files)
	suiteFiles[StoryTestsPath] = string(table)
	generated, err := e.GenerateSuite(ctx, ContractFilesClosure{
		Files: closure, Manifests: manifests, DesignDeps: system.DesignDeps, Source: source, EntryDir: entryDir,
	}, suiteFiles)
	if err != nil {
		return nil, fmt.Errorf("generate the Studio evaluator: %w", err)
	}
	command := SuiteCommandPackage(parentModule)
	if _, ok := generated[path.Join(strings.TrimPrefix(command, "./"), "main.go")]; !ok {
		return nil, fmt.Errorf("the Studio system design did not generate the evaluator command %s", command)
	}
	generated[StoryTestsPath] = table
	return generated, nil
}
