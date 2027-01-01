// This file indexes evaluated design facts without encoding unopened item bodies.
package controlplane

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// studioDesignEvidence identifies the semantic content of one Studio view and
// preserves individually addressable operations, types and files.
func studioDesignEvidence(design *studioDesign) []designEvidenceSection {
	s := design.snapshot
	var blockers []*genhighbay.StudioAgreementBlocker
	if s.Agreement != nil {
		blockers = s.Agreement.Blockers
	}
	var scenarios []designeval.StoryScenario
	var unfinished []designeval.StoryDraft
	var scenarioErr error
	if design.evaluation != nil {
		scenarios, unfinished, scenarioErr = designeval.StoryScenarios(design.evaluation.Stories)
	}
	coverage := make(map[[2]string]string, len(scenarios)+len(unfinished))
	for _, scenario := range scenarios {
		coverage[[2]string{scenario.Story, scenario.Key}] = "included"
	}
	for _, flow := range unfinished {
		coverage[[2]string{flow.Story, flow.Key}] = "unfinished"
	}
	var unused []*genhighbay.StudioToolUsage
	for _, row := range s.ToolUsage {
		if len(row.FlowKeys) == 0 {
			unused = append(unused, row)
		}
	}
	sections := []designEvidenceSection{
		evidenceSection("agreement_blockers", blockers, func(b *genhighbay.StudioAgreementBlocker) designEvidenceEntry {
			return evidenceEntry(derefStr(b.TargetKey), b.Kind, b.Message)
		}, genhighbay.EncodeStudioAgreementBlocker),
		evidenceSection("diagnostics", s.Diagnostics, func(d *genhighbay.StudioDesignDiagnostic) designEvidenceEntry {
			key := d.Code + ":" + derefStr(d.TargetKey) + ":" + derefStr(d.File)
			if d.Line != nil {
				key += ":" + strconv.Itoa(*d.Line)
			}
			return evidenceEntry(key, derefStr(d.FlowKey), d.Message)
		}, genhighbay.EncodeStudioDesignDiagnostic),
		evidenceSection("flows", s.Flows, func(f *genhighbay.StudioFlow) designEvidenceEntry {
			verification := coverage[[2]string{f.Story, f.Key}]
			switch {
			case scenarioErr != nil:
				verification = "generation_blocked"
			case verification == "":
				verification = "not_generated"
			}
			count := len(f.Examples)
			entry := evidenceEntry(f.Key, f.Story, f.Title)
			entry.verification, entry.exampleCount = &verification, &count
			return entry
		}, genhighbay.EncodeStudioFlow),
		evidenceSection("changes", s.Changes, func(ch *genhighbay.StudioChange) designEvidenceEntry {
			return evidenceEntry(ch.Key, derefStr(ch.ParentKey), ch.Change+" "+ch.Kind+" "+ch.Title)
		}, genhighbay.EncodeStudioChange),
		evidenceSection("decisions", s.Decisions, func(d *genhighbay.RevisionDecision) designEvidenceEntry {
			return evidenceEntry(d.Key, d.FlowKey, d.Prompt)
		}, genhighbay.EncodeRevisionDecision),
		evidenceSection("decision_removals", s.DecisionRemovals, func(d *genhighbay.DecisionRemoval) designEvidenceEntry {
			return evidenceEntry(d.DecisionKey, "", d.Prompt)
		}, genhighbay.EncodeDecisionRemoval),
		evidenceSection("decision_answers", s.DecisionAnswers, func(d *genhighbay.DecisionAnswerState) designEvidenceEntry {
			return evidenceEntry(d.DecisionKey, "", d.Status)
		}, genhighbay.EncodeDecisionAnswerState),
		evidenceSection("findings", s.SkepticFindings, func(f *genhighbay.SkepticFinding) designEvidenceEntry {
			return evidenceEntry(f.ID, "", f.Title)
		}, genhighbay.EncodeSkepticFinding),
		evidenceSection("areas", s.Areas, func(a *genhighbay.StudioArea) designEvidenceEntry {
			return evidenceEntry(a.Key, derefStr(a.ContainerKey), a.Title)
		}, genhighbay.EncodeStudioArea),
		evidenceSection("services", s.ServiceContracts, func(svc *genhighbay.StudioServiceContract) designEvidenceEntry {
			return evidenceEntry(svc.ServiceKey, derefStr(svc.ContainerKey), svc.Title)
		}, encodeDesignService),
		serviceEvidence("operations", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioMethod { return svc.Methods },
			func(m *genhighbay.StudioMethod) (string, string) { return m.ExposureKey, m.Name },
			genhighbay.EncodeStudioMethod),
		serviceEvidence("types", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioContractType { return svc.Types },
			func(t *genhighbay.StudioContractType) (string, string) { return t.TypeKey, t.Name },
			genhighbay.EncodeStudioContractType),
		serviceEvidence("service_policies", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.AgentPolicy { return svc.Agents },
			func(p *genhighbay.AgentPolicy) (string, string) { return p.AgentID, "" },
			genhighbay.EncodeAgentPolicy),
		serviceEvidence("service_tools", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.ToolContract { return svc.AgentTools },
			func(t *genhighbay.ToolContract) (string, string) { return t.ID, t.Name },
			genhighbay.EncodeToolContract),
		evidenceSection("unused_tools", unused, func(row *genhighbay.StudioToolUsage) designEvidenceEntry {
			if key, ok := row.Tool.AsAgent(); ok {
				return evidenceEntry(string(key), row.ServiceKey, "Inside agent action absent from finished flows")
			}
			key, _ := row.Tool.AsMcp()
			return evidenceEntry(string(key), row.ServiceKey, "MCP action absent from finished flows")
		}, genhighbay.EncodeStudioToolUsage),
		serviceEvidence("clients", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioClientPackage { return svc.Clients },
			func(client *genhighbay.StudioClientPackage) (string, string) {
				return client.DocSymbol, client.PackageName
			},
			genhighbay.EncodeStudioClientPackage),
		serviceEvidence("published_events", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioFlowStreamEvent { return svc.Publishes },
			streamEvidenceLabel, genhighbay.EncodeStudioFlowStreamEvent),
		serviceEvidence("subscribed_events", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioFlowStreamEvent { return svc.Subscribes },
			streamEvidenceLabel, genhighbay.EncodeStudioFlowStreamEvent),
		serviceEvidence("dispatched_jobs", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioFlowPoolJob { return svc.Dispatches },
			poolEvidenceLabel, genhighbay.EncodeStudioFlowPoolJob),
		serviceEvidence("processed_jobs", s.ServiceContracts,
			func(svc *genhighbay.StudioServiceContract) []*genhighbay.StudioFlowPoolJob { return svc.Processes },
			poolEvidenceLabel, genhighbay.EncodeStudioFlowPoolJob),
		evidenceSection("streams", s.PulseStreams, func(stream *genhighbay.StudioPulseStream) designEvidenceEntry {
			return evidenceEntry(stream.Key, "", derefStr(stream.Description))
		}, genhighbay.EncodeStudioPulseStream),
		evidenceSection("pools", s.PulsePools, func(pool *genhighbay.StudioPulsePool) designEvidenceEntry {
			return evidenceEntry(pool.Key, "", derefStr(pool.Description))
		}, genhighbay.EncodeStudioPulsePool),
		evidenceSection("service_placements", s.NewServiceCode, func(placement *genhighbay.ServicePlacement) designEvidenceEntry {
			return evidenceEntry(placement.ServiceKey, "", "")
		}, genhighbay.EncodeServicePlacement),
		evidenceSection("document_references", s.DesignDocs.Refs, func(ref *genhighbay.StudioDesignDocRef) designEvidenceEntry {
			return evidenceEntry(ref.Target, ref.File, ref.Kind)
		}, genhighbay.EncodeStudioDesignDocRef),
		evidenceSection("trace_ticks", s.TraceTicks, func(t *genhighbay.TraceTick) designEvidenceEntry {
			key := derefStr(t.BranchLabel) + "/" + derefStr(t.ExampleKey) + "/" + strconv.Itoa(t.TickIndex)
			return evidenceEntry(key, t.FlowKey, "")
		}, genhighbay.EncodeTraceTick),
		evidenceSection("design_predecessors", s.BasedOn, func(source *genhighbay.EarlierRequest) designEvidenceEntry {
			return evidenceEntry(source.ChangeID, "", source.RequestRevision)
		}, genhighbay.EncodeEarlierRequest),
		evidenceSection("agreed_predecessors", s.AgreedPredecessors, func(source *genhighbay.BuildAgreement) designEvidenceEntry {
			return evidenceEntry(source.ChangeID, "", source.RequestRevision)
		}, genhighbay.EncodeBuildAgreement),
		textEvidence("documents", "markdown", s.DesignDocs.MarkdownFiles),
		textEvidence("source_files", "go", s.DesignDocs.SourceFiles),
	}
	if s.DependencyFloorBlock != nil {
		sections = append(sections, singleEvidence("dependency_floor", func() ([]byte, error) {
			return genhighbay.EncodeDependencyFloorBlock(s.DependencyFloorBlock)
		}))
	}
	if s.EmbeddedDesignChanges != nil {
		sections = append(sections, singleEvidence("embedded_files", func() ([]byte, error) {
			return genhighbay.EncodeEmbeddedDesignChanges(s.EmbeddedDesignChanges)
		}))
	}
	if s.ModelJSON != "" {
		sections = append(sections, singleEvidence("model", func() ([]byte, error) {
			return []byte(s.ModelJSON), nil
		}))
	}
	if design.evaluation != nil {
		sections = append(sections, singleEvidence("verification_plan", func() ([]byte, error) {
			if scenarioErr != nil {
				return json.Marshal(struct {
					Error string `json:"error"`
				}{Error: scenarioErr.Error()})
			}
			return json.Marshal(struct {
				Scenarios  []designeval.StoryScenario `json:"scenarios"`
				Unfinished []designeval.StoryDraft    `json:"unfinished_flows"`
			}{Scenarios: nonNilSlice(scenarios), Unfinished: nonNilSlice(unfinished)})
		}))
	}
	sections = append(sections, architectureEvidence(studioEvidenceArchitecture(design.architecture, design.evaluation))...)
	target := []string{derefStr(s.ChangeID), derefStr(s.RequestRevision), derefStr(s.HeadCommit)}
	if design.reviewID != "" {
		target = append(target, design.reviewID)
	}
	return bindDesignEvidence(sections, target...)
}

