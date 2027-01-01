// This file implements Skeptic finding carry-forward, target_key change
// detection across 4-layer SystemEvaluations, and model-family diversity checks
// for System Studio.
package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/codes"
	"goa.design/model/mdl"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// appendSkepticFindings records new observations without changing existing
// evidence. Target keys must have been present in the proposal that was read.
func appendSkepticFindings(
	findings []*genhighbay.SkepticFinding,
	review *genhighbay.SubmitDesignReviewPayload,
	reviewedTargets, latestTargets map[string]string,
	latest bool,
) ([]*genhighbay.SkepticFinding, error) {
	for _, observation := range review.Findings {
		reviewedTarget, found := reviewedTargets[observation.TargetKey]
		if !found {
			return nil, fmt.Errorf("target %q is absent from reviewed revision %q", observation.TargetKey, review.ReviewedRevision)
		}
		findings = append(findings, &genhighbay.SkepticFinding{
			ID:               "finding_" + strings.ToLower(rand.Text()),
			TargetKey:        observation.TargetKey,
			Kind:             observation.Kind,
			Title:            observation.Title,
			SkepticView:      observation.SkepticView,
			ReviewedRevision: review.ReviewedRevision,
			StaleTarget:      !latest && reviewedTarget != latestTargets[observation.TargetKey],
			Rechecks:         []*genhighbay.SkepticRecheck{},
		})
	}
	return findings, nil
}

// applySkepticRechecks records a result for each open defect assigned on the
// current proposal. It operates on the proposal's private write copy.
func (record storedChangeCard) applySkepticRechecks(
	revision storedRevision, findings []*genhighbay.SkepticFinding, review *genhighbay.SubmitDesignReviewPayload,
) error {
	open := make(map[string]*genhighbay.SkepticFinding)
	for i, observed := range record.skepticFindingsOnRevision(revision, revision.skepticFindings) {
		if openDefect(observed) {
			open[observed.ID] = findings[i]
		}
	}
	if len(review.Rechecks) != len(open) {
		return fmt.Errorf("this proposal needs %d defect recheck results, received %d", len(open), len(review.Rechecks))
	}
	for _, result := range review.Rechecks {
		finding := open[result.FindingID]
		if finding == nil {
			return fmt.Errorf("defect %q is not awaiting a recheck on this proposal", result.FindingID)
		}
		delete(open, result.FindingID)
		finding.Rechecks = append(finding.Rechecks, &genhighbay.SkepticRecheck{
			ReviewedRevision: review.ReviewedRevision,
			ReviewID:         &review.ReviewID,
			Outcome:          result.Outcome,
			Observation:      result.Observation,
		})
	}
	return nil
}

// openDefect reports whether the latest applicable verdict confirms a repair.
func openDefect(finding *genhighbay.SkepticFinding) bool {
	last := len(finding.Rechecks) - 1
	return finding.Kind == "defect" && (last < 0 || finding.Rechecks[last].Outcome != "passed")
}

// agreedVersions lists the saved versions through the revision in force. Each
// appears there once. Versions after it belong to the waiting proposal. It is
// empty when neither the agreed revision nor one before it has a system design.
func (record storedChangeCard) agreedVersions() []string {
	position := slices.Index(record.revisionOrder, record.card.RequestRevision)
	return slices.Clip(record.revisionOrder[:position+1])
}

// versionsThrough lists the saved versions ending with the named revision, or
// none when the change no longer keeps it. The latest design uses its newest
// position because a proposal can repeat a version saved before the agreement.
func (record storedChangeCard) versionsThrough(revision string) []string {
	order := record.revisionOrder
	if len(order) != 0 && order[len(order)-1] == revision {
		return order
	}
	return order[:slices.Index(order, revision)+1]
}

// recordRevisionOrder appends rev and keeps only the newest place of each
// version, so rollbacks (A -> B -> A) accurately order A after B. Agreement uses
// it to join a proposal that repeated earlier versions to the agreed order.
func recordRevisionOrder(order []string, rev string) []string {
	out := make([]string, 0, len(order)+1)
	seen := make(map[string]bool, len(order)+1)
	for _, version := range slices.Backward(append(slices.Clip(order), rev)) {
		if version != "" && !seen[version] {
			seen[version] = true
			out = append(out, version)
		}
	}
	slices.Reverse(out)
	return out
}

