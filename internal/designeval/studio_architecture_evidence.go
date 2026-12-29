// This file reads authored Architecture views from a saved Studio design.
package designeval

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"goa.design/model/mdl"
)

type (
	// AuthoredArchitecture records what a saved evaluation lets the caller
	// inspect for the requested Goa services.
	AuthoredArchitecture struct {
		// Systems groups the drawings and missing connections by owning system.
		Systems []SystemArchitectureViews `json:"systems"`
		// UnboundServices names requested services without an evaluated container.
		UnboundServices []string `json:"unbound_services"`
	}

	// SystemArchitectureViews records authored coverage for one owning system.
	SystemArchitectureViews struct {
		// SystemKey is the Model key of the system that owns the services.
		SystemKey string `json:"system_key"`
		// Services identifies the relevant services and whether their containers are drawn.
		Services []ArchitectureService `json:"services"`
		// ContextViewKeys lists the authored drawings that show the owning system.
		ContextViewKeys []string `json:"context_view_keys"`
		// ServicesViewKeys lists the authored drawings that show at least one relevant container.
		ServicesViewKeys []string `json:"services_view_keys"`
		// MissingContextConnections are modeled crossings absent from the context drawings.
		MissingContextConnections []ArchitectureConnection `json:"missing_context_connections"`
		// MissingServiceConnections are modeled connections absent from the Services drawings.
		MissingServiceConnections []ArchitectureConnection `json:"missing_service_connections"`
	}

	// ArchitectureService describes the coverage of a bound Goa service.
	ArchitectureService struct {
		// ServiceKey is the name of the Goa service the caller is reviewing.
		ServiceKey string `json:"service_key"`
		// Shown reports whether a Services view draws its bound container.
		Shown bool `json:"shown"`
	}

	// ArchitectureConnection identifies one directed pair at the level of a drawing.
	ArchitectureConnection struct {
		// From and To are the stable Model keys of the source and destination.
		From string `json:"from"`
		To   string `json:"to"`
	}

	// architectureDrawing records an authored context or Landscape view.
	architectureDrawing struct {
		view     *mdl.ViewProps
		systemID string
	}

	// architectureScope assembles one system's evidence before sorting its result.
	architectureScope struct {
		views           SystemArchitectureViews
		missingContext  map[diagramConnection]bool
		missingServices map[diagramConnection]bool
		serviceNodes    map[string]int
	}

	// diagramConnection is a directed pair of evaluated Model IDs.
	diagramConnection struct {
		from, to string
	}

	// architectureNode identifies the endpoint at system and container level.
	architectureNode struct {
		key, system, container, parent string
		// service marks a container backed by a Goa service. external marks a
		// system outside the project. Generation reads plain arrows between a
		// service and an external system or a person.
		service, external bool
	}

	// impliedArrow holds the only facts Model copies from an interaction when a
	// design declares AddImpliedRelationships. A copy has no key, transport or
	// calls of its own.
	impliedArrow struct {
		pair                               diagramConnection
		description, technology, tags, url string
		style                              mdl.InteractionStyleKind
	}

	// architectureModel resolves the exact references a static view can draw.
	architectureModel struct {
		nodes         map[string]architectureNode
		relationships map[string]*mdl.Relationship
	}
)

// AuthoredArchitectureOf reads the evaluated Model and its Goa bindings before
// the snapshot assembler adds its own views. Authored views can cover the
// same system together. A nil result means there was no successful evaluation.
func AuthoredArchitectureOf(eval *SystemEvaluation, serviceKeys []string) (*AuthoredArchitecture, error) {
	design, err := readAuthoredModel(eval)
	if err != nil || design == nil {
		return nil, err
	}
	if design.Model == nil {
		unbound := append([]string{}, serviceKeys...)
		slices.Sort(unbound)
		return &AuthoredArchitecture{Systems: []SystemArchitectureViews{}, UnboundServices: unbound}, nil
	}
	architecture, _ := readAuthoredDrawings(design, eval.Bindings.ServiceContainers, serviceKeys)
	return architecture, nil
}

