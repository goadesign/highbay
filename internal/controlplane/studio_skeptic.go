// This file implements Skeptic finding carry-forward, target_key change
// detection across 4-layer SystemEvaluations, and model-family diversity checks
// for System Studio.
package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"goa.design/model/mdl"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// mergeSubmittedSkepticFindings merges newly submitted Skeptic findings onto
// existing findings, validating target_key against beforeTargets when available,
// preserving dismissed_reason and stable finding_NN IDs when (target_key, title)
// matches an earlier finding, skipping out-of-order replays from older
// revisions, and computing stale_target on A -> B carry-forward.
func mergeSubmittedSkepticFindings(
	existing []*genhighbay.SkepticFindingItem,
	submitted []*genhighbay.SkepticFindingInput,
	reviewedRevision string,
	revisionOrder []string,
	beforeTargets, afterTargets map[string]string,
	hasBeforeTargets, isExactLatest bool,
) ([]*genhighbay.SkepticFindingItem, error) {
	if hasBeforeTargets {
		for i, in := range submitted {
			if _, ok := beforeTargets[in.TargetKey]; !ok {
				return nil, fmt.Errorf(
					"findings[%d].target_key %q does not match any Flow, Step, Area, Service, Container, Decision, Stream, Pool, or C4 Relationship in reviewed_revision %q",
					i, in.TargetKey, reviewedRevision,
				)
			}
		}
	}

	out := make([]*genhighbay.SkepticFindingItem, 0, len(existing)+len(submitted))
	byKeyTitle := make(map[[2]string]*genhighbay.SkepticFindingItem, len(existing))
	for _, old := range existing {
		if old == nil {
			continue
		}
		cloned := cloneSingleSkepticFinding(old)
		out = append(out, cloned)
		byKeyTitle[[2]string{cloned.TargetKey, cloned.Title}] = cloned
	}

	nextNum := nextSkepticFindingNumber(out)
	for _, in := range submitted {
		stale := false
		if !isExactLatest {
			beforeFP, okBefore := beforeTargets[in.TargetKey]
			afterFP, okAfter := afterTargets[in.TargetKey]
			stale = !hasBeforeTargets || !okBefore || !okAfter || beforeFP == "" || beforeFP != afterFP
		}
		key := [2]string{in.TargetKey, in.Title}
		if match, ok := byKeyTitle[key]; ok {
			if isOlderRevision(revisionOrder, reviewedRevision, match.ReviewedRevision) {
				continue
			}
			match.Status = in.Status
			match.SkepticView = in.SkepticView
			match.ReviewedRevision = reviewedRevision
			match.StaleTarget = stale
			continue
		}
		id := fmt.Sprintf("finding_%02d", nextNum)
		nextNum++
		item := &genhighbay.SkepticFindingItem{
			ID:               id,
			TargetKey:        in.TargetKey,
			Status:           in.Status,
			Title:            in.Title,
			SkepticView:      in.SkepticView,
			ReviewedRevision: reviewedRevision,
			StaleTarget:      stale,
		}
		out = append(out, item)
		byKeyTitle[key] = item
	}
	return out, nil
}

// recordRevisionOrder appends rev at the end of order after removing any prior
// occurrence so rollbacks (A -> B -> A) accurately order A after B.
func recordRevisionOrder(order []string, rev string) []string {
	if rev == "" {
		return slices.Clone(order)
	}
	out := make([]string, 0, len(order)+1)
	for _, r := range order {
		if r != "" && r != rev {
			out = append(out, r)
		}
	}
	return append(out, rev)
}

// isOlderRevision reports whether candidateRev appeared strictly earlier than
// existingRev in order.
func isOlderRevision(order []string, candidateRev, existingRev string) bool {
	if candidateRev == existingRev {
		return false
	}
	candIdx := slices.Index(order, candidateRev)
	existIdx := slices.Index(order, existingRev)
	return candIdx >= 0 && existIdx >= 0 && candIdx < existIdx
}