// architectureEvidence exposes the same saved containers, relationships and
// guardrails as the full preview, one evaluated record at a time.
func architectureEvidence(a savedArchitecture) []designEvidenceSection {
	sections := []designEvidenceSection{
		evidenceSection("containers", a.Containers, func(c *genhighbay.C4Container) designEvidenceEntry {
			return evidenceEntry(c.ID, "", c.Name)
		}, genhighbay.EncodeC4Container),
		evidenceSection("relationships", a.Edges, func(e *genhighbay.C4Edge) designEvidenceEntry {
			return evidenceEntry(e.ToID, e.FromID, e.Protocol)
		}, genhighbay.EncodeC4Edge),
		evidenceSection("agent_policies", a.AgentPolicies, func(p *genhighbay.AgentPolicy) designEvidenceEntry {
			return evidenceEntry(p.AgentID, "", "")
		}, genhighbay.EncodeAgentPolicy),
		evidenceSection("agent_tools", a.Tools, func(t *genhighbay.ToolContract) designEvidenceEntry {
			return evidenceEntry(t.ID, t.Toolset, t.Name)
		}, genhighbay.EncodeToolContract),
	}
	if a.SystemName != "" {
		sections = append(sections, singleEvidence("architecture_summary", func() ([]byte, error) {
			evaluated := designeval.Result{
				SystemName: a.SystemName, Containers: a.Containers, Edges: a.Edges,
				AgentPolicies: a.AgentPolicies, Tools: a.Tools,
			}
			return json.Marshal(struct {
				SystemName   string `json:"system_name"`
				DesignDigest string `json:"design_digest"`
				Banner       string `json:"banner"`
			}{SystemName: a.SystemName, DesignDigest: a.DesignDigest, Banner: evaluated.Summary()})
		}))
	}
	return sections
}