// RepairsAuthoredDrawings compares the saved Model of an authorized migration's
// starting commit with that migration's saved proposal. It proves the proposal
// supplies missing drawings without changing the modeled interactions. The
// caller separately checks commit authority, source changes and the Build.
// Absent evaluations cannot establish a repair. Malformed saved JSON is an error.
// When an added arrow repeats no starting interaction, unexpected names the
// first one so the caller can tell the Architect what to remove. It is nil for
// a repair and for every other refusal.
func RepairsAuthoredDrawings(
	original, proposed *SystemEvaluation, serviceKeys []string,
) (repairs bool, unexpected *ArchitectureConnection, err error) {
	before, err := readAuthoredModel(original)
	if err != nil || before == nil || before.Model == nil {
		return false, nil, err
	}
	previous, originalModel := readAuthoredDrawings(before, original.Bindings.ServiceContainers, serviceKeys)
	if len(previous.Systems) == 0 || len(previous.UnboundServices) != 0 ||
		(previous.CoversSystemContext() && previous.CoversServices()) {
		return false, nil, nil
	}
	after, err := readAuthoredModel(proposed)
	if err != nil || after == nil || after.Model == nil {
		return false, nil, err
	}
	if !maps.Equal(original.Bindings.ServiceContainers, proposed.Bindings.ServiceContainers) {
		return false, nil, nil
	}
	drawings, proposedModel := readAuthoredDrawings(after, proposed.Bindings.ServiceContainers, serviceKeys)
	drawn := drawings.CoversSystemContext() && drawings.CoversServices() &&
		preservesAuthoredViewRoutes(before.Views, after.Views)
	if edge := originalModel.removeRepeatedArrows(after.Model, previous); edge != nil {
		return false, &ArchitectureConnection{
			From: proposedModel.nodes[edge.SourceID].key, To: proposedModel.nodes[edge.DestinationID].key,
		}, nil
	}
	return drawn && sameArchitecture(before, after), nil, nil
}

// CoversSystemContext reports whether the authored context drawings show
// every scoped system and its modeled crossings.
func (architecture *AuthoredArchitecture) CoversSystemContext() bool {
	return len(architecture.Systems) > 0 && len(architecture.UnboundServices) == 0 &&
		!slices.ContainsFunc(architecture.Systems, func(system SystemArchitectureViews) bool {
			return len(system.ContextViewKeys) == 0 || len(system.MissingContextConnections) != 0
		})
}

// CoversServices reports whether the authored Services drawings show every
// scoped service container and its modeled connections.
func (architecture *AuthoredArchitecture) CoversServices() bool {
	return len(architecture.Systems) > 0 && len(architecture.UnboundServices) == 0 &&
		!slices.ContainsFunc(architecture.Systems, func(system SystemArchitectureViews) bool {
			return len(system.MissingServiceConnections) != 0 || slices.ContainsFunc(system.Services, func(service ArchitectureService) bool {
				return !service.Shown
			})
		})
}

// readAuthoredModel decodes the Model as saved by the evaluator, before Studio
// adds derived drawings. A failed evaluation has no usable Model.
func readAuthoredModel(eval *SystemEvaluation) (*mdl.Design, error) {
	if eval == nil || (eval.Outcome != OutcomeSucceeded && eval.Outcome != OutcomeSucceededWithDiagnostics) {
		return nil, nil
	}
	var design mdl.Design
	if eval.ModelJSON != "" {
		if err := json.Unmarshal([]byte(eval.ModelJSON), &design); err != nil {
			return nil, fmt.Errorf("decode evaluated Model for authored views: %w", err)
		}
	}
	return &design, nil
}