// appendSkepticFollowupNotices identifies completed review notes the Architect
// still needs to link to Decisions. The reviewed revision, rather than the
// current draft revision, keeps notices stable when notes carry forward.
func appendSkepticFollowupNotices(
	notices []AssignmentGeneration,
	changeID string,
	findings []*genhighbay.SkepticFindingItem,
) ([]AssignmentGeneration, error) {
	for _, finding := range findings {
		if finding == nil || finding.Status != "needs_decision" || finding.StaleTarget ||
			strings.TrimSpace(derefStr(finding.DismissedReason)) != "" || finding.AddressedByDecisionKey != nil {
			continue
		}
		generation, err := assignmentGeneration(struct{ Change, Revision, Finding string }{
			Change:   changeID,
			Revision: finding.ReviewedRevision,
			Finding:  finding.ID,
		})
		if err != nil {
			return nil, err
		}
		notices = append(notices, AssignmentGeneration{
			Role:       "guide",
			Generation: generation,
			NoticeKind: NoticeSkepticFollowup,
			ChangeID:   changeID,
		})
	}
	return notices, nil
}

// nextSkepticFindingNumber returns 1 plus the highest numeric suffix among
// finding_NN identifiers in findings.
func nextSkepticFindingNumber(findings []*genhighbay.SkepticFindingItem) int {
	maxNum := 0
	for _, f := range findings {
		if f == nil {
			continue
		}
		if numStr, ok := strings.CutPrefix(f.ID, "finding_"); ok {
			if n, err := strconv.Atoi(numStr); err == nil && n > maxNum {
				maxNum = n
			}
		}
	}
	return maxNum + 1
}

// linkSkepticFindingsToDecisions sets AddressedByDecisionKey on each finding
// referenced by a StudioDecisionItem.AddressesFindingID.
func linkSkepticFindingsToDecisions(
	findings []*genhighbay.SkepticFindingItem,
	decisions []*genhighbay.StudioDecisionItem,
) {
	byFindingID := make(map[string]string, len(decisions))
	for _, dec := range decisions {
		if dec != nil && dec.AddressesFindingID != nil && *dec.AddressesFindingID != "" {
			if _, exists := byFindingID[*dec.AddressesFindingID]; !exists {
				byFindingID[*dec.AddressesFindingID] = dec.Key
			}
		}
	}
	for _, f := range findings {
		if f == nil {
			continue
		}
		if decKey, ok := byFindingID[f.ID]; ok {
			k := decKey
			f.AddressedByDecisionKey = &k
		} else {
			f.AddressedByDecisionKey = nil
		}
	}
}

