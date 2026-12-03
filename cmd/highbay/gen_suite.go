// This file recognizes adjacent Studio evaluators for standalone generation.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// generateStudioSuite holds the adjacent parent root while compiling the evaluator.
func generateStudioSuite(
	ctx context.Context, ev *designeval.Evaluator, suiteDir string, suite *os.Root,
	files map[string]string, parentModule string,
) (_ map[string][]byte, retErr error) {
	_, parent, err := designeval.OpenModuleRoot(filepath.Join(suiteDir, ".."))
	if err != nil {
		return nil, fmt.Errorf("open the Studio system module: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, parent.Close()) }()
	return ev.GenerateSystemSuite(ctx, parent, suite, files, parentModule)
}