// bindDesignEvidence makes references specific to the card revision or
// repository commit that produced their facts.
func bindDesignEvidence(sections []designEvidenceSection, identity ...string) []designEvidenceSection {
	target := designDigest(identity...)
	for i := range sections {
		sections[i].target = target
	}
	return sections
}

// evidenceSection uses the existing codec for the exact evaluated item.
func evidenceSection[T any](
	kind genhighbay.DesignEvidenceKind, values []T, describe func(T) designEvidenceEntry,
	encode func(T) ([]byte, error),
) designEvidenceSection {
	return designEvidenceSection{
		kind: kind, count: len(values),
		entries: func(yield func(designEvidenceEntry) bool) {
			for _, value := range values {
				entry := describe(value)
				entry.body = func() ([]byte, error) { return encode(value) }
				if !yield(entry) {
					return
				}
			}
		},
	}
}

// serviceEvidence groups nested evidence under the exact owning service key
// without copying or encoding the full service contracts.
func serviceEvidence[T any](
	kind genhighbay.DesignEvidenceKind, services []*genhighbay.StudioServiceContract,
	values func(*genhighbay.StudioServiceContract) []T, label func(T) (string, string),
	encode func(T) ([]byte, error),
) designEvidenceSection {
	count := 0
	for _, service := range services {
		count += len(values(service))
	}
	return designEvidenceSection{
		kind: kind, count: count,
		entries: func(yield func(designEvidenceEntry) bool) {
			for _, service := range services {
				for _, item := range values(service) {
					key, title := label(item)
					entry := evidenceEntry(key, service.ServiceKey, title)
					entry.body = func() ([]byte, error) { return encode(item) }
					if !yield(entry) {
						return
					}
				}
			}
		},
	}
}