// allTargetFingerprints computes deterministic SHA-256 JSON digests for every
// addressable Flow, Step, Area, Service, Container, Decision, Stream, Pool, and
// C4 Relationship key inside sysEval. When distinct Studio namespaces share a
// bare identifier (for example Flow("intake") alongside Service("intake")),
// allTargetFingerprints hashes their sorted kind-tagged digests together so a
// modification in any namespace sharing that bare key marks earlier findings on
// that key stale rather than letting a later namespace overwrite an earlier one.
func allTargetFingerprints(sysEval *designeval.SystemEvaluation) map[string]string {
	if sysEval == nil {
		return nil
	}
	entries := make(map[string][]string)
	addEntry := func(key, kindTag, digest string) {
		if key == "" || digest == "" {
			return
		}
		entries[key] = append(entries[key], kindTag+":"+digest)
	}
	for _, area := range sysEval.Areas {
		if area != nil && area.Key != "" {
			fp := jsonFingerprint(area)
			addEntry(area.Key, "area", fp)
			addEntry("area:"+area.Key, "area", fp)
		}
	}
	for _, flow := range sysEval.Flows {
		if flow == nil || flow.Key == "" {
			continue
		}
		flowFP := jsonFingerprint(flow)
		addEntry(flow.Key, "flow", flowFP)
		addEntry("flow:"+flow.Key, "flow", flowFP)
		for _, step := range flow.Steps {
			if step == nil || step.Key == "" {
				continue
			}
			fp := jsonFingerprint(step)
			addEntry(step.Key, "step/"+flow.Key, fp)
			addEntry(flow.Key+"/"+step.Key, "step", fp)
			addEntry(flow.Key+"."+step.Key, "step", fp)
		}
	}
	for _, sc := range sysEval.ServiceContracts {
		if sc == nil {
			continue
		}
		fp := jsonFingerprint(sc)
		if sc.ServiceKey != "" {
			addEntry(sc.ServiceKey, "service", fp)
			addEntry("service:"+sc.ServiceKey, "service", fp)
		}
		if sc.ContainerKey != nil && *sc.ContainerKey != "" {
			addEntry(*sc.ContainerKey, "service_container/"+sc.ServiceKey, fp)
		}
	}
	for key, cSnap := range sysEval.Structural.Containers {
		if key != "" {
			fp := jsonFingerprint(cSnap)
			addEntry(key, "container", fp)
			addEntry("container:"+key, "container", fp)
		}
	}
	for _, dec := range sysEval.Decisions {
		if dec != nil && dec.Key != "" {
			fp := jsonFingerprint(dec)
			addEntry(dec.Key, "decision/"+dec.FlowKey, fp)
			if dec.FlowKey != "" {
				addEntry(dec.FlowKey+"/"+dec.Key, "decision", fp)
			}
		}
	}
	for _, stream := range sysEval.PulseStreams {
		if stream != nil && stream.Key != "" {
			fp := jsonFingerprint(stream)
			addEntry(stream.Key, "stream", fp)
			addEntry("stream:"+stream.Key, "stream", fp)
		}
	}
	for _, pool := range sysEval.PulsePools {
		if pool != nil && pool.Key != "" {
			fp := jsonFingerprint(pool)
			addEntry(pool.Key, "pool", fp)
			addEntry("pool:"+pool.Key, "pool", fp)
		}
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
	for edgeKey, lookups := range edgeLookups {
		slices.Sort(lookups)
		fp := jsonFingerprint(lookups)
		addEntry(edgeKey, "edge", fp)
		addEntry("edge:"+edgeKey, "edge", fp)
		addEntry("relationship:"+edgeKey, "edge", fp)
	}
	addModelFingerprints(sysEval.ModelJSON, addEntry)
	out := make(map[string]string, len(entries))
	for key, list := range entries {
		slices.Sort(list)
		out[key] = jsonFingerprint(list)
	}
	return out
}

// enrichEdgeLookupWithCallSnap appends the Structural.Calls transport digest to
// a "call:<caller>-><target>:<op>" Bindings.EdgeKeys lookup string so switching
// an edge's protocol (for example HTTP -> gRPC) alters the edge's digest even
// when caller, target, operation, and edge key stay identical.
func enrichEdgeLookupWithCallSnap(lookupKey string, calls map[string]designeval.CallSnap) string {
	afterCall, ok := strings.CutPrefix(lookupKey, "call:")
	if !ok || len(calls) == 0 {
		return lookupKey
	}
	callerEsc, rest, ok := strings.Cut(afterCall, "->")
	if !ok {
		return lookupKey
	}
	targetEsc, op, ok := strings.Cut(rest, ":")
	if !ok {
		return lookupKey
	}
	snap, exists := calls[callerEsc+"|"+targetEsc+"|"+op]
	if !exists {
		return lookupKey
	}
	return lookupKey + "#" + jsonFingerprint(snap)
}

// addModelFingerprints indexes every C4 Person, SoftwareSystem, Container,
// Component, and Relationship (including pure visual C4 edges absent from
// Bindings.EdgeKeys) from serialized ModelJSON into addEntry.
func addModelFingerprints(modelJSON string, addEntry func(key, kindTag, digest string)) {
	walkC4ModelJSON(
		modelJSON,
		func(kind, key, _, _, _, baseDigest string) {
			switch kind {
			case "person":
				addEntry(key, "c4_person", baseDigest)
				addEntry("person:"+key, "c4_person", baseDigest)
			case "software_system":
				addEntry(key, "c4_system", baseDigest)
				addEntry("system:"+key, "c4_system", baseDigest)
			case "container":
				addEntry(key, "c4_container", baseDigest)
				addEntry("container:"+key, "c4_container", baseDigest)
			case "component":
				addEntry(key, "c4_component", baseDigest)
				addEntry("component:"+key, "c4_component", baseDigest)
			}
		},
		func(edgeKey, rawID, _, _, _, _, baseDigest string) {
			addEntry(edgeKey, "c4_rel", baseDigest)
			addEntry("edge:"+edgeKey, "c4_rel", baseDigest)
			addEntry("relationship:"+edgeKey, "c4_rel", baseDigest)
			if rawID != "" && rawID != edgeKey {
				addEntry(rawID, "c4_rel", baseDigest)
			}
		},
	)
}

// walkC4ModelJSON parses serialized ModelJSON once and invokes onElement for
// each C4 Person, SoftwareSystem, Container, and Component and onRelationship
// for each C4 Relationship with resolved element keys, plain-English summaries,
// and canonical C4 digests.
func walkC4ModelJSON(
	modelJSON string,
	onElement func(kind, key, parentKey, title, summary, baseDigest string),
	onRelationship func(edgeKey, rawID, srcKey, dstKey, description, summary, baseDigest string),
) {
	if strings.TrimSpace(modelJSON) == "" {
		return
	}
	var design mdl.Design
	if err := json.Unmarshal([]byte(modelJSON), &design); err != nil || design.Model == nil {
		return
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
			Location    mdl.LocationKind  `json:"location"`
			Tags        string            `json:"tags"`
			Properties  map[string]string `json:"properties"`
		}{p.Name, p.Description, p.Location, p.Tags, p.Properties})
		if onElement != nil {
			onElement("person", key, "", p.Name, summarizeC4PersonOrSystem(p.Location, p.Description), fp)
		}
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
			Location    mdl.LocationKind  `json:"location"`
			Tags        string            `json:"tags"`
			Properties  map[string]string `json:"properties"`
		}{sys.Name, sys.Description, sys.Location, sys.Tags, sys.Properties})
		if onElement != nil {
			onElement("software_system", sysKey, "", sys.Name, summarizeC4PersonOrSystem(sys.Location, sys.Description), sysFP)
		}
		allRels = append(allRels, sys.Relationships...)
		for _, cont := range sys.Containers {
			if cont == nil {
				continue
			}
			contKey := cmp.Or(cont.Key, cont.ID)
			idToKey[cont.ID] = contKey
			contFP := jsonFingerprint(struct {
				Name        string            `json:"name"`
				Description string            `json:"description"`
				Technology  string            `json:"technology"`
				ServiceName string            `json:"service_name"`
				Tags        string            `json:"tags"`
				Properties  map[string]string `json:"properties"`
			}{cont.Name, cont.Description, cont.Technology, cont.ServiceName, cont.Tags, cont.Properties})
			if onElement != nil {
				onElement("container", contKey, sysKey, cont.Name, summarizeC4ContainerOrComponent(cont.Technology, cont.ServiceName, cont.Description), contFP)
			}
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
				if onElement != nil {
					onElement("component", compKey, contKey, comp.Name, summarizeC4ContainerOrComponent(comp.Technology, "", comp.Description), compFP)
				}
				allRels = append(allRels, comp.Relationships...)
			}
		}
	}
	if onRelationship == nil {
		return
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
		})
		onRelationship(edgeKey, rel.ID, srcKey, dstKey, rel.Description, summarizeC4Relationship(rel), fp)
	}
}

