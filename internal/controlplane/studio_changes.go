// This file computes deterministic StudioChangeItem diffs between a Change
// Card's evaluated System Studio snapshot and its comparison baseline (either
// the starting repository commit's evaluation or the agreed revision in force
// for a waiting mid-build Proposed Revision) without invoking the Go compiler.
package controlplane

import (
	"cmp"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// studioDiffKey uniquely identifies one comparable Studio item by its
	// domain category, enclosing scope key (when applicable), and item key.
	studioDiffKey struct {
		// kind is one of the 19 StudioChangeItem.Kind values.
		kind string
		// parentKey is the enclosing scope key when applicable, or empty.
		parentKey string
		// key is the item's key within its kind and optional parentKey.
		key string
	}

	// studioDiffEntry holds the identity, display title, and canonical digest of
	// one Studio element, relationship, flow item, decision, contract item, or document.
	studioDiffEntry struct {
		// kind is one of the 19 StudioChangeItem.Kind values.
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
		"decision":        10,
		"example":         11,
		"service":         12,
		"method":          13,
		"agent":           14,
		"tool":            15,
		"client":          16,
		"stream":          17,
		"pool":            18,
		"doc":             19,
	}
)

// populateStudioSnapshotChanges fills ComparedWith, BaseCommit, and Changes on
// res from stored evaluations and design sources without invoking the compiler.
func populateStudioSnapshotChanges(
	res *genhighbay.StudioSnapshotResult,
	record storedChangeCard,
	targetRev storedRevision,
) error {
	if targetRev.systemEval == nil {
		return nil
	}
	if record.proposed != nil &&
		targetRev.card.RequestRevision == record.proposed.card.RequestRevision &&
		record.card.Status == StatusConfirmed &&
		record.systemEval != nil {
		baseDocs, err := studioDocsForEvalOrSource(record.systemEval, record.designSource)
		if err != nil {
			return err
		}
		res.ComparedWith = "confirmed_revision"
		res.Changes = computeStudioChanges(record.systemEval, targetRev.systemEval, baseDocs, res.DesignDocs)
		return nil
	}

	baseEval := targetRev.baselineEval
	baseSrc := targetRev.baselineDesignSource
	baseCommit := targetRev.baselineCommit
	if baseEval == nil && record.baselineEval != nil {
		baseEval = record.baselineEval
		baseSrc = record.baselineDesignSource
		baseCommit = record.baselineCommit
	}
	if baseCommit == "" {
		if targetRev.madeFrom != nil && targetRev.madeFrom.Start.ProjectCommit != "" {
			baseCommit = targetRev.madeFrom.Start.ProjectCommit
		} else if record.madeFrom != nil && record.madeFrom.Start.ProjectCommit != "" {
			baseCommit = record.madeFrom.Start.ProjectCommit
		}
	}
	if baseEval == nil || !commitIDPattern.MatchString(baseCommit) {
		return nil
	}
	baseDocs, err := studioDocsForEvalOrSource(baseEval, baseSrc)
	if err != nil {
		return err
	}
	res.ComparedWith = "base_commit"
	res.BaseCommit = &baseCommit
	res.Changes = computeStudioChanges(baseEval, targetRev.systemEval, baseDocs, res.DesignDocs)
	return nil
}