// skepticFindingNeedsFollowup reports whether finding still requires the
// Architect to repair an open defect or link a Decision.
func skepticFindingNeedsFollowup(finding *genhighbay.SkepticFinding) bool {
	if finding == nil {
		return false
	}
	needsLink := finding.Kind == "needs_decision" && !finding.StaleTarget &&
		finding.AddressedByDecisionKey == nil
	return openDefect(finding) || needsLink
}

// skepticFollowupFindings selects the findings the Architect can act on now.
// A successor can carry a finding while its new review is still owed.
func (record storedChangeCard) skepticFollowupFindings() []*genhighbay.SkepticFinding {
	latest := record.latest()
	findingsOnLatest := record.skepticFindingsOnRevision(latest, latest.skepticFindings)
	if record.proposed != nil || record.card.Status == StatusNeedsConfirmation {
		return findingsOnLatest
	}
	var defects []*genhighbay.SkepticFinding
	for _, findings := range [][]*genhighbay.SkepticFinding{findingsOnLatest, record.deferredSkepticFindings} {
		for _, finding := range findings {
			if finding.Kind == "defect" {
				defects = append(defects, finding)
			}
		}
	}
	return uniqueSkepticFindings(append(defects, record.earlyAgreementReview.Findings...))
}

// appendSkepticFollowupNotices identifies defects to repair and findings that
// need the Architect to link a Decision. The original observation or most
// recent failed recheck identifies the work across proposal changes.
func appendSkepticFollowupNotices(
	notices []AssignmentGeneration,
	changeID string,
	findings []*genhighbay.SkepticFinding,
) ([]AssignmentGeneration, error) {
	for _, finding := range findings {
		if !skepticFindingNeedsFollowup(finding) {
			continue
		}
		revision := finding.ReviewedRevision
		var reviewID string
		if len(finding.Rechecks) > 0 {
			latest := finding.Rechecks[len(finding.Rechecks)-1]
			revision = latest.ReviewedRevision
			if latest.ReviewID != nil {
				reviewID = string(*latest.ReviewID)
			}
		}
		generation, err := assignmentGeneration(struct {
			Change, Revision, Finding string
			Review                    string `json:",omitempty"`
		}{
			Change:   changeID,
			Revision: revision,
			Finding:  finding.ID,
			Review:   reviewID,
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

// linkSkepticFindingsToDecisions sets AddressedByDecisionKey on each finding
// referenced by a StudioDecision.AddressesFindingID.
func linkSkepticFindingsToDecisions(
	findings []*genhighbay.SkepticFinding,
	decisions []*genhighbay.StudioDecision,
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
		f.AddressedByDecisionKey = nil
		if decKey, ok := byFindingID[f.ID]; ok && f.Kind == "needs_decision" {
			k := decKey
			f.AddressedByDecisionKey = &k
		}
	}
}

// validateSkepticFindingLinks stops a reviewed defect or dissent from being
// turned into a user Decision when the Architect saves a revised proposal.
func validateSkepticFindingLinks(
	findings []*genhighbay.SkepticFinding, eval *designeval.SystemEvaluation,
) error {
	if eval == nil || len(findings) == 0 {
		return nil
	}
	kinds := make(map[string]genhighbay.SkepticFindingKind, len(findings))
	for _, finding := range findings {
		kinds[finding.ID] = finding.Kind
	}
	for _, decision := range eval.Decisions {
		kind, known := kinds[derefStr(decision.AddressesFindingID)]
		if known && kind != "needs_decision" {
			return fmt.Errorf("decision %q links to a %s finding; only needs_decision findings accept a user answer", decision.Key, kind)
		}
	}
	return nil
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
			fp := jsonFingerprint(decisionWithoutFindingLink(dec))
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

// cloneSkepticFindings deep-copies a slice of SkepticFinding pointers.
func cloneSkepticFindings(in []*genhighbay.SkepticFinding) []*genhighbay.SkepticFinding {
	if len(in) == 0 {
		return nil
	}
	out := make([]*genhighbay.SkepticFinding, 0, len(in))
	for _, item := range in {
		if item != nil {
			out = append(out, cloneSingleSkepticFinding(item))
		}
	}
	return out
}

// cloneSingleSkepticFinding deep-copies one SkepticFinding.
func cloneSingleSkepticFinding(in *genhighbay.SkepticFinding) *genhighbay.SkepticFinding {
	cp := *in
	cp.Rechecks = make([]*genhighbay.SkepticRecheck, 0, len(in.Rechecks))
	for _, r := range in.Rechecks {
		check := *r
		cp.Rechecks = append(cp.Rechecks, &check)
	}
	if in.KeptAsDesigned != nil {
		reason := *in.KeptAsDesigned
		cp.KeptAsDesigned = &reason
	}
	if in.AddressedByDecisionKey != nil {
		s := *in.AddressedByDecisionKey
		cp.AddressedByDecisionKey = &s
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
	return studioEvaluationReviewable(sysEval.Outcome, sysEval.Flows, sysEval.Diagnostics)
}

// studioEvaluationReviewable applies the Skeptic's design checks to the
// diagnostics selected by its caller. Stored evaluation validation uses the
// full list, and proposal readers use Agreement's current comparison.
func studioEvaluationReviewable(
	outcome string, flows []*genhighbay.StudioFlow, diagnostics []*genhighbay.StudioDesignDiagnostic,
) bool {
	if outcome != designeval.OutcomeSucceeded && outcome != designeval.OutcomeSucceededWithDiagnostics {
		return false
	}
	if len(diagnostics) > 0 {
		unfinishedFlows := uniqueUnfinishedFlowKeys(flows)
		for _, diagnostic := range diagnostics {
			if diagnostic != nil && !isExemptUnfinishedFlowDiagnostic(diagnostic, unfinishedFlows) {
				return false
			}
		}
	}
	if len(flows) == 0 {
		return true
	}
	return slices.ContainsFunc(flows, func(flow *genhighbay.StudioFlow) bool {
		return flow != nil && flow.Complete
	})
}

// reviewableForSkeptic honors the review scheduled for this exact revision.
// Older complete designs can have an evaluation without a recorded pass.
func (rev storedRevision) reviewableForSkeptic() bool {
	return rev.skepticPass.DraftSeq != 0 || rev.evaluation.reviewable(rev.systemEval)
}

// owesSkepticReview reports whether the open design lacks a proved report of
// its current pass. A confirmed revision has its own recorded Agreement.
func (rev storedRevision) owesSkepticReview() bool {
	if rev.card == nil || rev.card.Status != StatusNeedsConfirmation || !rev.reviewableForSkeptic() {
		return false
	}
	return rev.skepticPass.ReviewID == "" || rev.skepticPass.ReportDigest == ""
}

// attemptedReviewID identifies an exact owed review whose launch has resolved.
// Pending launches and incomplete proposals do not offer recovery.
func (rev storedRevision) attemptedReviewID() *genhighbay.ReviewID {
	if (rev.skepticStatus != skepticStatusDidNotRun && rev.skepticStatus != skepticStatusRunning) ||
		!rev.owesSkepticReview() || rev.skepticPass.ReviewID == "" {
		return nil
	}
	return new(genhighbay.ReviewID(rev.skepticPass.ReviewID))
}

// reviewRecovery offers a retry after a confirmed stop or before a reviewer
// has registered. A registered reviewer observed to be unconfirmed needs a
// connection check; a subscribed, joining, or unobservable reviewer asks for
// no intervention.
func reviewRecovery(reviewID *genhighbay.ReviewID, team *genhighbay.TeamSnapshot) *genhighbay.ReviewRecovery {
	if reviewID == nil || team == nil {
		return nil
	}
	for _, role := range team.Roles {
		if role == nil || role.Role != "skeptic" {
			continue
		}
		if role.Availability == "stopped" {
			break
		}
		if role.ReviewDelivery != nil && *role.ReviewDelivery == "unconfirmed" {
			return &genhighbay.ReviewRecovery{
				Action: genhighbay.NewReviewRecoveryActionReconnect(&genhighbay.ReviewerConnection{}),
			}
		}
		return nil
	}
	return &genhighbay.ReviewRecovery{
		Action: genhighbay.NewReviewRecoveryActionRetry(&genhighbay.OwedProposalReview{ReviewID: *reviewID}),
	}
}

// newSkepticPass allocates the durable identity of a review before the card publishes it.
func newSkepticPass(draftSeq uint64) savedSkepticPass {
	return savedSkepticPass{ReviewID: "review_" + strings.ToLower(rand.Text()), DraftSeq: draftSeq}
}

// recoverSkepticPasses binds legacy work before the supervisor can advertise it.
// Older unconfirmed approvals lack proof of the current review inputs, so they
// owe a new review. Earlier findings and the agreed revision are preserved.
func (c *ControlPlane) recoverSkepticPasses() ([]skepticOwedWork, error) {
	records, _, err := c.cards.scan()
	if err != nil {
		return nil, err
	}
	records = slices.DeleteFunc(records, func(record storedChangeCard) bool { return record.owner != c.team.Owner })
	var failures []error
	for i, record := range records {
		latest := record.latest()
		needsPass := latest.owesSkepticReview() && latest.skepticPass.ReviewID == ""
		waived := &record.earlyAgreementReview
		needsWaiver := waived.ProposalRevision != "" && waived.ReviewID == ""
		if !needsPass && !needsWaiver {
			continue
		}
		if needsPass {
			// Keep the scanned record intact until the new identity is saved.
			card := *latest.card
			if record.proposed == nil {
				record.card = &card
			} else {
				latest.card = &card
				record.proposed = &latest
			}
			record.setProposalReview(skepticStatusPending, newSkepticPass(latest.draftSeq))
		}
		if needsWaiver {
			record.earlyAgreementReview = record.identifiedActiveWaiver()
		}
		if err := c.cards.saveAt(record, record.savedAt); err != nil {
			failures = append(failures, err)
			continue
		}
		records[i] = record
	}
	queue, err := deriveSkepticOwed(records, c.loadSkepticOpenBuild)
	if slices.ContainsFunc(queue.work, func(work skepticOwedWork) bool { return !work.requiresOpenBuild }) {
		// Independent reviews can make the Skeptic available. Archived
		// waivers that depend on an open build have no launch status to save.
		independent := slices.DeleteFunc(queue.work, func(work skepticOwedWork) bool { return work.requiresOpenBuild })
		return independent, errors.Join(append(failures, err)...)
	}
	if err != nil {
		return nil, errors.Join(append(failures, err)...)
	}
	var observed skepticBuildObservation
	if queue.build != nil {
		observed, err = c.observeSkepticBuild(c.serverCtx, c.team.Owner, queue.build)
		if err != nil {
			return nil, errors.Join(append(failures, err)...)
		}
	}
	if queue.snapshot(observed).owed == nil {
		return nil, errors.Join(failures...)
	}
	return queue.work, errors.Join(failures...)
}

// applySkepticTransition records the review owed for the saved revision.
// It compares the effective design after Decision validation and restoration.
func (c *ControlPlane) applySkepticTransition(ctx context.Context, prior storedRevision, next *storedRevision, reviewable bool) {
	var reuse bool
	if reviewable && prior.skepticPass.ReviewID != "" && prior.card.Status == StatusNeedsConfirmation {
		ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.compare_review_inputs")
		var err error
		reuse, err = c.cards.sameSkepticInputs(ctx, prior, *next)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "compare the saved review inputs")
		}
		span.End()
	}
	switch {
	case !reviewable:
		next.skepticStatus = skepticStatusDidNotRun
	case reuse:
		next.skepticStatus = prior.skepticStatus
		next.skepticPass = prior.skepticPass
	default:
		next.skepticStatus = skepticStatusPending
		next.skepticPass = newSkepticPass(next.draftSeq)
	}
	next.card.SkepticStatus = new(next.skepticStatus)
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
			if role == nil {
				continue
			}
			var client string
			if role.Launched != nil {
				client = role.Launched.Client
			} else if role.AttachedClient != nil {
				client = *role.AttachedClient
			} else if role.Choice != nil {
				client = role.Choice.Client
			}
			if role.Role == "guide" && guideClient == "" {
				guideClient = client
			}
			if role.Role == "skeptic" && skepticClient == "" {
				skepticClient = client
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
	if clients, err := c.team.Service.ListInstalledAgentClients(ctx); err == nil && len(clients) == 1 {
		return skepticStatusSameModelFamily
	}
	return skepticStatusReviewed
}
