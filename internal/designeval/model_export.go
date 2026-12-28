// This file renders an agreed Model through the project's own Structurizr
// serializer without running the Goa source generators.
package designeval

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"

	"github.com/goadesign/highbay/internal/repoclass"
)

// drawingExportProgram reads the same evaluated Model as Studio and uses the
// Structurizr representation the Model plugin writes during full generation.
const drawingExportProgram = `package main

import (
	"encoding/json"
	"fmt"
	"os"

	_ {{DESIGN_IMPORT}}
	"goa.design/goa/v3/eval"
	modelexpr "goa.design/model/expr"
	"goa.design/model/stz"
)

func main() {
	if err := eval.RunDSL(); err != nil {
		fail(err)
	}
	model, _ := evaluatedStudioModel()
	if model == nil {
		fail(fmt.Errorf("the drawing review's design did not evaluate a Model"))
	}
	native, err := json.Marshal(model)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(os.Args[1], native, 0600); err != nil {
		fail(err)
	}
	export, err := json.MarshalIndent(stz.WorkspaceFromDesign(modelexpr.Root), "", "    ")
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(os.Args[2], export, 0600); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
`

// RenderDrawingExport uses the project's pinned Model module to produce the
// Structurizr workspace for the exact agreed Model and design dependencies.
// The staged evaluator reads source but leaves all project outputs untouched.
func (e *Evaluator) RenderDrawingExport(
	ctx context.Context, snapshot SystemSnapshot, agreed *SystemEvaluation,
) ([]byte, error) {
	module, _, err := systemEvaluationInputs(snapshot)
	if err != nil {
		return nil, err
	}
	execution := programExecution{
		designDir:           cmp.Or(snapshot.EntryDir, repoclass.StandardDesignDir),
		requireSystemMatrix: true,
		args: func(stateDir string) []string {
			return []string{filepath.Join(stateDir, "model.json"), filepath.Join(stateDir, "structurizr.json")}
		},
	}
	var export []byte
	err = e.admitted(ctx, func(ctx context.Context, workDir string) error {
		deps, err := runProgram(ctx, module, workDir, e.buildCacheDir, drawingExportFiles, execution, func(out programOutput) error {
			native, err := os.ReadFile(filepath.Join(out.stateDir, "model.json"))
			if err != nil {
				return err
			}
			if string(native) != agreed.ModelJSON {
				return errors.New("the drawing export evaluated a different Model from the agreed proposal")
			}
			export, err = os.ReadFile(filepath.Join(out.stateDir, "structurizr.json"))
			return err
		})
		if err == nil && !maps.Equal(deps, agreed.DesignDeps) {
			return errors.New("the drawing export resolved different design dependencies from the agreed proposal")
		}
		return err
	})
	return export, err
}

// drawingExportFiles links legacy diagram packages in the same way as the
// native Model evaluator. The caller supplies an agreed Model to export.
func drawingExportFiles(loaded designLoad) (map[string]string, error) {
	if !loaded.modules[harnessModelModule] {
		return nil, errors.New("the drawing review's design does not load Model")
	}
	files := map[string]string{"main.go": drawingExportProgram}
	addModelProgram(files, loaded, true)
	return files, nil
}
