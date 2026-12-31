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
		usedKeys map[string]studioViewRoute
	}

	// studioDiagramMembership is the exact set of nodes and edges in a scope.
	studioDiagramMembership struct {
		nodes map[string]bool
		edges map[string]bool
	}

	// defaultDiagramRole pairs a Model element tag with Highbay's default light
	// palette and C4 shape when the author did not supply a custom ElementStyle.
	// In the browser UI, Highbay's light/dark CSS tokens theme the six standard
	// C4 role colors while preserving shapes; standalone SVG exports use the
	// Model style colors directly.
	defaultDiagramRole struct {
		tag        string
		shape      mdl.ShapeKind
		background string
		color      string
		stroke     string
	}

	// defaultDiagramRelation pairs a Model relationship tag with Highbay's
	// default light stroke color and line style.
	defaultDiagramRelation struct {
		tag    string
		color  string
		dashed bool
	}
)

// generatedCallGap is the space, in diagram units, on each side of a call's
// label in the views Highbay generates. Half of Model's default still keeps
// labels and arrows apart, and lets both ends of a call fit a small preview.
const generatedCallGap = 40

var (
	// defaultDiagramRoles defines the C4 role colors and shapes applied to
	// untagged or unstyled Studio diagrams and exported SVGs.
	defaultDiagramRoles = []defaultDiagramRole{
		{tag: "Software System", shape: mdl.ShapeRoundedBox, background: "#dfeaff", color: "#172554", stroke: "#2f64c8"},
		{tag: "Container", shape: mdl.ShapeRoundedBox, background: "#eff5ff", color: "#0f172a", stroke: "#4f7bd9"},
		{tag: "External", shape: mdl.ShapeBox, background: "#f1f5f9", color: "#334155", stroke: "#6e7f96"},
		{tag: "Person", shape: mdl.ShapePerson, background: "#e6f4f1", color: "#0f2e2a", stroke: "#3d8b80"},
		{tag: "State store", shape: mdl.ShapeCylinder, background: "#fbf2df", color: "#3b2106", stroke: "#b8791f"},
		{tag: "Event stream", shape: mdl.ShapePipe, background: "#f2ebfc", color: "#27134a", stroke: "#7e5bef"},
	}

	// defaultDiagramRelations defines the synchronous and asynchronous arrow
	// styles applied when a Model design declares no custom RelationshipStyle.
	defaultDiagramRelations = []defaultDiagramRelation{
		{tag: "Relationship", color: "#5b6b82", dashed: false},
		{tag: "Async", color: "#6d52b8", dashed: true},
	}

	// eventStreamTokens identify non-service containers that represent streams,
	// brokers, or queues when the author did not apply an explicit role tag.
	eventStreamTokens = []string{
		"stream", "streams", "queue", "queues", "topic", "topics", "broker",
		"bus", "kafka", "nats", "pulse", "rabbitmq", "pubsub", "sqs", "kinesis",
	}

	// stateStoreTokens identify non-service containers that represent databases,
	// caches, or durable stores when the author did not apply an explicit role tag.
	stateStoreTokens = []string{
		"store", "storage", "database", "databases", "postgres", "postgresql",
		"mysql", "mariadb", "sqlite", "redis", "mongo", "mongodb", "dynamo",
		"dynamodb", "cassandra", "cockroach", "clickhouse", "firestore",
		"spanner", "bucket", "cache", "ledger", "vault", "history", "warehouse",
		"blob", "db", "s3", "sql",
	}
)

