// This file assembles Model views for one evaluated Studio snapshot.
package designeval

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/model/mdl"
)

type (
	// studioDiagramIndex resolves authored keys to the Model IDs used in views.
	studioDiagramIndex struct {
		nodes    map[string]studioNode
		edges    map[string]*mdl.Relationship
		usedKeys map[string]bool
	}

	// studioDiagramMembership is the exact set of nodes and edges in a scope.
	studioDiagramMembership struct {
		nodes    map[string]bool
		edges    map[string]bool
		systemID string
	}
)

// PopulateStudioDiagramViews adds navigable views to the returned snapshot.
// The saved Model and layout remain authored, and each flow branch has its own path.
func PopulateStudioDiagramViews(snapshot *genhighbay.StudioSnapshotResult) error {
	proposalFlows := proposalDiagramFlows(snapshot)
	snapshot.ProposalFlowKeys = make([]string, 0, len(proposalFlows))
	for _, flow := range snapshot.Flows {
		if proposalFlows[flow.Key] {
			snapshot.ProposalFlowKeys = append(snapshot.ProposalFlowKeys, flow.Key)
		}
	}
	snapshot.SystemContextViews = []*genhighbay.StudioModelViewItem{}
	snapshot.ServicesViews = []*genhighbay.StudioModelViewItem{}
	if snapshot.ModelJSON == "" {
		return nil
	}
	var design mdl.Design
	if err := json.Unmarshal([]byte(snapshot.ModelJSON), &design); err != nil {
		return fmt.Errorf("decode evaluated Model for diagrams: %w", err)
	}
	if design.Views == nil || design.Model == nil {
		return nil
	}
	views := design.Views
	authoredDynamicViews := len(views.DynamicViews)
	for _, view := range views.ContextViews {
		snapshot.SystemContextViews = append(snapshot.SystemContextViews, &genhighbay.StudioModelViewItem{
			ViewKey: view.Key, Title: optionalStudioText(view.Title),
		})
	}
	for _, view := range views.ContainerViews {
		snapshot.ServicesViews = append(snapshot.ServicesViews, &genhighbay.StudioModelViewItem{
			ViewKey: view.Key, Title: optionalStudioText(view.Title),
		})
	}
	index := indexStudioDiagrams(&design)
	// A saved layout can outlive its authored view. Reserve that key as well.
	if snapshot.LayoutJSON != "" {
		var layout map[string]json.RawMessage
		if err := json.Unmarshal([]byte(snapshot.LayoutJSON), &layout); err != nil {
			return fmt.Errorf("read diagram layout keys: %w", err)
		}
		for key := range layout {
			index.usedKeys[key] = true
		}
	}
	paths := make(map[string]map[string][]*genhighbay.TraceTickItem)
	for _, tick := range snapshot.TraceTicks {
		// Examples supply values. Use the trace without an example for path timing.
		if tick.ExampleKey != nil {
			continue
		}
		if paths[tick.FlowKey] == nil {
			paths[tick.FlowKey] = map[string][]*genhighbay.TraceTickItem{}
		}
		label := studioValue(tick.BranchLabel)
		paths[tick.FlowKey][label] = append(paths[tick.FlowKey][label], tick)
	}

	var systemID string
	if len(views.ContainerViews) > 0 {
		systemID = views.ContainerViews[0].SoftwareSystemID
	}
	proposal := proposalDiagramMembership(snapshot, index, systemID)
	renderedFlows := slices.Clone(snapshot.Flows)
	for i, original := range snapshot.Flows {
		if len(paths[original.Key]) == 0 {
			continue
		}
		flow := *original
		flow.Branches = make([]*genhighbay.StudioFlowBranchItem, 0, len(original.Branches))
		flow.DiagramViewKey = index.addFlowView(views, &flow, "", paths[flow.Key][""], proposal, proposalFlows[flow.Key])
		for _, originalBranch := range original.Branches {
			branch := *originalBranch
			branch.DiagramViewKey = index.addFlowView(
				views, &flow, branch.Label, paths[flow.Key][branch.Label], proposal, proposalFlows[flow.Key],
			)
			flow.Branches = append(flow.Branches, &branch)
		}
		flow.Examples = slices.Clone(original.Examples)
		for i, originalExample := range original.Examples {
			example := *originalExample
			example.BranchLabel, example.DiagramViewKey = exampleDiagramPath(&flow, example.StepValues)
			flow.Examples[i] = &example
		}
		renderedFlows[i] = &flow
	}
	snapshot.Flows = renderedFlows

	proposal.expand(index.edges)
	if len(proposal.nodes) > 0 {
		key := index.newKey("proposal", "")
		scope := &mdl.ViewProps{Title: "Proposal scope", Key: key, ElementViews: proposal.elements()}
		for _, id := range slices.Sorted(maps.Keys(proposal.edges)) {
			scope.RelationshipViews = append(scope.RelationshipViews, &mdl.RelationshipView{ID: id})
		}
		if systemID == "" {
			views.LandscapeViews = append(views.LandscapeViews, &mdl.LandscapeView{ViewProps: scope})
		} else {
			views.ContainerViews = append(views.ContainerViews, &mdl.ContainerView{
				ViewProps: scope, SoftwareSystemID: systemID,
			})
		}
		snapshot.ProposalViewKey = &key
	}
	if snapshot.ProposalViewKey == nil && len(views.DynamicViews) == authoredDynamicViews {
		return nil
	}
	encoded, err := json.Marshal(design)
	if err != nil {
		return fmt.Errorf("encode Studio Model views: %w", err)
	}
	snapshot.ModelJSON = string(encoded)
	return nil
}

