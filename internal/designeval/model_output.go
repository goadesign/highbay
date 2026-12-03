// This file supplies the same Model serialization to Studio evaluation and
// source generation. The standalone programs compile it only for a Model design.
package designeval

// modelOutputSource uses Model's own published JSON representation after the
// harness has run the DSL. Importing Model by itself leaves an empty root.
const modelOutputSource = `package main

import (
	"encoding/json"

	modelexpr "goa.design/model/expr"
	"goa.design/model/mdl"
)

func marshalStudioModel() (json.RawMessage, error) {
	design := evaluatedStudioModel()
	if design == nil {
		return nil, nil
	}
	return json.Marshal(design)
}

func evaluatedStudioModel() *mdl.Design {
	design := modelexpr.Root
	model := design.Model
	if design.Name == "" && len(model.Systems) == 0 && len(model.People) == 0 && len(model.DeploymentNodes) == 0 {
		return nil
	}
	return mdl.ModelizeDesign(design)
}
`
