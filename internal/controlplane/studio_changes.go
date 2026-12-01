// This file computes deterministic StudioChangeItem diffs between a Change
// Card's evaluated System Studio snapshot and its comparison baseline (either
// the starting repository commit's evaluation or the agreed revision in force
// for a waiting mid-build Proposed Revision) without invoking the Go compiler.
package controlplane

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"goa.design/model/mdl"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// studioDiffEntry holds the identity, display title, and canonical digest of
	// one Studio element, relationship, flow item, contract item, or document.
	studioDiffEntry struct {
		// kind is one of the 18 StudioChangeItem.Kind values.
		kind string
		// key is the item's key within its kind (and optional parentKey).
		key string
		// parentKey is the enclosing scope key when applicable, or empty.
		parentKey string
		// title is the non-empty human-facing display label.
		title string
		// fingerprint is the canonical SHA-256 JSON digest of the item's state.
		fingerprint string
	}
)

var (
	// studioChangeKindRank orders StudioChangeItem entries deterministically by domain layer.
	studioChangeKindRank = map[string]int{
		"person":          1,
		"software_system": 2,
		"container":       3,
		"component":       4,
		"relationship":    5,
		"area":            6,
		"flow":            7,
		"step":            8,
		"branch":          9,
		"example":         10,
		"service":         11,
		"method":          12,
		"agent":           13,
		"tool":            14,
		"client":          15,
		"stream":          16,
		"pool":            17,
		"doc":             18,
	}
)

// computeStudioChanges returns all added, changed, and removed items between
// (beforeEval, beforeDocs) and (afterEval, afterDocs) in deterministic order.
func computeStudioChanges(
	beforeEval, afterEval *designeval.SystemEvaluation,
	beforeDocs, afterDocs *genhighbay.StudioDesignDocsItem,
) []*genhighbay.StudioChangeItem {
	before := collectStudioDiffEntries(beforeEval, beforeDocs)
	after := collectStudioDiffEntries(afterEval, afterDocs)
	changes := []*genhighbay.StudioChangeItem{}

	for id, afterEntry := range after {
		beforeEntry, existed := before[id]
		if !existed {
			changes = append(changes, newStudioChangeItem(afterEntry, "added"))
			continue
		}
		if beforeEntry.fingerprint != afterEntry.fingerprint {
			changes = append(changes, newStudioChangeItem(afterEntry, "changed"))
		}
	}
	for id, beforeEntry := range before {
		if _, exists := after[id]; !exists {
			changes = append(changes, newStudioChangeItem(beforeEntry, "removed"))
		}
	}

	slices.SortFunc(changes, func(a, b *genhighbay.StudioChangeItem) int {
		if c := cmp.Compare(studioChangeKindRank[a.Kind], studioChangeKindRank[b.Kind]); c != 0 {
			return c
		}
		if c := cmp.Compare(derefStr(a.ParentKey), derefStr(b.ParentKey)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		return cmp.Compare(a.Change, b.Change)
	})
	return changes
}

// newStudioChangeItem constructs one StudioChangeItem from entry and changeKind.
func newStudioChangeItem(entry studioDiffEntry, changeKind string) *genhighbay.StudioChangeItem {
	item := &genhighbay.StudioChangeItem{
		Kind:   entry.kind,
		Key:    entry.key,
		Change: changeKind,
		Title:  cmp.Or(strings.TrimSpace(entry.title), entry.key),
	}
	if entry.parentKey != "" {
		parent := entry.parentKey
		item.ParentKey = &parent
	}
	return item
}

// collectStudioDiffEntries indexes every comparable item across C4, Areas,
// Flows, ServiceContracts, Pulse topology, and Design Docs.
func collectStudioDiffEntries(
	sysEval *designeval.SystemEvaluation,
	docs *genhighbay.StudioDesignDocsItem,
) map[string]studioDiffEntry {
	out := make(map[string]studioDiffEntry)
	put := func(entry studioDiffEntry) {
		if entry.kind == "" || entry.key == "" || entry.fingerprint == "" {
			return
		}
		entry.title = cmp.Or(strings.TrimSpace(entry.title), entry.key)
		out[entry.kind+"\x00"+entry.parentKey+"\x00"+entry.key] = entry
	}

	if sysEval != nil {
		collectC4ModelDiffEntries(sysEval, put)
		for _, area := range sysEval.Areas {
			if area == nil || area.Key == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "area",
				key:         area.Key,
				title:       area.Title,
				fingerprint: jsonFingerprint(area),
			})
		}
		for _, flow := range sysEval.Flows {
			if flow == nil || flow.Key == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "flow",
				key:         flow.Key,
				title:       flow.Title,
				fingerprint: jsonFingerprint(flow),
			})
			for _, step := range flow.Steps {
				if step == nil || step.Key == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "step",
					key:         step.Key,
					parentKey:   flow.Key,
					title:       step.Summary,
					fingerprint: jsonFingerprint(step),
				})
			}
			for _, br := range flow.Branches {
				if br == nil || br.Label == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "branch",
					key:         br.Label,
					parentKey:   flow.Key,
					title:       br.Label,
					fingerprint: jsonFingerprint(br),
				})
			}
			for _, ex := range flow.Examples {
				if ex == nil || ex.Key == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "example",
					key:         ex.Key,
					parentKey:   flow.Key,
					title:       ex.Title,
					fingerprint: jsonFingerprint(ex),
				})
			}
		}
		for _, sc := range sysEval.ServiceContracts {
			if sc == nil || sc.ServiceKey == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "service",
				key:         sc.ServiceKey,
				title:       sc.Title,
				fingerprint: jsonFingerprint(sc),
			})
			for _, m := range sc.Methods {
				if m == nil || m.Name == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "method",
					key:         m.Name,
					parentKey:   sc.ServiceKey,
					title:       m.Name,
					fingerprint: jsonFingerprint(m),
				})
			}
			for _, ag := range sc.Agents {
				if ag == nil || ag.AgentID == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "agent",
					key:         ag.AgentID,
					parentKey:   sc.ServiceKey,
					title:       ag.AgentID,
					fingerprint: jsonFingerprint(ag),
				})
			}
			for _, tc := range sc.AgentTools {
				if tc == nil || tc.ID == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "tool",
					key:         tc.ID,
					parentKey:   sc.ServiceKey,
					title:       tc.Name,
					fingerprint: jsonFingerprint(tc),
				})
			}
			for _, cl := range sc.Clients {
				if cl == nil || cl.PackageName == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "client",
					key:         cl.PackageName,
					parentKey:   sc.ServiceKey,
					title:       cl.PackageName + " -> " + cl.TargetKey,
					fingerprint: jsonFingerprint(cl),
				})
			}
		}
		for _, st := range sysEval.PulseStreams {
			if st == nil || st.Key == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "stream",
				key:         st.Key,
				title:       st.Key,
				fingerprint: jsonFingerprint(st),
			})
		}
		for _, pl := range sysEval.PulsePools {
			if pl == nil || pl.Key == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "pool",
				key:         pl.Key,
				title:       pl.Key,
				fingerprint: jsonFingerprint(pl),
			})
		}
	}

	effectiveDocs := docs
	if effectiveDocs == nil && sysEval != nil && sysEval.StudioDocs != nil {
		effectiveDocs = sysEval.StudioDocs
	}
	if effectiveDocs != nil {
		for path, content := range effectiveDocs.MarkdownFiles {
			if path == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "doc",
				key:         path,
				title:       path,
				fingerprint: jsonFingerprint(content),
			})
		}
	}
	return out
}