// PopulateStudioDiagramViews adds navigable views to the returned snapshot.
// The saved Model and layout remain authored, and each flow branch has its own path.
func PopulateStudioDiagramViews(snapshot *genhighbay.StudioSnapshot) error {
	proposalFlows := proposalDiagramFlows(snapshot)
	snapshot.ProposalFlowKeys = make([]string, 0, len(proposalFlows))
	for _, flow := range snapshot.Flows {
		if proposalFlows[flow.Key] {
			snapshot.ProposalFlowKeys = append(snapshot.ProposalFlowKeys, flow.Key)
		}
	}
	snapshot.SystemContextViews = []*genhighbay.StudioModelView{}
	snapshot.LandscapeViews = []*genhighbay.StudioModelView{}
	snapshot.ServicesViews = []*genhighbay.StudioModelView{}
	if snapshot.ModelJSON == "" {
		return nil
	}
	var design mdl.Design
	if err := json.Unmarshal([]byte(snapshot.ModelJSON), &design); err != nil {
		return fmt.Errorf("decode evaluated Model for diagrams: %w", err)
	}
	if design.Model == nil {
		return nil
	}
	originalViewsNil := design.Views == nil
	if originalViewsNil {
		if len(snapshot.Decisions) == 0 {
			return nil
		}
		design.Views = &mdl.Views{}
	}
	styled := applyDefaultDiagramStyles(&design)
	views := design.Views
	authoredDynamicViews := len(views.DynamicViews)
	nodes := indexModel(design.Model)
	for _, view := range views.ContextViews {
		snapshot.SystemContextViews = append(snapshot.SystemContextViews, &genhighbay.StudioModelView{
			ViewKey: view.Key, Title: optionalStudioText(view.Title),
		})
	}
	for _, view := range serviceLandscapeViews(views.LandscapeViews, nodes) {
		snapshot.LandscapeViews = append(snapshot.LandscapeViews, &genhighbay.StudioModelView{
			ViewKey: view.Key, Title: optionalStudioText(view.Title),
		})
	}
	for _, view := range views.ContainerViews {
		snapshot.ServicesViews = append(snapshot.ServicesViews, &genhighbay.StudioModelView{
			ViewKey: view.Key, Title: optionalStudioText(view.Title),
		})
	}
	index := indexStudioDiagrams(views, nodes)
	// A saved layout can outlive its authored view. Reserve that key as well.
	if snapshot.LayoutJSON != "" {
		var layout map[string]json.RawMessage
		if err := json.Unmarshal([]byte(snapshot.LayoutJSON), &layout); err != nil {
			return fmt.Errorf("read diagram layout keys: %w", err)
		}
		for key := range layout {
			index.usedKeys[key] = studioViewRoute{}
		}
	}
	paths := make(map[string]map[string][]*genhighbay.TraceTick)
	for _, tick := range snapshot.TraceTicks {
		// Examples supply values. Use the trace without an example for path timing.
		if tick.ExampleKey != nil {
			continue
		}
		if paths[tick.FlowKey] == nil {
			paths[tick.FlowKey] = map[string][]*genhighbay.TraceTick{}
		}
		label := studioValue(tick.BranchLabel)
		paths[tick.FlowKey][label] = append(paths[tick.FlowKey][label], tick)
	}

	systemID := serviceSystemID(design.Model)
	proposal := proposalDiagramMembership(snapshot, index)
	renderedFlows := slices.Clone(snapshot.Flows)
	for i, original := range snapshot.Flows {
		if len(paths[original.Key]) == 0 {
			continue
		}
		flow := *original
		flow.Branches = make([]*genhighbay.StudioFlowBranch, 0, len(original.Branches))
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
	syntheticViews := map[string]string{}
	if len(proposal.nodes) > 0 {
		key := index.newKey("proposal", "")
		scope := &mdl.ViewProps{Title: "Proposal scope", Key: key, ElementViews: proposal.elements()}
		for _, id := range slices.Sorted(maps.Keys(proposal.edges)) {
			scope.RelationshipViews = append(scope.RelationshipViews, &mdl.RelationshipView{ID: id})
		}
		// A container view outlines the system of every container it shows. The
		// browser reads the owner of new containers from SoftwareSystemID.
		addGeneratedContainerView(&design, scope, systemID)
		snapshot.ProposalViewKey = &key
		syntheticViews[syntheticContainerViewSignature(systemID, proposal)] = key
	}
	addedOptionViews := populateOptionDiagramViews(snapshot, &design, index, paths, systemID, syntheticViews)
	if originalViewsNil && snapshot.ProposalViewKey == nil && len(views.DynamicViews) == authoredDynamicViews && !addedOptionViews {
		return nil
	}
	if !styled && snapshot.ProposalViewKey == nil && len(views.DynamicViews) == authoredDynamicViews && !addedOptionViews {
		return nil
	}
	encoded, err := json.Marshal(design)
	if err != nil {
		return fmt.Errorf("encode Studio Model views: %w", err)
	}
	snapshot.ModelJSON = string(encoded)
	return nil
}

// populateOptionDiagramViews builds read-derived preview container views for
// each decision option that can be drawn on the model, keeping ownership and
// endpoint selection in this single server owner without mutating ProposalViewKey.
func populateOptionDiagramViews(
	snapshot *genhighbay.StudioSnapshot,
	design *mdl.Design,
	index studioDiagramIndex,
	paths map[string]map[string][]*genhighbay.TraceTick,
	systemID string,
	syntheticViews map[string]string,
) bool {
	if len(snapshot.Decisions) == 0 {
		return false
	}
	areas := make(map[string]string, len(snapshot.Areas))
	for _, area := range snapshot.Areas {
		areas[area.Key] = studioValue(area.ContainerKey)
	}
	flows := make(map[string]*genhighbay.StudioFlow, len(snapshot.Flows))
	for _, flow := range snapshot.Flows {
		flows[flow.Key] = flow
	}
	nodeSystem := make(map[string]string, len(index.nodes))
	for _, node := range index.nodes {
		nodeSystem[node.id] = node.systemID
	}

	added := false
	renderedDecisions := slices.Clone(snapshot.Decisions)
	for di, originalDecision := range snapshot.Decisions {
		decision := *originalDecision
		decision.Options = make([]*genhighbay.RevisionOption, len(originalDecision.Options))
		for oi, originalOption := range originalDecision.Options {
			option := *originalOption
			option.DiagramViewKey = nil
			scope, drawable := optionDiagramScope(
				originalDecision, originalOption, index, areas, flows, snapshot.PulseStreams, paths, nodeSystem, systemID,
			)
			if drawable {
				sig := syntheticContainerViewSignature(systemID, scope)
				key, exists := syntheticViews[sig]
				if !exists {
					key = index.newKey("option", originalDecision.Key+"\x00"+strconv.Itoa(oi))
					// Several options can share this view, and a downloaded diagram
					// carries its title, so the title names no single option.
					props := &mdl.ViewProps{
						Title: "Option scope", Key: key, ElementViews: scope.elements(),
					}
					for _, id := range slices.Sorted(maps.Keys(scope.edges)) {
						props.RelationshipViews = append(props.RelationshipViews, &mdl.RelationshipView{ID: id})
					}
					addGeneratedContainerView(design, props, systemID)
					syntheticViews[sig] = key
					added = true
				}
				option.DiagramViewKey = &key
			}
			decision.Options[oi] = &option
		}
		renderedDecisions[di] = &decision
	}
	snapshot.Decisions = renderedDecisions
	return added
}

// addGeneratedContainerView adds a view Highbay derives from the Model and
// places its boxes with generatedCallGap. Authored views keep their spacing.
func addGeneratedContainerView(design *mdl.Design, props *mdl.ViewProps, systemID string) {
	props.AutoLayout = &mdl.AutoLayout{RankSep: new(generatedCallGap)}
	if design.LayoutSpacingOverrides == nil {
		design.LayoutSpacingOverrides = map[string]mdl.LayoutSpacingOverrides{}
	}
	design.LayoutSpacingOverrides[props.Key] = mdl.LayoutSpacingOverrides{Rank: true}
	design.Views.ContainerViews = append(design.Views.ContainerViews, &mdl.ContainerView{
		ViewProps: props, SoftwareSystemID: systemID,
	})
}

// optionDiagramScope selects the exact existing Model elements and edges
// needed to preview one option, without first-authored-view fallback or
// blanket neighbor expansion.
func optionDiagramScope(
	decision *genhighbay.RevisionDecision,
	option *genhighbay.RevisionOption,
	index studioDiagramIndex,
	areas map[string]string,
	flows map[string]*genhighbay.StudioFlow,
	streams []*genhighbay.StudioPulseStream,
	paths map[string]map[string][]*genhighbay.TraceTick,
	nodeSystem map[string]string,
	systemID string,
) (studioDiagramMembership, bool) {
	scope := studioDiagramMembership{nodes: map[string]bool{}, edges: map[string]bool{}}
	if len(option.Deltas) == 0 {
		// Reuse genuine flow/step context for no-structural-change options;
		// leave DiagramViewKey absent when no bound model participant exists.
		seedDecisionFlowContext(decision, index, areas, flows, paths, scope)
		addEdgesBetween(scope, index.edges)
		return scope, len(scope.nodes) > 0
	}

	addsNew := false
	addsInternal := false
	for _, delta := range option.Deltas {
		switch delta.Op {
		case "adds_container":
			if node := index.nodes[delta.Target]; node.id != "" {
				scope.addNode(node.id)
			} else {
				addsNew = true
				if studioValue(delta.ContainerKind) != "external" {
					addsInternal = true
				}
			}
		case "changes_container", "removes_container":
			scope.addNode(index.nodes[delta.Target].id)
		case "adds_call", "changes_call", "removes_call":
			scope.addNode(index.nodes[delta.Target].id)
			if dest := studioValue(delta.Detail); dest != "" {
				scope.addNode(index.nodes[dest].id)
			}
		case "adds_stream":
			// No contract ties a stream's key to a Model box, so a box with that
			// key stays out. Only a stream the design doesn't declare is drawn.
			if !slices.ContainsFunc(streams, func(stream *genhighbay.StudioPulseStream) bool {
				return stream.Key == delta.Target
			}) {
				addsNew = true
				addsInternal = true
			}
		case "adds_confirmation":
			// Step keys are unique only within a flow; resolve strictly against
			// the decision's owning flow (matching ConfirmationSnapKey scope).
			if flow := flows[decision.FlowKey]; flow != nil {
				if step := findStudioStep(flow, delta.Target); step != nil {
					scope.addNode(index.nodes[areas[studioValue(step.AreaKey)]].id)
				}
			}
		case "moves_area":
			scope.addNode(index.nodes[areas[delta.Target]].id)
			if dest := studioValue(delta.Detail); dest != "" {
				scope.addNode(index.nodes[dest].id)
			}
		}
	}

	// Collect existing edges only among elements the option actually touched so
	// an implied system-level edge (such as Orders -> Stripe) never leaks onto
	// an owner boundary anchor added solely to frame a newly proposed service.
	addEdgesBetween(scope, index.edges)
	// Ensure the unique service-owning system is present so ModelViewer can
	// draw newly proposed internal elements inside its boundary without pulling
	// in unrelated existing containers.
	if addsInternal && systemID != "" && !scopeHasSystem(scope, nodeSystem, systemID) {
		scope.addNode(systemID)
	}
	return scope, len(scope.nodes) > 0 || addsNew
}

// seedDecisionFlowContext seeds bound C4 participants and traversed edges from
// the decision's anchored step or owning flow.
func seedDecisionFlowContext(
	decision *genhighbay.RevisionDecision,
	index studioDiagramIndex,
	areas map[string]string,
	flows map[string]*genhighbay.StudioFlow,
	paths map[string]map[string][]*genhighbay.TraceTick,
	scope studioDiagramMembership,
) {
	flow := flows[decision.FlowKey]
	if flow == nil {
		return
	}
	stepKey := studioValue(decision.StepKey)
	if stepKey != "" {
		if step := findStudioStep(flow, stepKey); step != nil {
			scope.addNode(index.nodes[areas[studioValue(step.AreaKey)]].id)
			if len(scope.nodes) == 0 {
				scope.addNode(index.nodes[studioValue(step.ActorKey)].id)
			}
		}
		for _, ticks := range paths[flow.Key] {
			for _, tick := range ticks {
				for _, cue := range tick.Steps {
					if cue.StepKey != stepKey {
						continue
					}
					scope.addNode(index.nodes[studioValue(cue.ContainerKey)].id)
					for _, edgeKey := range cue.C4EdgeKeys {
						if edge := index.edges[edgeKey]; edge != nil {
							scope.addEdge(edge)
						}
					}
				}
			}
		}
		if len(scope.nodes) > 0 {
			return
		}
	}
	for _, ticks := range paths[flow.Key] {
		for _, tick := range ticks {
			for _, cue := range tick.Steps {
				scope.addNode(index.nodes[studioValue(cue.ContainerKey)].id)
				for _, edgeKey := range cue.C4EdgeKeys {
					if edge := index.edges[edgeKey]; edge != nil {
						scope.addEdge(edge)
					}
				}
			}
		}
	}
	if len(scope.nodes) > 0 {
		return
	}
	for _, step := range flow.Steps {
		scope.addNode(index.nodes[areas[studioValue(step.AreaKey)]].id)
		scope.addNode(index.nodes[studioValue(step.ActorKey)].id)
	}
}

// findStudioStep locates a flow step by key.
func findStudioStep(flow *genhighbay.StudioFlow, stepKey string) *genhighbay.StudioFlowStep {
	for _, step := range flow.Steps {
		if step.Key == stepKey {
			return step
		}
	}
	return nil
}

// scopeHasSystem reports whether scope already includes systemID or any
// container belonging to systemID.
func scopeHasSystem(scope studioDiagramMembership, nodeSystem map[string]string, systemID string) bool {
	if scope.nodes[systemID] {
		return true
	}
	for id := range scope.nodes {
		if nodeSystem[id] == systemID {
			return true
		}
	}
	return false
}

// addEdgesBetween includes only existing relationships whose endpoints are
// both already in scope.
func addEdgesBetween(scope studioDiagramMembership, edges map[string]*mdl.Relationship) {
	for _, edge := range edges {
		if scope.nodes[edge.SourceID] && scope.nodes[edge.DestinationID] {
			scope.edges[edge.ID] = true
		}
	}
}

// syntheticContainerViewSignature uniquely identifies a generated container
// view's owner, elements, and edges so identical option views share one entry.
func syntheticContainerViewSignature(systemID string, scope studioDiagramMembership) string {
	var b strings.Builder
	b.WriteString(systemID)
	b.WriteByte('\x00')
	for _, id := range slices.Sorted(maps.Keys(scope.nodes)) {
		b.WriteString(id)
		b.WriteByte(',')
	}
	b.WriteByte('\x00')
	for _, id := range slices.Sorted(maps.Keys(scope.edges)) {
		b.WriteString(id)
		b.WriteByte(',')
	}
	return b.String()
}

// serviceSystemID returns the system that owns the design's services: the only
// internal system with a container bound to a Goa service or, before any
// container is bound, the only internal system. It returns an empty string when
// several systems qualify, because the design then does not say which of them
// a new container belongs to.
func serviceSystemID(model *mdl.Model) string {
	var internal, owners []string
	for _, system := range model.Systems {
		if system.Location == mdl.LocationExternal {
			continue
		}
		internal = append(internal, system.ID)
		if slices.ContainsFunc(system.Containers, func(container *mdl.Container) bool { return container.ServiceName != "" }) {
			owners = append(owners, system.ID)
		}
	}
	if len(owners) == 0 {
		owners = internal
	}
	if len(owners) != 1 {
		return ""
	}
	return owners[0]
}

// applyDefaultDiagramStyles prefixes required Model base tags when absent,
// attaches semantic role tags where the authored Model left them implicit
// (External systems, State stores, Event streams, and Async relationships), and
// appends Highbay's default C4 shapes and palette for any tag the author did
// not explicitly style. Existing author tags and custom styles stay last so
// Model's last-tag-wins resolution preserves them; in the browser UI, Highbay's
// light/dark CSS tokens theme colors on the six standard C4 tags while
// standalone SVG exports use the Model style palette.
func applyDefaultDiagramStyles(design *mdl.Design) bool {
	changed := false
	existingElements := map[string]bool{}
	existingRelations := map[string]bool{}
	if design.Views.Styles != nil {
		for _, style := range design.Views.Styles.Elements {
			if style != nil && style.Tag != "" {
				existingElements[style.Tag] = true
			}
		}
		for _, style := range design.Views.Styles.Relationships {
			if style != nil && style.Tag != "" {
				existingRelations[style.Tag] = true
			}
		}
	}
	enrichRelation := func(edge *mdl.Relationship) {
		if edge == nil {
			return
		}
		if prefixDiagramTags(&edge.Tags, "Relationship") {
			changed = true
		}
		isAsync := edge.InteractionStyle == mdl.InteractionAsynchronous ||
			len(edge.Publishes) > 0 || len(edge.Subscribes) > 0 ||
			len(edge.Dispatches) > 0 || len(edge.Processes) > 0
		if isAsync &&
			!hasAuthorStyledTag(edge.Tags, existingRelations, "Relationship") &&
			ensureDiagramTag(&edge.Tags, "Async") {
			changed = true
		}
	}
	for _, person := range design.Model.People {
		if prefixDiagramTags(&person.Tags, "Element", "Person") {
			changed = true
		}
		for _, edge := range person.Relationships {
			enrichRelation(edge)
		}
	}
	for _, system := range design.Model.Systems {
		if prefixDiagramTags(&system.Tags, "Element", "Software System") {
			changed = true
		}
		if system.Location == mdl.LocationExternal &&
			!hasAuthorStyledTag(system.Tags, existingElements, "Element", "Software System") &&
			ensureDiagramTag(&system.Tags, "External") {
			changed = true
		}
		for _, edge := range system.Relationships {
			enrichRelation(edge)
		}
		for _, container := range system.Containers {
			if prefixDiagramTags(&container.Tags, "Element", "Container") {
				changed = true
			}
			if container.ServiceName == "" &&
				!hasAnyDiagramTag(container.Tags, "State store", "Event stream", "External") &&
				!hasAuthorStyledTag(container.Tags, existingElements, "Element", "Container") {
				if matchesDiagramTokens(container.Technology, container.Name, eventStreamTokens) {
					if ensureDiagramTag(&container.Tags, "Event stream") {
						changed = true
					}
				} else if matchesDiagramTokens(container.Technology, container.Name, stateStoreTokens) {
					if ensureDiagramTag(&container.Tags, "State store") {
						changed = true
					}
				}
			}
			for _, edge := range container.Relationships {
				enrichRelation(edge)
			}
			for _, component := range container.Components {
				for _, edge := range component.Relationships {
					enrichRelation(edge)
				}
			}
		}
	}
	if design.Views.Styles == nil {
		design.Views.Styles = &mdl.Styles{}
	}
	for _, role := range defaultDiagramRoles {
		if existingElements[role.tag] {
			continue
		}
		design.Views.Styles.Elements = append(design.Views.Styles.Elements, &mdl.ElementStyle{
			Tag:        role.tag,
			Shape:      role.shape,
			Background: role.background,
			Color:      role.color,
			Stroke:     role.stroke,
			Border:     mdl.BorderSolid,
		})
		changed = true
	}
	for _, rel := range defaultDiagramRelations {
		if existingRelations[rel.tag] {
			continue
		}
		thickness, dashed := 2, rel.dashed
		design.Views.Styles.Relationships = append(design.Views.Styles.Relationships, &mdl.RelationshipStyle{
			Tag:       rel.tag,
			Thickness: &thickness,
			Dashed:    &dashed,
			Routing:   mdl.RoutingOrthogonal,
			Color:     rel.color,
		})
		changed = true
	}
	return changed
}

// prefixDiagramTags prepends any missing base tags to a comma-separated Model
// tag list so more specific role and author tags stay last (last-tag-wins).
func prefixDiagramTags(tags *string, base ...string) bool {
	var missing []string
	for _, tag := range base {
		if !hasAnyDiagramTag(*tags, tag) {
			missing = append(missing, tag)
		}
	}
	if len(missing) == 0 {
		return false
	}
	prefix := strings.Join(missing, ",")
	if strings.TrimSpace(*tags) == "" {
		*tags = prefix
		return true
	}
	*tags = prefix + "," + *tags
	return true
}

// hasAuthorStyledTag reports whether tags contains any tag outside baseTags
// that already has an explicit style declared by the author.
func hasAuthorStyledTag(tags string, styled map[string]bool, baseTags ...string) bool {
	if len(styled) == 0 {
		return false
	}
	for part := range strings.SplitSeq(tags, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" || slices.Contains(baseTags, trimmed) {
			continue
		}
		if styled[trimmed] {
			return true
		}
	}
	return false
}