// readAuthoredDrawings classifies coverage from the Model and its evaluated
// Goa bindings before any generated views can enter the result.
func readAuthoredDrawings(
	design *mdl.Design, bindings map[string]string, serviceKeys []string,
) (*AuthoredArchitecture, architectureModel) {
	nodes := indexModel(design.Model)
	model := indexArchitectureModel(design.Model, nodes)
	scopes, services, unbound := architectureScopes(model, nodes, bindings, serviceKeys)
	result := &AuthoredArchitecture{Systems: []SystemArchitectureViews{}, UnboundServices: unbound}
	model.requireConnections(scopes, services)
	if design.Views != nil {
		model.readArchitectureDrawings(design.Views, nodes, scopes)
	}
	for _, scope := range scopes {
		scope.views.MissingContextConnections = model.stableConnections(scope.missingContext)
		scope.views.MissingServiceConnections = model.stableConnections(scope.missingServices)
		slices.SortFunc(scope.views.Services, func(a, b ArchitectureService) int { return cmp.Compare(a.ServiceKey, b.ServiceKey) })
		result.Systems = append(result.Systems, scope.views)
	}
	slices.SortFunc(result.Systems, func(a, b SystemArchitectureViews) int { return cmp.Compare(a.SystemKey, b.SystemKey) })
	return result, model
}

// removeRepeatedArrows removes from proposed the added arrows that repeat a
// starting interaction at a higher level, so the caller can compare the rest
// exactly. An arrow either copies an interaction as Model does for
// AddImpliedRelationships, or is the one summary allowed for a missing context
// connection that no copy supplies. It returns the first other added arrow.
func (model architectureModel) removeRepeatedArrows(
	proposed *mdl.Model, previous *AuthoredArchitecture,
) *mdl.Relationship {
	lists := modelRelationshipLists(proposed)
	copies := model.impliedArrows()
	summaries := model.missingContextPairs(previous)

	// A copy supplies its pair wherever it is declared, so settle which pairs
	// still need a summary before accepting any arrow.
	for _, edges := range lists {
		for _, edge := range *edges {
			if model.addsPlainArrow(edge) && edge.Key == "" && copies[impliedArrowOf(edge)] > 0 {
				delete(summaries, diagramConnection{edge.SourceID, edge.DestinationID})
			}
		}
	}
	var unexpected *mdl.Relationship
	repeats := func(edge *mdl.Relationship) bool {
		if model.addsPlainArrow(edge) {
			arrow := impliedArrowOf(edge)
			if edge.Key == "" && copies[arrow] > 0 {
				copies[arrow]--
				return true
			}
			if summaries[arrow.pair] {
				delete(summaries, arrow.pair)
				return true
			}
		}
		if unexpected == nil && model.relationships[edge.ID] == nil {
			unexpected = edge
		}
		return false
	}
	for _, edges := range lists {
		*edges = slices.DeleteFunc(*edges, repeats)
		if len(*edges) == 0 {
			*edges = nil // Model omits empty relationship lists.
		}
	}
	return unexpected
}

// impliedArrows counts the copies Model can derive from the starting
// interactions. Each interaction supplies one copy per pair of endpoints or
// their parents, never between an element and its own parent. Generation adds
// a client for a service's arrow to an external system, and can choose the
// public entry from an arrow a person or external system has to a service.
// Those copies would change behavior, so they are left out.
func (model architectureModel) impliedArrows() map[impliedArrow]int {
	lineage := func(id string) []string {
		node := model.nodes[id]
		ids := []string{id}
		for _, parent := range [2]string{node.container, node.system} {
			if parent != "" && parent != id {
				ids = append(ids, parent)
			}
		}
		return ids
	}
	copies := make(map[impliedArrow]int)
	for _, edge := range model.relationships {
		for _, source := range lineage(edge.SourceID) {
			for _, destination := range lineage(edge.DestinationID) {
				from, to := model.nodes[source], model.nodes[destination]
				if source == edge.SourceID && destination == edge.DestinationID ||
					slices.Contains(lineage(source), destination) || slices.Contains(lineage(destination), source) ||
					from.service && to.external || to.service && (from.system == "" || from.external) {
					continue
				}
				arrow := impliedArrowOf(edge)
				arrow.pair = diagramConnection{source, destination}
				copies[arrow]++
			}
		}
	}
	return copies
}