// exampleDiagramPath selects the trace named by an example's step values.
// Examples that refer to multiple alternate paths have no single diagram.
func exampleDiagramPath(flow *genhighbay.StudioFlowItem, values map[string]string) (*string, *string) {
	var chosen *genhighbay.StudioFlowBranchItem
	for _, branch := range flow.Branches {
		if !slices.ContainsFunc(branch.StepKeys, func(key string) bool {
			_, present := values[key]
			return present
		}) {
			continue
		}
		if chosen != nil {
			return nil, nil
		}
		chosen = branch
	}
	if chosen != nil {
		return &chosen.Label, chosen.DiagramViewKey
	}
	return nil, flow.DiagramViewKey
}

// indexStudioDiagrams binds view membership and reserves names already used by the author.
func indexStudioDiagrams(design *mdl.Design) studioDiagramIndex {
	nodes := indexModel(design.Model)
	views := design.Views
	index := studioDiagramIndex{
		nodes: make(map[string]studioNode, len(nodes)), edges: map[string]*mdl.Relationship{},
		usedKeys: map[string]bool{},
	}
	for _, node := range nodes {
		index.nodes[node.key] = node
		for _, edge := range node.relationships {
			index.edges[modelKey(edge.Key, edge.ID)] = edge
		}
	}
	for _, view := range views.ContextViews {
		index.usedKeys[view.Key] = true
	}
	for _, view := range views.ContainerViews {
		index.usedKeys[view.Key] = true
	}
	for _, view := range views.LandscapeViews {
		index.usedKeys[view.Key] = true
	}
	for _, view := range views.ComponentViews {
		index.usedKeys[view.Key] = true
	}
	for _, view := range views.DynamicViews {
		index.usedKeys[view.Key] = true
	}
	for _, view := range views.DeploymentViews {
		index.usedKeys[view.Key] = true
	}
	for _, view := range views.FilteredViews {
		index.usedKeys[view.Key] = true
	}
	return index
}

// newKey uses a path identity to reserve a stable view key within this one model.
func (index studioDiagramIndex) newKey(scope, path string) string {
	digest := sha256.Sum256([]byte(scope + "\x00" + path))
	base := fmt.Sprintf("highbay-%s-%x", scope, digest[:8])
	key := base
	for i := 1; index.usedKeys[key]; i++ {
		key = base + "-" + strconv.Itoa(i)
	}
	index.usedKeys[key] = true
	return key
}

// addFlowView uses the trace's causal order and emits local notes for steps without an edge.
func (index studioDiagramIndex) addFlowView(
	views *mdl.Views, flow *genhighbay.StudioFlowItem, branch string,
	ticks []*genhighbay.TraceTickItem, proposal studioDiagramMembership, include bool,
) *string {
	membership := studioDiagramMembership{nodes: map[string]bool{}}
	var notes []*mdl.DynamicViewNote
	var edges []*mdl.RelationshipView
	steps := make(map[string]*genhighbay.StudioFlowStepItem, len(flow.Steps))
	for _, step := range flow.Steps {
		steps[step.Key] = step
	}
	for _, tick := range ticks {
		order := strconv.Itoa(tick.TickIndex + 1)
		for _, cue := range tick.Steps {
			node := index.nodes[studioValue(cue.ContainerKey)]
			step := steps[cue.StepKey]
			if node.id == "" && step != nil {
				node = index.nodes[studioValue(step.ActorKey)]
			}
			membership.addNode(node.id)
			if include {
				proposal.addNode(node.id)
			}
			before := len(edges)
			for _, key := range cue.C4EdgeKeys {
				if edge := index.edges[key]; edge != nil {
					membership.addEdge(edge)
					if include {
						proposal.addEdge(edge)
					}
					edges = append(edges, &mdl.RelationshipView{ID: edge.ID, Order: order})
				}
			}
			if len(edges) == before && node.id != "" && step != nil && strings.TrimSpace(step.Summary) != "" {
				notes = append(notes, &mdl.DynamicViewNote{ElementID: node.id, Order: order, Text: step.Summary})
			}
		}
	}
	if len(edges) == 0 && len(notes) == 0 {
		return nil
	}
	key := index.newKey("flow", flow.Key+"\x00"+branch)
	title := flow.Title
	if branch != "" {
		title += " · " + branch
	}
	views.DynamicViews = append(views.DynamicViews, &mdl.DynamicView{
		ViewProps: &mdl.ViewProps{Key: key, Title: title, ElementViews: membership.elements(), RelationshipViews: edges},
		Notes:     notes,
	})
	return &key
}