// ensureDiagramTag appends tag to a comma-separated Model tag list when absent.
func ensureDiagramTag(tags *string, tag string) bool {
	if hasAnyDiagramTag(*tags, tag) {
		return false
	}
	if strings.TrimSpace(*tags) == "" {
		*tags = tag
		return true
	}
	*tags = *tags + "," + tag
	return true
}

// hasAnyDiagramTag reports whether any candidate appears in a comma-separated tag list.
func hasAnyDiagramTag(tags string, candidates ...string) bool {
	for part := range strings.SplitSeq(tags, ",") {
		trimmed := strings.TrimSpace(part)
		if slices.Contains(candidates, trimmed) {
			return true
		}
	}
	return false
}

// matchesDiagramTokens checks whether any alphanumeric word in technology or
// name matches one of the semantic tokens (case-insensitively).
func matchesDiagramTokens(technology, name string, tokens []string) bool {
	for _, text := range []string{technology, name} {
		for word := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}) {
			if slices.Contains(tokens, word) {
				return true
			}
		}
	}
	return false
}

// exampleDiagramPath selects the trace named by an example's step values.
// Examples that refer to multiple alternate paths have no single diagram.
func exampleDiagramPath(flow *genhighbay.StudioFlow, values map[string]string) (*string, *string) {
	var chosen *genhighbay.StudioFlowBranch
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

// serviceLandscapeViews lists authored Landscape drawings that show a software
// system with a service container and keeps their authored order.
func serviceLandscapeViews(views []*mdl.LandscapeView, nodes []studioNode) []*mdl.LandscapeView {
	owners := make(map[string]bool)
	for _, node := range nodes {
		if node.service != "" {
			owners[node.systemID] = true
		}
	}
	var selected []*mdl.LandscapeView
	for _, view := range views {
		if slices.ContainsFunc(view.ElementViews, func(ref *mdl.ElementView) bool { return owners[ref.ID] }) {
			selected = append(selected, view)
		}
	}
	return selected
}

// indexStudioDiagrams binds view membership and reserves names already used by the author.
func indexStudioDiagrams(views *mdl.Views, nodes []studioNode) studioDiagramIndex {
	index := studioDiagramIndex{
		nodes: make(map[string]studioNode, len(nodes)), edges: map[string]*mdl.Relationship{},
		usedKeys: authoredViewRoutes(views),
	}
	for _, node := range nodes {
		index.nodes[node.key] = node
		for _, edge := range node.relationships {
			index.edges[modelKey(edge.Key, edge.ID)] = edge
		}
	}
	return index
}

// newKey uses a path identity to reserve a stable view key within this one model.
func (index studioDiagramIndex) newKey(scope, path string) string {
	digest := sha256.Sum256([]byte(scope + "\x00" + path))
	base := fmt.Sprintf("highbay-%s-%x", scope, digest[:8])
	key := base
	for i := 1; ; i++ {
		if _, used := index.usedKeys[key]; !used {
			break
		}
		key = base + "-" + strconv.Itoa(i)
	}
	index.usedKeys[key] = studioViewRoute{}
	return key
}

// addFlowView uses the trace's causal order and emits local notes for steps without an edge.
func (index studioDiagramIndex) addFlowView(
	views *mdl.Views, flow *genhighbay.StudioFlow, branch string,
	ticks []*genhighbay.TraceTick, proposal studioDiagramMembership, include bool,
) *string {
	membership := studioDiagramMembership{nodes: map[string]bool{}}
	var notes []*mdl.DynamicViewNote
	var edges []*mdl.RelationshipView
	steps := make(map[string]*genhighbay.StudioFlowStep, len(flow.Steps))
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
func proposalDiagramFlows(snapshot *genhighbay.StudioSnapshot) map[string]bool {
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
	snapshot *genhighbay.StudioSnapshot, index studioDiagramIndex,
) studioDiagramMembership {
	scope := studioDiagramMembership{nodes: map[string]bool{}, edges: map[string]bool{}}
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
	if id != "" {
		scope.nodes[id] = true
	}
}

// addEdge includes the endpoints of a relationship visible in this scope.
func (scope studioDiagramMembership) addEdge(edge *mdl.Relationship) {
	scope.addNode(edge.SourceID)
	scope.addNode(edge.DestinationID)
}

// expand adds the direct neighbors of the changed elements and the edges
// between included elements, including calls to or from the owning system.
func (scope studioDiagramMembership) expand(edges map[string]*mdl.Relationship) {
	var neighbors []string
	for _, edge := range edges {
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
