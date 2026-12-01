package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/designeval"
)

// localSuiteParent recognizes the one directory replacement the Studio
// compiler allows. The compiler validates the complete manifests before
// building either module, including any other replacement.
func localSuiteParent(raw string) string {
	mod, err := modfile.Parse("go.mod", []byte(raw), nil)
	if err != nil || mod.Module == nil {
		return ""
	}
	parent, child := strings.CutSuffix(mod.Module.Mod.Path, "/"+designeval.TestModuleDir)
	if !child {
		return ""
	}
	for _, r := range mod.Replace {
		if r.Old.Path == parent && r.Old.Version == "" && r.New.Path == ".." && r.New.Version == "" {
			return parent
		}
	}
	return ""
}

// generateStudioSuite reads the current parent system and uses its finished
// flows and dependency identities to generate the child evaluator. The caller
// holds the suite root for both reading and publication. A failed evaluation
// or generation leaves both modules untouched.
func generateStudioSuite(
	ctx context.Context, ev *designeval.Evaluator, suiteDir string, suite *os.Root,
	files map[string]string, parentModule string,
) (_ map[string][]byte, retErr error) {
	service, ok := designeval.TestModuleService(parentModule + "/" + designeval.TestModuleDir)
	if !ok {
		return nil, fmt.Errorf("the Studio system module %q must end in a valid service name", parentModule)
	}
	_, parent, err := designeval.OpenModuleRoot(filepath.Join(suiteDir, ".."))
	if err != nil {
		return nil, fmt.Errorf("open the Studio system module: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, parent.Close()) }()
	authored, manifests, err := designeval.ReadSystemDesignFromRoot(parent)
	if err != nil {
		return nil, fmt.Errorf("read the Studio system design: %w", err)
	}
	actual, _ := moduleRequirements(manifests["go.mod"])
	if actual != parentModule {
		return nil, fmt.Errorf("the module at .. is %q, but eval/go.mod names %q", actual, parentModule)
	}
	system, err := ev.EvaluateSystem(ctx, authored, manifests)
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
		if designeval.IsContractClosurePath(name) {
			closure[name] = content
		}
	}
	table, _, err := designeval.StoryTests(suite.FS(), system.Stories)
	if err != nil {
		return nil, fmt.Errorf("render the evaluator's Story tests: %w", err)
	}
	files[designeval.StoryTestsPath] = string(table)
	generated, err := ev.GenerateSuite(ctx, designeval.ContractFilesClosure{
		Files: closure, Manifests: manifests, DesignDeps: system.DesignDeps,
	}, files)
	if err != nil {
		return nil, fmt.Errorf("generate the Studio evaluator: %w", err)
	}
	command := designeval.SuiteCommandPackage(service)
	if _, ok := generated[path.Join(strings.TrimPrefix(command, "./"), "main.go")]; !ok {
		return nil, fmt.Errorf("the Studio system design did not generate the evaluator command %s", command)
	}
	generated[designeval.StoryTestsPath] = table
	return generated, nil
}