// studioDocsForEvalOrSource returns normalized StudioDocs from sysEval when
// available, or parses Markdown files directly from designSource otherwise.
func studioDocsForEvalOrSource(
	sysEval *designeval.SystemEvaluation,
	designSource string,
) (*genhighbay.StudioDesignDocsItem, error) {
	if sysEval != nil && sysEval.StudioDocs != nil {
		return normalizeStudioDesignDocs(sysEval.StudioDocs), nil
	}
	decoded, err := decodeDesignSource(designSource)
	if err != nil {
		return nil, err
	}
	return studioDesignDocsFromAuthored(decoded), nil
}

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
// Flows, Decisions, ServiceContracts, Pulse topology, and Design Docs.
func collectStudioDiffEntries(
	sysEval *designeval.SystemEvaluation,
	docs *genhighbay.StudioDesignDocsItem,
) map[studioDiffKey]studioDiffEntry {
	out := make(map[studioDiffKey]studioDiffEntry)
	put := func(entry studioDiffEntry) {
		if entry.kind == "" || entry.key == "" || entry.fingerprint == "" {
			return
		}
		entry.title = cmp.Or(strings.TrimSpace(entry.title), entry.key)
		out[studioDiffKey{kind: entry.kind, parentKey: entry.parentKey, key: entry.key}] = entry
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
				kind:  "flow",
				key:   flow.Key,
				title: flow.Title,
				fingerprint: jsonFingerprint(struct {
					Title       string                             `json:"title"`
					Description *string                            `json:"description,omitempty"`
					Complete    bool                               `json:"complete"`
					Steps       []*genhighbay.StudioFlowStepItem   `json:"steps"`
					Branches    []*genhighbay.StudioFlowBranchItem `json:"branches"`
				}{
					Title:       flow.Title,
					Description: flow.Description,
					Complete:    flow.Complete,
					Steps:       flow.Steps,
					Branches:    flow.Branches,
				}),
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
			for _, dec := range flow.Decisions {
				if dec == nil || dec.Key == "" {
					continue
				}
				put(studioDiffEntry{
					kind:        "decision",
					key:         dec.Key,
					parentKey:   cmp.Or(dec.FlowKey, flow.Key),
					title:       dec.Prompt,
					fingerprint: jsonFingerprint(dec),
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
		for _, dec := range sysEval.Decisions {
			if dec == nil || dec.Key == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "decision",
				key:         dec.Key,
				parentKey:   dec.FlowKey,
				title:       dec.Prompt,
				fingerprint: jsonFingerprint(dec),
			})
		}
		for _, sc := range sysEval.ServiceContracts {
			if sc == nil || sc.ServiceKey == "" {
				continue
			}
			put(studioDiffEntry{
				kind:        "service",
				key:         sc.ServiceKey,
				title:       sc.Title,
				fingerprint: serviceContractDiffFingerprint(sysEval, sc),
			})
			methodsByName := make(map[string][]*genhighbay.StudioMethodSummaryItem)
			var methodNames []string
			for _, m := range sc.Methods {
				if m == nil || m.Name == "" {
					continue
				}
				if _, seen := methodsByName[m.Name]; !seen {
					methodNames = append(methodNames, m.Name)
				}
				methodsByName[m.Name] = append(methodsByName[m.Name], m)
			}
			for _, name := range methodNames {
				exposures := slices.Clone(methodsByName[name])
				slices.SortFunc(exposures, func(a, b *genhighbay.StudioMethodSummaryItem) int {
					if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
						return c
					}
					if c := cmp.Compare(derefStr(a.PayloadSummary), derefStr(b.PayloadSummary)); c != 0 {
						return c
					}
					if c := cmp.Compare(derefStr(a.ResultSummary), derefStr(b.ResultSummary)); c != 0 {
						return c
					}
					return cmp.Compare(derefStr(a.Description), derefStr(b.Description))
				})
				put(studioDiffEntry{
					kind:      "method",
					key:       name,
					parentKey: sc.ServiceKey,
					title:     name,
					fingerprint: jsonFingerprint(struct {
						Exposures   []*genhighbay.StudioMethodSummaryItem `json:"exposures"`
						Declaration string                                `json:"declaration,omitempty"`
					}{
						Exposures:   exposures,
						Declaration: sysEval.Declarations["Service:"+sc.ServiceKey+"/Method:"+name],
					}),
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
			topicTypes := make(map[string]string, len(st.Topics))
			for topic, typeName := range st.Topics {
				if decl := sysEval.Declarations["Type:"+typeName]; decl != "" {
					topicTypes[topic] = decl
				}
			}
			put(studioDiffEntry{
				kind:  "stream",
				key:   st.Key,
				title: st.Key,
				fingerprint: jsonFingerprint(struct {
					Stream     *genhighbay.StudioPulseStreamItem `json:"stream"`
					TopicTypes map[string]string                 `json:"topic_types,omitempty"`
				}{
					Stream:     st,
					TopicTypes: topicTypes,
				}),
			})
		}
		for _, pl := range sysEval.PulsePools {
			if pl == nil || pl.Key == "" {
				continue
			}
			jobTypes := make(map[string]string, len(pl.Jobs))
			for job, typeName := range pl.Jobs {
				if decl := sysEval.Declarations["Type:"+typeName]; decl != "" {
					jobTypes[job] = decl
				}
			}
			put(studioDiffEntry{
				kind:  "pool",
				key:   pl.Key,
				title: pl.Key,
				fingerprint: jsonFingerprint(struct {
					Pool     *genhighbay.StudioPulsePoolItem `json:"pool"`
					JobTypes map[string]string               `json:"job_types,omitempty"`
				}{
					Pool:     pl,
					JobTypes: jobTypes,
				}),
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

// serviceContractDiffFingerprint hashes sc together with its compiler-evaluated
// Goa service, method, and Pulse payload declarations so payload/result field
// type or validation edits mark the service and its C4 container changed.
func serviceContractDiffFingerprint(
	sysEval *designeval.SystemEvaluation,
	sc *genhighbay.StudioServiceContractItem,
) string {
	decls := make(map[string]string)
	if sysEval != nil && len(sysEval.Declarations) > 0 {
		prefix := "Service:" + sc.ServiceKey
		if svcDecl := sysEval.Declarations[prefix]; svcDecl != "" {
			decls[prefix] = svcDecl
		}
		methodPrefix := prefix + "/Method:"
		for k, v := range sysEval.Declarations {
			if strings.HasPrefix(k, methodPrefix) && v != "" {
				decls[k] = v
			}
		}
		streamsByKey := make(map[string]*genhighbay.StudioPulseStreamItem, len(sysEval.PulseStreams))
		for _, st := range sysEval.PulseStreams {
			if st != nil && st.Key != "" {
				streamsByKey[st.Key] = st
			}
		}
		for _, list := range [][]*genhighbay.StudioFlowStreamEventItem{sc.Publishes, sc.Subscribes} {
			for _, ev := range list {
				if ev == nil {
					continue
				}
				if st := streamsByKey[ev.StreamKey]; st != nil {
					if typeName := st.Topics[ev.Topic]; typeName != "" {
						typeKey := "Type:" + typeName
						if decl := sysEval.Declarations[typeKey]; decl != "" {
							decls[typeKey] = decl
						}
					}
				}
			}
		}
		poolsByKey := make(map[string]*genhighbay.StudioPulsePoolItem, len(sysEval.PulsePools))
		for _, pl := range sysEval.PulsePools {
			if pl != nil && pl.Key != "" {
				poolsByKey[pl.Key] = pl
			}
		}
		for _, list := range [][]*genhighbay.StudioFlowPoolJobItem{sc.Dispatches, sc.Processes} {
			for _, job := range list {
				if job == nil {
					continue
				}
				if pl := poolsByKey[job.PoolKey]; pl != nil {
					if typeName := pl.Jobs[job.JobType]; typeName != "" {
						typeKey := "Type:" + typeName
						if decl := sysEval.Declarations[typeKey]; decl != "" {
							decls[typeKey] = decl
						}
					}
				}
			}
		}
	}
	return jsonFingerprint(struct {
		Contract     *genhighbay.StudioServiceContractItem `json:"contract"`
		Declarations map[string]string                     `json:"declarations,omitempty"`
	}{
		Contract:     sc,
		Declarations: decls,
	})
}

// collectC4ModelDiffEntries extracts C4 People, SoftwareSystems, Containers
// (enriched with Structural.Containers and bound ServiceContract digests),
// Components, and Relationships from ModelJSON via walkC4ModelJSON.
func collectC4ModelDiffEntries(
	sysEval *designeval.SystemEvaluation,
	put func(studioDiffEntry),
) {
	if sysEval == nil || strings.TrimSpace(sysEval.ModelJSON) == "" {
		return
	}
	containerContractFP := make(map[string][]string)
	for _, sc := range sysEval.ServiceContracts {
		if sc != nil && sc.ContainerKey != nil && *sc.ContainerKey != "" {
			containerContractFP[*sc.ContainerKey] = append(
				containerContractFP[*sc.ContainerKey],
				serviceContractDiffFingerprint(sysEval, sc),
			)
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

	walkC4ModelJSON(
		sysEval.ModelJSON,
		func(kind, key, parentKey, title, baseDigest string) {
			fp := baseDigest
			if kind == "container" {
				var structuralFP string
				if snap, ok := sysEval.Structural.Containers[key]; ok {
					structuralFP = snap.Fingerprint
				}
				fp = jsonFingerprint(struct {
					BaseDigest            string   `json:"base_digest"`
					StructuralFingerprint string   `json:"structural_fingerprint,omitempty"`
					ServiceContracts      []string `json:"service_contracts,omitempty"`
				}{
					BaseDigest:            baseDigest,
					StructuralFingerprint: structuralFP,
					ServiceContracts:      containerContractFP[key],
				})
			}
			put(studioDiffEntry{
				kind:        kind,
				key:         key,
				parentKey:   parentKey,
				title:       title,
				fingerprint: fp,
			})
		},
		func(edgeKey, _, srcKey, dstKey, description, baseDigest string) {
			title := srcKey + " -> " + dstKey
			if desc := strings.TrimSpace(description); desc != "" {
				title += ": " + desc
			}
			fp := jsonFingerprint(struct {
				BaseDigest string   `json:"base_digest"`
				Bindings   []string `json:"bindings,omitempty"`
			}{
				BaseDigest: baseDigest,
				Bindings:   edgeLookups[edgeKey],
			})
			put(studioDiffEntry{
				kind:        "relationship",
				key:         edgeKey,
				title:       title,
				fingerprint: fp,
			})
		},
	)
}
