// This file supplies the same Model serialization to Studio evaluation and
// source generation. The standalone programs compile it only for a Model design.
package designeval

import (
	"strconv"
	"strings"
)

// modelOutputSource uses Model's own published JSON representation after the
// harness has run the DSL. Importing Model by itself leaves an empty root.
const modelOutputSource = `package main

import (
	"encoding/json"

	modelexpr "goa.design/model/expr"
	"goa.design/model/mdl"
)

func marshalStudioModel() (json.RawMessage, map[string]string, error) {
	design, diagnostics := evaluatedStudioModel()
	if design == nil {
		return nil, diagnostics, nil
	}
	data, err := json.Marshal(design)
	return data, diagnostics, err
}

func evaluatedStudioModel() (*mdl.Design, map[string]string) {
	design := modelexpr.Root
	model := design.Model
	var document *mdl.Design
	if design.Name != "" || len(model.Systems) > 0 || len(model.People) > 0 || len(model.DeploymentNodes) > 0 {
		document = mdl.ModelizeDesign(design)
	}
	return document, {{LEGACY_BINDINGS}}
}
`

// addModelProgram links the authored diagram packages when the legacy plugin
// names them without a Go import in the root design. Native designs already
// link their diagram through their authored imports.
func addModelProgram(program map[string]string, loaded designLoad, modelOutput bool) {
	bindings := "nil"
	if loaded.modelPlugin {
		var imports, packages strings.Builder
		for _, pkg := range loaded.diagram {
			imports.WriteString("\t_ " + strconv.Quote(pkg) + "\n")
			packages.WriteString(strconv.Quote(pkg) + ", ")
		}
		if modelOutput {
			program["model_plugin.go"] = strings.NewReplacer(
				"{{DIAGRAM_IMPORTS}}", imports.String(),
				"{{DIAGRAM_PACKAGES}}", packages.String(),
			).Replace(modelPluginSource)
			bindings = "bindPluginModel(document)"
		} else if len(loaded.diagram) > 0 {
			program["diagram.go"] = "package main\n\nimport (\n" + imports.String() + ")\n"
		}
	}
	if modelOutput {
		program["model_output.go"] = strings.ReplaceAll(modelOutputSource, "{{LEGACY_BINDINGS}}", bindings)
	}
}