// missingContextPairs selects the context connections the starting drawings
// omit and the starting Model states only between more specific elements.
func (model architectureModel) missingContextPairs(previous *AuthoredArchitecture) map[diagramConnection]bool {
	missing := make(map[ArchitectureConnection]bool)
	for _, system := range previous.Systems {
		for _, connection := range system.MissingContextConnections {
			missing[connection] = true
		}
	}
	pairs := make(map[diagramConnection]bool)
	for _, edge := range model.relationships {
		pair := model.contextConnection(edge)
		if missing[ArchitectureConnection{From: model.nodes[pair.from].key, To: model.nodes[pair.to].key}] {
			pairs[pair] = true
		}
	}
	for _, edge := range model.relationships {
		delete(pairs, diagramConnection{edge.SourceID, edge.DestinationID})
	}
	return pairs
}

// addsPlainArrow reports whether the arrow is new and only describes an
// interaction. An arrow that names a transport, calls or Pulse work defines
// behavior and can never be a repeated one.
func (model architectureModel) addsPlainArrow(edge *mdl.Relationship) bool {
	return model.relationships[edge.ID] == nil && edge.LinkedRelationshipID == "" &&
		edge.Transport == "" && len(edge.Properties) == 0 && len(edge.Calls) == 0 &&
		len(edge.Publishes)+len(edge.Subscribes)+len(edge.Dispatches)+len(edge.Processes) == 0
}

// impliedArrowOf reads the facts Model keeps in a copy of the arrow.
func impliedArrowOf(edge *mdl.Relationship) impliedArrow {
	return impliedArrow{
		pair:        diagramConnection{edge.SourceID, edge.DestinationID},
		description: edge.Description, technology: edge.Technology,
		tags: edge.Tags, url: edge.URL, style: edge.InteractionStyle,
	}
}

// modelRelationshipLists returns every relationship slice owned by the modeled
// people, systems, containers, and components so repair normalization and
// comparison visit the same elements.
func modelRelationshipLists(model *mdl.Model) []*[]*mdl.Relationship {
	if model == nil {
		return nil
	}
	var lists []*[]*mdl.Relationship
	for _, person := range model.People {
		lists = append(lists, &person.Relationships)
	}
	for _, system := range model.Systems {
		lists = append(lists, &system.Relationships)
		for _, container := range system.Containers {
			lists = append(lists, &container.Relationships)
			for _, component := range container.Components {
				lists = append(lists, &component.Relationships)
			}
		}
	}
	return lists
}

// sameArchitecture compares the two temporary decodings without their
// drawings or derived ImpliedBy provenance. Model v1.17.5 records ImpliedBy on
// edges created by AddImpliedRelationships, whereas supported older Model
// versions omit it; clearing only ImpliedBy lets a drawing-only repair
// evaluated under a newer Model match an older baseline while keeping every
// authored element, relationship, ID, key, transport, call, property, and
// deployment fact exact.
func sameArchitecture(before, after *mdl.Design) bool {
	before.Views, after.Views = nil, nil
	before.LayoutSpacingOverrides, after.LayoutSpacingOverrides = nil, nil
	for _, model := range []*mdl.Model{before.Model, after.Model} {
		for _, edges := range modelRelationshipLists(model) {
			for _, edge := range *edges {
				edge.ImpliedBy = nil
			}
		}
	}
	return reflect.DeepEqual(before, after)
}

// authoredContextDrawings preserves native context order and adds authored
// Landscape drawings that display a system with a service container.
func authoredContextDrawings(views *mdl.Views, nodes []studioNode) []architectureDrawing {
	drawings := make([]architectureDrawing, 0, len(views.ContextViews)+len(views.LandscapeViews))
	for _, view := range views.ContextViews {
		drawings = append(drawings, architectureDrawing{view.ViewProps, view.SoftwareSystemID})
	}
	for _, view := range serviceLandscapeViews(views.LandscapeViews, nodes) {
		drawings = append(drawings, architectureDrawing{view: view.ViewProps})
	}
	return drawings
}