// summarizeC4PersonOrSystem formats location and description for a C4 Person or SoftwareSystem.
func summarizeC4PersonOrSystem(loc mdl.LocationKind, description string) string {
	var parts []string
	if loc == mdl.LocationExternal {
		parts = append(parts, "external")
	}
	if desc := strings.TrimSpace(description); desc != "" {
		parts = append(parts, desc)
	}
	return strings.Join(parts, " · ")
}

// summarizeC4ContainerOrComponent formats technology, bound service, and description.
func summarizeC4ContainerOrComponent(technology, serviceName, description string) string {
	var parts []string
	if tech := strings.TrimSpace(technology); tech != "" {
		parts = append(parts, tech)
	}
	if svc := strings.TrimSpace(serviceName); svc != "" {
		parts = append(parts, "service "+svc)
	}
	if desc := strings.TrimSpace(description); desc != "" {
		parts = append(parts, desc)
	}
	return strings.Join(parts, " · ")
}

// summarizeC4Relationship formats protocol, calls/Pulse operations, and description.
func summarizeC4Relationship(rel *mdl.Relationship) string {
	var parts []string
	if tr := cmp.Or(strings.TrimSpace(rel.Transport), strings.TrimSpace(rel.Technology)); tr != "" {
		parts = append(parts, tr)
	}
	if len(rel.Calls) > 0 {
		parts = append(parts, "calls "+strings.Join(rel.Calls, ", "))
	}
	for _, pub := range rel.Publishes {
		if pub != nil && pub.Stream != "" {
			parts = append(parts, "publishes "+pub.Stream+" ("+strings.Join(pub.Topics, ", ")+")")
		}
	}
	for _, sub := range rel.Subscribes {
		if sub != nil && sub.Stream != "" {
			parts = append(parts, "subscribes "+sub.Stream+" ("+strings.Join(sub.Topics, ", ")+")")
		}
	}
	for _, disp := range rel.Dispatches {
		if disp != nil && disp.Pool != "" {
			parts = append(parts, "dispatches "+disp.Pool+" ("+strings.Join(disp.Jobs, ", ")+")")
		}
	}
	for _, proc := range rel.Processes {
		if proc != nil && proc.Pool != "" {
			parts = append(parts, "processes "+proc.Pool+" ("+strings.Join(proc.Jobs, ", ")+")")
		}
	}
	if desc := strings.TrimSpace(rel.Description); desc != "" {
		parts = append(parts, desc)
	}
	return strings.Join(parts, " · ")
}

