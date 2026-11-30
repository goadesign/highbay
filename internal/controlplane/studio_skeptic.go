// This file implements Skeptic finding carry-forward, target_key change
// detection across 4-layer SystemEvaluations, and model-family diversity checks
// for System Studio.
package controlplane

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// mergeSubmittedSkepticFindings merges newly submitted Skeptic findings onto
// existing findings, preserving dismissed_reason and stable finding_NN IDs when
// (target_key, title) matches an earlier finding and computing stale_target on
// A -> B carry-forward.
func mergeSubmittedSkepticFindings(
	existing []*genhighbay.SkepticFindingItem,
	submitted []*genhighbay.SkepticFindingInput,
	reviewedRevision string,
	reviewedEval, latestEval *designeval.SystemEvaluation,
	isExactLatest bool,
) []*genhighbay.SkepticFindingItem {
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
			stale = targetKeyChangedOrRemoved(reviewedEval, latestEval, in.TargetKey)
		}
		key := [2]string{in.TargetKey, in.Title}
		if match, ok := byKeyTitle[key]; ok {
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
	return out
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

// targetKeyChangedOrRemoved reports whether targetKey was modified or removed
// between before and after during A -> B carry-forward.
func targetKeyChangedOrRemoved(before, after *designeval.SystemEvaluation, targetKey string) bool {
	if after == nil {
		return false
	}
	afterFP, inAfter := targetFingerprintInSystemEval(after, targetKey)
	if !inAfter {
		return true
	}
	if before == nil {
		return false
	}
	beforeFP, inBefore := targetFingerprintInSystemEval(before, targetKey)
	if !inBefore {
		return false
	}
	return beforeFP != afterFP
}

// targetFingerprintInSystemEval computes a deterministic JSON digest for a
// Flow, Step, Area, Service/Container, Decision, or C4 Relationship key inside sysEval.
func targetFingerprintInSystemEval(sysEval *designeval.SystemEvaluation, targetKey string) (string, bool) {
	if sysEval == nil || targetKey == "" {
		return "", false
	}
	for _, area := range sysEval.Areas {
		if area != nil && area.Key == targetKey {
			return jsonFingerprint(area), true
		}
	}
	for _, flow := range sysEval.Flows {
		if flow == nil {
			continue
		}
		if flow.Key == targetKey {
			return jsonFingerprint(flow), true
		}
		for _, step := range flow.Steps {
			if step != nil && (step.Key == targetKey || flow.Key+"."+step.Key == targetKey) {
				return jsonFingerprint(step), true
			}
		}
	}
	for _, sc := range sysEval.ServiceContracts {
		if sc == nil {
			continue
		}
		if sc.ServiceKey == targetKey || (sc.ContainerKey != nil && *sc.ContainerKey == targetKey) {
			return jsonFingerprint(sc), true
		}
	}
	if cSnap, ok := sysEval.Structural.Containers[targetKey]; ok {
		return jsonFingerprint(cSnap), true
	}
	for _, dec := range sysEval.Decisions {
		if dec != nil && dec.Key == targetKey {
			return jsonFingerprint(dec), true
		}
	}
	for _, stream := range sysEval.PulseStreams {
		if stream != nil && stream.Key == targetKey {
			return jsonFingerprint(stream), true
		}
	}
	for _, pool := range sysEval.PulsePools {
		if pool != nil && pool.Key == targetKey {
			return jsonFingerprint(pool), true
		}
	}
	for lookupKey, edgeKey := range sysEval.Bindings.EdgeKeys {
		if edgeKey == targetKey {
			return lookupKey + ":" + edgeKey, true
		}
	}
	return "", false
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
		if ch := snap.SavedChoices["guide"]; ch != nil {
			guideClient = ch.Client
		}
		if ch := snap.SavedChoices["skeptic"]; ch != nil {
			skepticClient = ch.Client
		}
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