// indexArchitectureModel adds the component endpoints that can establish a
// crossing while retaining the container and system each component belongs to.
func indexArchitectureModel(model *mdl.Model, nodes []studioNode) architectureModel {
	index := architectureModel{
		nodes: make(map[string]architectureNode, len(nodes)), relationships: map[string]*mdl.Relationship{},
	}
	for _, node := range nodes {
		index.nodes[node.id] = architectureNode{key: node.key, system: node.systemID, parent: node.systemID}
		for _, edge := range node.relationships {
			index.relationships[edge.ID] = edge
		}
	}
	for _, system := range model.Systems {
		index.nodes[system.ID] = architectureNode{
			key: modelKey(system.Key, system.ID), system: system.ID, external: system.Location == mdl.LocationExternal,
		}
		for _, container := range system.Containers {
			index.nodes[container.ID] = architectureNode{
				key: modelKey(container.Key, container.ID), system: system.ID, container: container.ID, parent: system.ID,
				service: container.ServiceName != "",
			}
			for _, component := range container.Components {
				index.nodes[component.ID] = architectureNode{
					key: modelKey(component.Key, component.ID), system: system.ID, container: container.ID, parent: container.ID,
				}
				for _, edge := range component.Relationships {
					index.relationships[edge.ID] = edge
				}
			}
		}
	}
	return index
}

// architectureScopes groups the requested services by the evaluated owning
// system. Its second index selects connections of exactly those services.
func architectureScopes(
	model architectureModel, nodes []studioNode, bindings map[string]string, serviceKeys []string,
) (map[string]*architectureScope, map[string]*architectureScope, []string) {
	bound := make(map[string]studioNode)
	for _, node := range nodes {
		if node.service != "" && bindings[node.service] == node.key {
			bound[node.service] = node
		}
	}
	systems := make(map[string]*architectureScope)
	services := make(map[string]*architectureScope)
	unbound := []string{}
	for _, service := range serviceKeys {
		node, found := bound[service]
		if !found {
			unbound = append(unbound, service)
			continue
		}
		scope := systems[node.systemID]
		if scope == nil {
			scope = &architectureScope{
				views: SystemArchitectureViews{
					SystemKey: model.nodes[node.systemID].key, ContextViewKeys: []string{}, ServicesViewKeys: []string{},
				},
				missingContext: map[diagramConnection]bool{}, missingServices: map[diagramConnection]bool{},
				serviceNodes: map[string]int{},
			}
			systems[node.systemID] = scope
		}
		scope.serviceNodes[node.id] = len(scope.views.Services)
		scope.views.Services = append(scope.views.Services, ArchitectureService{ServiceKey: service})
		services[node.id] = scope
	}
	slices.Sort(unbound)
	return systems, services, unbound
}

// requireConnections projects modeled relationships to the level of each
// drawing. This states what the drawing needs to show. It never supplies an
// arrow to the view. Relationships inside one endpoint are below its level.
func (model architectureModel) requireConnections(systems, services map[string]*architectureScope) {
	for _, edge := range model.relationships {
		from, fromKnown := model.nodes[edge.SourceID]
		to, toKnown := model.nodes[edge.DestinationID]
		if !fromKnown || !toKnown {
			continue
		}
		context := model.contextConnection(edge)
		if context.from != context.to {
			for _, id := range [2]string{context.from, context.to} {
				if scope := systems[id]; scope != nil {
					scope.missingContext[context] = true
				}
			}
		}
		for _, id := range [2]string{cmp.Or(from.container, edge.SourceID), cmp.Or(to.container, edge.DestinationID)} {
			if scope := services[id]; scope != nil {
				owner := model.nodes[id].system
				service := model.servicesConnection(owner, diagramConnection{edge.SourceID, edge.DestinationID})
				if service.from != service.to && service.from != owner && service.to != owner {
					scope.missingServices[service] = true
				}
			}
		}
	}
}