// collectC4ModelDiffEntries extracts C4 People, SoftwareSystems, Containers
// (enriched with bound ServiceContract digests so contract-only edits mark
// their C4 container as changed), Components, and Relationships from ModelJSON.
func collectC4ModelDiffEntries(
	sysEval *designeval.SystemEvaluation,
	put func(studioDiffEntry),
) {
	if sysEval == nil || strings.TrimSpace(sysEval.ModelJSON) == "" {
		return
	}
	var design mdl.Design
	if err := json.Unmarshal([]byte(sysEval.ModelJSON), &design); err != nil || design.Model == nil {
		return
	}

	containerContractFP := make(map[string][]string)
	for _, sc := range sysEval.ServiceContracts {
		if sc != nil && sc.ContainerKey != nil && *sc.ContainerKey != "" {
			containerContractFP[*sc.ContainerKey] = append(containerContractFP[*sc.ContainerKey], jsonFingerprint(sc))
		}
	}
	for k := range containerContractFP {
		slices.Sort(containerContractFP[k])
	}

	edgeLookups := make(map[string][]string)
	for lookupKey, edgeKeys := range sysEval.Bindings.EdgeKeys {
		enriched := enrichEdgeLookupWithCallSnap(lookupKey, sysEval.Structural.Calls)
		for _, edgeKey := range edgeKeys {
			if edgeKey != "" {
				edgeLookups[edgeKey] = append(edgeLookups[edgeKey], enriched)
			}
		}
	}
	for k := range edgeLookups {
		slices.Sort(edgeLookups[k])
	}

	idToKey := make(map[string]string)
	var allRels []*mdl.Relationship
	for _, p := range design.Model.People {
		if p == nil {
			continue
		}
		key := cmp.Or(p.Key, p.ID)
		idToKey[p.ID] = key
		fp := jsonFingerprint(struct {
			Name        string            `json:"name"`
			Description string            `json:"description"`
			Tags        string            `json:"tags"`
			Properties  map[string]string `json:"properties"`
		}{p.Name, p.Description, p.Tags, p.Properties})
		put(studioDiffEntry{
			kind:        "person",
			key:         key,
			title:       p.Name,
			fingerprint: fp,
		})
		allRels = append(allRels, p.Relationships...)
	}
	for _, sys := range design.Model.Systems {
		if sys == nil {
			continue
		}
		sysKey := cmp.Or(sys.Key, sys.ID)
		idToKey[sys.ID] = sysKey
		sysFP := jsonFingerprint(struct {
			Name        string            `json:"name"`
			Description string            `json:"description"`
			Tags        string            `json:"tags"`
			Properties  map[string]string `json:"properties"`
		}{sys.Name, sys.Description, sys.Tags, sys.Properties})
		put(studioDiffEntry{
			kind:        "software_system",
			key:         sysKey,
			title:       sys.Name,
			fingerprint: sysFP,
		})
		allRels = append(allRels, sys.Relationships...)
		for _, cont := range sys.Containers {
			if cont == nil {
				continue
			}
			contKey := cmp.Or(cont.Key, cont.ID)
			idToKey[cont.ID] = contKey
			contFP := jsonFingerprint(struct {
				Name             string            `json:"name"`
				Description      string            `json:"description"`
				Technology       string            `json:"technology"`
				ServiceName      string            `json:"service_name"`
				Tags             string            `json:"tags"`
				Properties       map[string]string `json:"properties"`
				ServiceContracts []string          `json:"service_contracts"`
			}{
				Name:             cont.Name,
				Description:      cont.Description,
				Technology:       cont.Technology,
				ServiceName:      cont.ServiceName,
				Tags:             cont.Tags,
				Properties:       cont.Properties,
				ServiceContracts: containerContractFP[contKey],
			})
			put(studioDiffEntry{
				kind:        "container",
				key:         contKey,
				parentKey:   sysKey,
				title:       cont.Name,
				fingerprint: contFP,
			})
			allRels = append(allRels, cont.Relationships...)
			for _, comp := range cont.Components {
				if comp == nil {
					continue
				}
				compKey := cmp.Or(comp.Key, comp.ID)
				idToKey[comp.ID] = compKey
				compFP := jsonFingerprint(struct {
					Name        string            `json:"name"`
					Description string            `json:"description"`
					Technology  string            `json:"technology"`
					Tags        string            `json:"tags"`
					Properties  map[string]string `json:"properties"`
				}{comp.Name, comp.Description, comp.Technology, comp.Tags, comp.Properties})
				put(studioDiffEntry{
					kind:        "component",
					key:         compKey,
					parentKey:   contKey,
					title:       comp.Name,
					fingerprint: compFP,
				})
				allRels = append(allRels, comp.Relationships...)
			}
		}
	}
	for _, rel := range allRels {
		if rel == nil {
			continue
		}
		edgeKey := cmp.Or(rel.Key, rel.ID)
		if edgeKey == "" {
			continue
		}
		srcKey := cmp.Or(idToKey[rel.SourceID], rel.SourceID)
		dstKey := cmp.Or(idToKey[rel.DestinationID], rel.DestinationID)
		fp := jsonFingerprint(struct {
			SourceKey        string                   `json:"source"`
			DestinationKey   string                   `json:"destination"`
			Description      string                   `json:"description"`
			Tags             string                   `json:"tags"`
			URL              string                   `json:"url"`
			Technology       string                   `json:"technology"`
			InteractionStyle mdl.InteractionStyleKind `json:"interaction_style"`
			Properties       map[string]string        `json:"properties"`
			Transport        string                   `json:"transport"`
			Calls            []string                 `json:"calls"`
			Publishes        []*mdl.StreamTopics      `json:"publishes"`
			Subscribes       []*mdl.StreamTopics      `json:"subscribes"`
			Dispatches       []*mdl.PoolJobs          `json:"dispatches"`
			Processes        []*mdl.PoolJobs          `json:"processes"`
			Bindings         []string                 `json:"bindings"`
		}{
			SourceKey:        srcKey,
			DestinationKey:   dstKey,
			Description:      rel.Description,
			Tags:             rel.Tags,
			URL:              rel.URL,
			Technology:       rel.Technology,
			InteractionStyle: rel.InteractionStyle,
			Properties:       rel.Properties,
			Transport:        rel.Transport,
			Calls:            rel.Calls,
			Publishes:        rel.Publishes,
			Subscribes:       rel.Subscribes,
			Dispatches:       rel.Dispatches,
			Processes:        rel.Processes,
			Bindings:         edgeLookups[edgeKey],
		})
		title := srcKey + " -> " + dstKey
		if desc := strings.TrimSpace(rel.Description); desc != "" {
			title += ": " + desc
		}
		put(studioDiffEntry{
			kind:        "relationship",
			key:         edgeKey,
			title:       title,
			fingerprint: fp,
		})
	}
}