// proposalDiagramFlows selects affected paths by the revision's existing Studio comparison.
func proposalDiagramFlows(snapshot *genhighbay.StudioSnapshotResult) map[string]bool {
	result := map[string]bool{}
	if snapshot.SubjectKind == "repository_head" {
		return result
	}
	if snapshot.ComparedWith == "none" {
		for _, flow := range snapshot.Flows {
			result[flow.Key] = true
		}
		return result
	}
	for _, change := range snapshot.Changes {
		switch change.Kind {
		case "flow":
			result[change.Key] = true
		case "step", "branch", "decision", "example":
			result[studioValue(change.ParentKey)] = true
		}
	}
	return result
}

// proposalDiagramMembership adds current C4 elements and edges affected directly by a change.
func proposalDiagramMembership(
	snapshot *genhighbay.StudioSnapshotResult, index studioDiagramIndex, systemID string,
) studioDiagramMembership {
	scope := studioDiagramMembership{nodes: map[string]bool{}, edges: map[string]bool{}, systemID: systemID}
	areas := make(map[string]string, len(snapshot.Areas))
	for _, area := range snapshot.Areas {
		areas[area.Key] = studioValue(area.ContainerKey)
	}
	services := make(map[string]string, len(snapshot.ServiceContracts))
	for _, service := range snapshot.ServiceContracts {
		services[service.ServiceKey] = studioValue(service.ContainerKey)
	}
	for _, item := range snapshot.Changes {
		var key string
		switch item.Kind {
		case "person", "software_system", "container", "stream", "pool":
			key = item.Key
		case "relationship":
			if edge := index.edges[item.Key]; edge != nil {
				scope.addEdge(edge)
			}
		case "area":
			key = areas[item.Key]
		case "service":
			key = services[item.Key]
		case "method", "agent", "tool", "client":
			key = services[studioValue(item.ParentKey)]
		case "component":
			key = studioValue(item.ParentKey)
		}
		scope.addNode(index.nodes[key].id)
	}
	return scope
}

// addNode records resolved elements that this scope can draw as participants.
func (scope studioDiagramMembership) addNode(id string) {
	if id != "" && id != scope.systemID {
		scope.nodes[id] = true
	}
}

// addEdge includes the endpoints of a relationship visible in this scope.
func (scope studioDiagramMembership) addEdge(edge *mdl.Relationship) {
	if edge.SourceID != scope.systemID && edge.DestinationID != scope.systemID {
		scope.addNode(edge.SourceID)
		scope.addNode(edge.DestinationID)
	}
}

// expand adds the direct neighbors of the changed elements and the edges
// between included elements. A container view draws its system as a boundary.
func (scope studioDiagramMembership) expand(edges map[string]*mdl.Relationship) {
	var neighbors []string
	for _, edge := range edges {
		if edge.SourceID == scope.systemID || edge.DestinationID == scope.systemID {
			continue
		}
		if scope.nodes[edge.SourceID] || scope.nodes[edge.DestinationID] {
			neighbors = append(neighbors, edge.SourceID, edge.DestinationID)
		}
	}
	for _, id := range neighbors {
		scope.addNode(id)
	}
	for _, edge := range edges {
		if scope.nodes[edge.SourceID] && scope.nodes[edge.DestinationID] {
			scope.edges[edge.ID] = true
		}
	}
}

// elements returns the stable Model IDs that the view draws as participants.
func (scope studioDiagramMembership) elements() []*mdl.ElementView {
	nodes := make([]*mdl.ElementView, 0, len(scope.nodes))
	for _, id := range slices.Sorted(maps.Keys(scope.nodes)) {
		nodes = append(nodes, &mdl.ElementView{ID: id})
	}
	return nodes
}
