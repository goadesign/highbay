// This file identifies the authored diagrams a saved Model key opens.
package designeval

import (
	"slices"

	"goa.design/model/mdl"
)

// studioViewRoute identifies the kind and subject of a drawing behind its key.
type studioViewRoute struct {
	// kind and subject distinguish a view type and its scoped Model element or base view.
	kind, subject string
	// selection distinguishes environments and filters that use the same subject.
	selection string
	// tags are the retained filter's tag selection.
	tags []string
	// landscape lists the systems and people covered by an unscoped drawing.
	landscape []*mdl.ElementView
}

// authoredViewRoutes reserves all keys from the same Model passed to the
// viewer, including authored view types Studio does not list in its picker.
func authoredViewRoutes(views *mdl.Views) map[string]studioViewRoute {
	routes := make(map[string]studioViewRoute)
	for _, view := range views.ContextViews {
		routes[view.Key] = studioViewRoute{kind: "context", subject: view.SoftwareSystemID}
	}
	for _, view := range views.ContainerViews {
		routes[view.Key] = studioViewRoute{kind: "services", subject: view.SoftwareSystemID}
	}
	for _, view := range views.LandscapeViews {
		routes[view.Key] = studioViewRoute{kind: "landscape", landscape: view.ElementViews}
	}
	for _, view := range views.ComponentViews {
		routes[view.Key] = studioViewRoute{kind: "component", subject: view.ContainerID}
	}
	for _, view := range views.DynamicViews {
		routes[view.Key] = studioViewRoute{kind: "dynamic", subject: view.ElementID}
	}
	for _, view := range views.DeploymentViews {
		routes[view.Key] = studioViewRoute{kind: "deployment", subject: view.SoftwareSystemID, selection: view.Environment}
	}
	for _, view := range views.FilteredViews {
		routes[view.Key] = studioViewRoute{kind: "filtered", subject: view.BaseKey, selection: view.Mode, tags: view.Tags}
	}
	return routes
}

// preservesAuthoredViewRoutes keeps every existing link on its original
// diagram and preserves the first authored Context and Services views when
// present. Adding a first Context gives the System document its initial default.
// Titles, captions, layout and contents can still be edited in the view's scope.
func preservesAuthoredViewRoutes(before, after *mdl.Views) bool {
	if before == nil {
		return true
	}
	if after == nil {
		return false
	}
	next := authoredViewRoutes(after)
	for key, route := range authoredViewRoutes(before) {
		current, found := next[key]
		if !found || route.kind != current.kind || route.subject != current.subject ||
			route.selection != current.selection || !slices.Equal(route.tags, current.tags) {
			return false
		}
		for _, element := range route.landscape {
			if !slices.ContainsFunc(current.landscape, func(candidate *mdl.ElementView) bool { return element.ID == candidate.ID }) {
				return false
			}
		}
	}
	if len(before.ContainerViews) > 0 &&
		(len(after.ContainerViews) == 0 || before.ContainerViews[0].Key != after.ContainerViews[0].Key) {
		return false
	}
	return len(before.ContextViews) == 0 ||
		(len(after.ContextViews) > 0 && before.ContextViews[0].Key == after.ContextViews[0].Key)
}