// contextConnection names an interaction at the level shown in context drawings.
func (model architectureModel) contextConnection(edge *mdl.Relationship) diagramConnection {
	from, to := model.nodes[edge.SourceID], model.nodes[edge.DestinationID]
	return diagramConnection{cmp.Or(from.system, edge.SourceID), cmp.Or(to.system, edge.DestinationID)}
}

// servicesConnection keeps container identities inside the drawing's system
// and names outside participants by their systems. A drawn arrow to an
// outside container establishes the same crossing as one to its system.
func (model architectureModel) servicesConnection(system string, pair diagramConnection) diagramConnection {
	endpoint := func(id string) string {
		node := model.nodes[id]
		if node.system != "" && node.system != system {
			return node.system
		}
		return cmp.Or(node.container, id)
	}
	return diagramConnection{endpoint(pair.from), endpoint(pair.to)}
}

// readArchitectureDrawings credits each scope with the nodes and directed
// arrows drawn by its authored views. Partial views contribute to their scope.
func (model architectureModel) readArchitectureDrawings(
	views *mdl.Views, nodes []studioNode, systems map[string]*architectureScope,
) {
	for _, drawing := range authoredContextDrawings(views, nodes) {
		shown := model.drawnNodes(drawing.view)
		connections := model.drawnConnections(drawing.view, shown)
		for id := range shown {
			scope := systems[id]
			if scope == nil || (drawing.systemID != "" && drawing.systemID != id) {
				continue
			}
			scope.views.ContextViewKeys = append(scope.views.ContextViewKeys, drawing.view.Key)
			for _, pair := range connections {
				delete(scope.missingContext, pair)
			}
		}
	}
	for _, drawing := range views.ContainerViews {
		scope := systems[drawing.SoftwareSystemID]
		if scope == nil {
			continue
		}
		shown := model.drawnNodes(drawing.ViewProps)
		// The spatial viewer draws a listed parent as a group when a child
		// is listed. A boundary group is not the endpoint of a drawn arrow.
		for _, ref := range drawing.ElementViews {
			delete(shown, model.nodes[ref.ID].parent)
		}
		showsService := false
		for id, service := range scope.serviceNodes {
			if shown[id] {
				scope.views.Services[service].Shown = true
				showsService = true
			}
		}
		if showsService {
			scope.views.ServicesViewKeys = append(scope.views.ServicesViewKeys, drawing.Key)
			for _, pair := range model.drawnConnections(drawing.ViewProps, shown) {
				delete(scope.missingServices, model.servicesConnection(drawing.SoftwareSystemID, pair))
			}
		}
	}
}

// drawnNodes resolves the elements listed by the authored drawing.
func (model architectureModel) drawnNodes(drawing *mdl.ViewProps) map[string]bool {
	shown := make(map[string]bool, len(drawing.ElementViews))
	for _, ref := range drawing.ElementViews {
		if _, found := model.nodes[ref.ID]; found {
			shown[ref.ID] = true
		}
	}
	return shown
}

// drawnConnections selects only explicit view references whose endpoints
// are both drawn in that very view, in the direction the Model declares.
func (model architectureModel) drawnConnections(drawing *mdl.ViewProps, shown map[string]bool) []diagramConnection {
	var connections []diagramConnection
	for _, ref := range drawing.RelationshipViews {
		edge := model.relationships[ref.ID]
		if edge != nil && shown[edge.SourceID] && shown[edge.DestinationID] {
			connections = append(connections, diagramConnection{edge.SourceID, edge.DestinationID})
		}
	}
	return connections
}

// stableConnections names each missing direction by its Model keys. The
// ordered result can identify an offer independently of layout and view names.
func (model architectureModel) stableConnections(missing map[diagramConnection]bool) []ArchitectureConnection {
	connections := make([]ArchitectureConnection, 0, len(missing))
	for pair := range missing {
		connections = append(connections, ArchitectureConnection{
			From: model.nodes[pair.from].key, To: model.nodes[pair.to].key,
		})
	}
	slices.SortFunc(connections, func(a, b ArchitectureConnection) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	return connections
}
