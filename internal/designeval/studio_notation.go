// This file checks that the evaluated System context and Services views
// include the authored text needed to read the drawing.
package designeval

import (
	"cmp"
	"fmt"
	"strings"

	"goa.design/model/mdl"
)

type (
	// c4ViewKinds records which kinds of view draw a Model element or edge.
	c4ViewKinds uint8

	// c4ElementUse adds the technology requirement for elements owned by
	// the system shown in a Services view.
	c4ElementUse struct {
		views           c4ViewKinds
		needsTechnology bool
	}
)

const (
	// c4ContextView marks items drawn in a System context view.
	c4ContextView c4ViewKinds = 1 << iota
	// c4ServicesView marks items drawn in a Services view.
	c4ServicesView
)

// checkC4Notation reports each incomplete item once from the evaluated view
// membership. Drafts can still be inspected through the existing diagnostics.
func (c *studioCompiler) checkC4Notation(
	views *mdl.Views, nodes []studioNode, byID map[string]studioNode,
) {
	if views == nil || len(views.ContextViews)+len(views.ContainerViews) == 0 {
		return
	}
	elements := make(map[string]c4ElementUse)
	relationships := make(map[string]c4ViewKinds)
	record := func(view *mdl.ViewProps, kind c4ViewKinds, systemID string) {
		for _, ref := range view.ElementViews {
			node := byID[ref.ID]
			use := elements[ref.ID]
			use.views |= kind
			use.needsTechnology = use.needsTechnology ||
				(kind == c4ServicesView && node.systemID == systemID)
			elements[ref.ID] = use
		}
		for _, ref := range view.RelationshipViews {
			relationships[ref.ID] |= kind
		}
	}
	for _, view := range views.ContextViews {
		record(view.ViewProps, c4ContextView, view.SoftwareSystemID)
	}
	for _, view := range views.ContainerViews {
		record(view.ViewProps, c4ServicesView, view.SoftwareSystemID)
	}
	for _, node := range nodes {
		if use, visible := elements[node.id]; visible {
			c.checkC4ElementNotation(node, use)
		}
		for _, edge := range node.relationships {
			if kinds := relationships[edge.ID]; kinds != 0 && strings.TrimSpace(edge.Description) == "" {
				targetName := cmp.Or(byID[edge.DestinationID].name, edge.DestinationID)
				c.diagnostic("incomplete_c4_notation", modelKey(edge.Key, edge.ID), fmt.Sprintf(
					"Relationship %s to %s in %s has no label. Add a short phrase saying what happens in that direction.",
					node.name, targetName, kinds.label(),
				))
			}
		}
	}
}

// checkC4ElementNotation combines missing attributes into one issue for the element.
func (c *studioCompiler) checkC4ElementNotation(node studioNode, use c4ElementUse) {
	missingDescription := strings.TrimSpace(node.description) == ""
	missingTechnology := use.needsTechnology && strings.TrimSpace(node.technology) == ""
	var message string
	switch {
	case missingDescription && missingTechnology:
		message = fmt.Sprintf(
			"%q in %s has no description or technology. Add one sentence saying what it does and name its technology.",
			node.name, use.views.label(),
		)
	case missingDescription:
		message = fmt.Sprintf("%q in %s has no description. Add one sentence saying what it does.",
			node.name, use.views.label())
	case missingTechnology:
		message = fmt.Sprintf("%q in Services has no technology. Name its runtime, store, or stream technology.",
			node.name)
	default:
		return
	}
	c.diagnostic("incomplete_c4_notation", node.key, message)
}

// label names the view kinds in the existing Studio vocabulary.
func (k c4ViewKinds) label() string {
	switch k {
	case c4ContextView:
		return "System context"
	case c4ServicesView:
		return "Services"
	default:
		return "System context and Services"
	}
}