// targetKeyChangedOrRemoved reports whether targetKey was modified or removed
// between before and after during A -> B carry-forward.
func targetKeyChangedOrRemoved(before, after *designeval.SystemEvaluation, targetKey string) bool {
	if before == nil || after == nil {
		return true
	}
	beforeMap := allTargetFingerprints(before)
	afterMap := allTargetFingerprints(after)
	beforeFP, okBefore := beforeMap[targetKey]
	afterFP, okAfter := afterMap[targetKey]
	return !okBefore || !okAfter || beforeFP == "" || beforeFP != afterFP
}

// cloneRevisionTargets deep-copies a nested revision -> target_key -> digest map.
func cloneRevisionTargets(in map[string]map[string]string) map[string]map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for rev, targets := range in {
		out[rev] = maps.Clone(targets)
	}
	return out
}

// skepticTriggerChanged reports whether transitioning from before to after
// altered service boundaries, security/Confirmation rules, or Flow structure
// (Plan §3.1 trigger 2).
func skepticTriggerChanged(before, after *designeval.SystemEvaluation) bool {
	if before == nil || after == nil {
		return before != after
	}
	if !reflect.DeepEqual(before.Structural, after.Structural) {
		return true
	}
	if len(before.Flows) != len(after.Flows) {
		return true
	}
	for i := range before.Flows {
		bf, af := before.Flows[i], after.Flows[i]
		if bf == nil || af == nil {
			if bf != af {
				return true
			}
			continue
		}
		if bf.Key != af.Key || bf.Complete != af.Complete ||
			len(bf.Steps) != len(af.Steps) || len(bf.Branches) != len(af.Branches) {
			return true
		}
		for j := range bf.Steps {
			bs, as := bf.Steps[j], af.Steps[j]
			if bs.Key != as.Key || bs.Kind != as.Kind ||
				bs.RequiresConfirmation != as.RequiresConfirmation ||
				!slices.Equal(bs.After, as.After) ||
				derefStr(bs.AreaKey) != derefStr(as.AreaKey) ||
				derefStr(bs.ByAgent) != derefStr(as.ByAgent) {
				return true
			}
		}
	}
	return false
}

// cloneSkepticFindings deep-copies a slice of SkepticFindingItem pointers.
func cloneSkepticFindings(in []*genhighbay.SkepticFindingItem) []*genhighbay.SkepticFindingItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]*genhighbay.SkepticFindingItem, 0, len(in))
	for _, item := range in {
		if item != nil {
			out = append(out, cloneSingleSkepticFinding(item))
		}
	}
	return out
}

// cloneSingleSkepticFinding deep-copies one SkepticFindingItem.
func cloneSingleSkepticFinding(in *genhighbay.SkepticFindingItem) *genhighbay.SkepticFindingItem {
	cp := *in
	if in.AddressedByDecisionKey != nil {
		s := *in.AddressedByDecisionKey
		cp.AddressedByDecisionKey = &s
	}
	if in.DismissedReason != nil {
		s := *in.DismissedReason
		cp.DismissedReason = &s
	}
	return &cp
}

// isCompleteStudioDraft reports whether sysEval represents a complete System
// Studio draft eligible to trigger an independent Skeptic pass (succeeded with
// zero non-exempt diagnostics and, when Flows exist, at least one complete Flow).
func isCompleteStudioDraft(sysEval *designeval.SystemEvaluation) bool {
	if sysEval == nil {
		return false
	}
	if sysEval.Outcome != designeval.OutcomeSucceeded && sysEval.Outcome != designeval.OutcomeSucceededWithDiagnostics {
		return false
	}
	if hasNonExemptStudioDiagnostics(sysEval) {
		return false
	}
	if len(sysEval.Flows) == 0 {
		return true
	}
	for _, flow := range sysEval.Flows {
		if flow != nil && flow.Complete {
			return true
		}
	}
	return false
}