// textEvidence preserves exact authored text in deterministic path order.
func textEvidence(kind genhighbay.DesignEvidenceKind, format string, files map[string]string) designEvidenceSection {
	keys := slices.Sorted(maps.Keys(files))
	return designEvidenceSection{
		kind: kind, count: len(keys),
		entries: func(yield func(designEvidenceEntry) bool) {
			for _, key := range keys {
				if !yield(designEvidenceEntry{
					key: key, format: format,
					body: func() ([]byte, error) { return []byte(files[key]), nil },
				}) {
					return
				}
			}
		},
	}
}

// singleEvidence indexes a document or report with no smaller owner resource.
func singleEvidence(kind genhighbay.DesignEvidenceKind, encode func() ([]byte, error)) designEvidenceSection {
	return designEvidenceSection{
		kind: kind, count: 1,
		entries: func(yield func(designEvidenceEntry) bool) {
			yield(designEvidenceEntry{key: string(kind), format: "json", body: encode})
		},
	}
}

// evidenceEntry labels one indexed JSON item with its domain identity.
func evidenceEntry(key, scope, label string) designEvidenceEntry {
	return designEvidenceEntry{key: key, scope: scope, label: label, format: "json"}
}

// streamEvidenceLabel names a service's stream and topic for the scoped catalog.
func streamEvidenceLabel(event *genhighbay.StudioFlowStreamEvent) (string, string) {
	return event.StreamKey, event.Topic
}

// poolEvidenceLabel names a service's pool and job for the scoped catalog.
func poolEvidenceLabel(job *genhighbay.StudioFlowPoolJob) (string, string) {
	return job.PoolKey, job.JobType
}

// encodeDesignService gives the service's responsibilities and the sizes of its
// separate collections. An agent can then open the operation or type it needs.
func encodeDesignService(service *genhighbay.StudioServiceContract) ([]byte, error) {
	return json.Marshal(struct {
		ServiceKey   string   `json:"service_key"`
		ContainerKey *string  `json:"container_key,omitempty"`
		Title        string   `json:"title"`
		Description  *string  `json:"description,omitempty"`
		Transports   []string `json:"transports"`
		AreaKeys     []string `json:"area_keys"`
		OwnedState   []string `json:"owned_state"`
		DocFile      *string  `json:"doc_file,omitempty"`
		Operations   int      `json:"operation_count"`
		Types        int      `json:"type_count"`
		Policies     int      `json:"agent_policy_count"`
		Tools        int      `json:"agent_tool_count"`
		Clients      int      `json:"client_count"`
	}{
		ServiceKey: service.ServiceKey, ContainerKey: service.ContainerKey, Title: service.Title,
		Description: service.Description, Transports: service.Transports, AreaKeys: service.AreaKeys,
		OwnedState: service.OwnedState, DocFile: service.DocFile, Operations: len(service.Methods),
		Types: len(service.Types), Policies: len(service.Agents), Tools: len(service.AgentTools),
		Clients: len(service.Clients),
	})
}