// decisionOptionsFingerprints maps each declared Decision key in sysEval to a
// deterministic digest of its Prompt and Options so seen_revision checks stay
// exact across arbitrary revision chains.
func decisionOptionsFingerprints(sysEval *designeval.SystemEvaluation) map[string]string {
	if sysEval == nil || len(sysEval.Decisions) == 0 {
		return nil
	}
	out := make(map[string]string, len(sysEval.Decisions))
	for _, dec := range sysEval.Decisions {
		if dec == nil || dec.Key == "" {
			continue
		}
		out[dec.Key] = jsonFingerprint(struct {
			Prompt  string                                 `json:"prompt"`
			Options []*genhighbay.StudioDecisionOptionItem `json:"options"`
		}{
			Prompt:  dec.Prompt,
			Options: dec.Options,
		})
	}
	return out
}

// skepticReviewedStatus returns "same_model_family" when guide and skeptic use
// the same coding-agent client family (or only one client family is installed),
// and "reviewed" otherwise.
func (c *ControlPlane) skepticReviewedStatus(ctx context.Context, owner string) string {
	if c.team.Service == nil || c.team.Owner != owner {
		return skepticStatusReviewed
	}
	snap, err := c.team.Service.ReadTeam(ctx)
	if err == nil && snap != nil {
		var guideClient, skepticClient string
		for _, role := range snap.Roles {
			if role == nil || role.Choice == nil {
				continue
			}
			if role.Role == "guide" && guideClient == "" {
				guideClient = role.Choice.Client
			}
			if role.Role == "skeptic" && skepticClient == "" {
				skepticClient = role.Choice.Client
			}
		}
		if guideClient == "" {
			if ch := snap.SavedChoices["guide"]; ch != nil {
				guideClient = ch.Client
			}
		}
		if skepticClient == "" {
			if ch := snap.SavedChoices["skeptic"]; ch != nil {
				skepticClient = ch.Client
			}
		}
		if guideClient != "" && skepticClient != "" {
			if guideClient == skepticClient {
				return skepticStatusSameModelFamily
			}
			return skepticStatusReviewed
		}
	}
	if opts, optErr := c.team.Service.ListAgentOptions(ctx); optErr == nil && len(opts) > 0 {
		families := make(map[string]bool, len(opts))
		for _, o := range opts {
			if o != nil && o.Client != "" {
				families[o.Client] = true
			}
		}
		if len(families) == 1 {
			return skepticStatusSameModelFamily
		}
	}
	return skepticStatusReviewed
}

// triggerSkepticIfReady ensures the project's read-only Skeptic role is started
// whenever changeID holds a complete 4-layer Studio draft awaiting Skeptic
// review, advancing skeptic_status from "pending" to "running" when started and
// to "did_not_run" when launch is unavailable so Agreement stays unblocked with
// a truthful warning.
func (c *ControlPlane) triggerSkepticIfReady(ctx context.Context, owner, changeID string) (*genhighbay.ChangeCardResult, bool) {
	if c.team.Service == nil || c.team.Owner != owner {
		return nil, false
	}
	c.mu.RLock()
	record, exists, err := c.cards.load(changeID)
	c.mu.RUnlock()
	if err != nil || !exists || record.owner != owner {
		return nil, false
	}
	latest := record.latest()
	if latest.skepticStatus != skepticStatusPending || !isCompleteStudioDraft(latest.systemEval) {
		return nil, false
	}
	targetRev := latest.card.RequestRevision

	nextStatus := skepticStatusRunning
	if err := c.team.Service.EnsureSkeptic(ctx); err != nil {
		nextStatus = skepticStatusDidNotRun
	}

	c.mu.Lock()
	current, exists, err := c.cards.load(changeID)
	if err != nil || !exists || current.owner != owner {
		c.mu.Unlock()
		return nil, false
	}
	curLatest := current.latest()
	if curLatest.card.RequestRevision != targetRev || curLatest.skepticStatus != skepticStatusPending {
		c.mu.Unlock()
		return nil, false
	}
	if current.proposed != nil {
		current.proposed.skepticStatus = nextStatus
		current.proposed.card.SkepticStatus = &nextStatus
	} else {
		current.skepticStatus = nextStatus
		current.card.SkepticStatus = &nextStatus
	}
	if err := c.cards.save(current); err != nil {
		c.mu.Unlock()
		return nil, false
	}
	c.mu.Unlock()
	res, err := c.changeResult(ctx, current)
	if err != nil {
		return nil, false
	}
	return res, true
}
