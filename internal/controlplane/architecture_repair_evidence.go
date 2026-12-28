// This file gives the Architect and Skeptic the exact starting gaps behind
// an active separate architecture repair.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// drawingGap records a missing system view, service container, or connection
// from the feature's checked starting Model. The catalog item preserves keys
// that are too long for the initial list.
type drawingGap struct {
	Kind       string `json:"kind"`
	SystemKey  string `json:"system_key"`
	ServiceKey string `json:"service_key,omitempty"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
}

const (
	// architectureRepairEvidenceKind names the same catalog in the brief and
	// in read_design_detail.
	architectureRepairEvidenceKind genhighbay.DesignEvidenceKind = "architecture_repair_gaps"
	// The repair catalog takes the place of the Architect's document index.
	// Its reference list uses the document path budget and the remaining
	// document folder budget leaves room for the proposal and continuation.
	architectureBriefEvidenceBytes = briefDocumentPathBytes
)

// repairDrawingEvidence opens an active repair's first page from the same
// saved evaluation that allowed the person to start the repair. The caller
// holds the workspace and card locks.
func (c *ControlPlane) repairDrawingEvidence(
	ctx context.Context, principal Principal, brief briefRecord,
) (*genhighbay.RepairDrawingEvidence, error) {
	feature, repair, err := c.cards.openArchitectureRepairForBrief(brief)
	if err != nil {
		return nil, err
	}
	if repair == nil {
		if principal.Kind == CallerGuide {
			return nil, genhighbay.MakeUnprocessable(errors.New("This separate architecture repair is closed. Reopen the original feature to see its current step."))
		}
		return nil, nil
	}
	if principal.Kind == CallerGuide {
		target := feature.latest().architectureReview.Target
		if _, err := c.requireArchitectureRepairCheckout(ctx, target, repair.Branch, repair.StartingCommit); err != nil {
			return nil, genhighbay.MakeUnprocessable(err)
		}
	}
	section := architectureRepairEvidence(feature, *repair)
	page, err := designCatalogPage(section, &genhighbay.DesignEvidenceCatalog{Kind: section.kind}, architectureBriefEvidenceBytes)
	if err != nil {
		return nil, err
	}
	return &genhighbay.RepairDrawingEvidence{
		Proposal: &genhighbay.StudioSourceRevision{ChangeID: feature.card.ChangeID, RequestRevision: repair.ProposalRevision},
		Gaps:     page,
	}, nil
}

// savedArchitectureRepairEvidence reauthorizes every page against the active
// repair and exact proposal. A completed or revoked choice cannot be used to
// read its old cursor or item references.
func (c *ControlPlane) savedArchitectureRepairEvidence(
	principal Principal, revision *genhighbay.StudioSourceRevision,
) (designEvidenceSection, error) {
	if principal.Kind != CallerGuide && principal.Kind != CallerSkeptic {
		return designEvidenceSection{}, genhighbay.MakeForbidden(errors.New("Only the project's Architect and Skeptic can read the repair's drawing scope."))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	feature, err := c.ownedCardWorkflow(principal.ID, revision.ChangeID)
	if err != nil {
		return designEvidenceSection{}, err
	}
	repair := feature.openArchitectureRepair()
	if repair == nil || repair.ProposalRevision != revision.RequestRevision {
		return designEvidenceSection{}, genhighbay.MakeConflict(errors.New("This proposal no longer has the active architecture repair for that evidence. Open the current brief."))
	}
	return architectureRepairEvidence(feature, *repair), nil
}

// architectureRepairEvidence enumerates only missing items from the original
// Model. It builds references as a page consumes them and encodes a body only
// for the selected item. A replacement repair has different reference IDs.
func architectureRepairEvidence(feature storedChangeCard, repair savedArchitectureRepair) designEvidenceSection {
	systems := feature.latest().architectureReview.Original.Systems
	section := designEvidenceSection{
		kind:   architectureRepairEvidenceKind,
		target: designDigest(feature.card.ChangeID, repair.ProposalRevision, repair.ChangeID),
	}
	for _, system := range systems {
		if len(system.ContextViewKeys) == 0 {
			section.count++
		}
		for _, service := range system.Services {
			if !service.Shown {
				section.count++
			}
		}
		section.count += len(system.MissingContextConnections) + len(system.MissingServiceConnections)
	}
	section.entries = func(yield func(designEvidenceEntry) bool) {
		for _, system := range systems {
			if len(system.ContextViewKeys) == 0 && !yield(drawingGap{
				Kind: "system_context_view", SystemKey: system.SystemKey,
			}.entry("System context view missing")) {
				return
			}
			for _, service := range system.Services {
				if !service.Shown && !yield(drawingGap{
					Kind: "service_container", SystemKey: system.SystemKey, ServiceKey: service.ServiceKey,
				}.entry("Service container missing: "+service.ServiceKey)) {
					return
				}
			}
			for _, connection := range system.MissingContextConnections {
				if !yield(drawingGap{
					Kind: "system_context_connection", SystemKey: system.SystemKey, From: connection.From, To: connection.To,
				}.entry(fmt.Sprintf("System context connection missing: %s to %s", connection.From, connection.To))) {
					return
				}
			}
			for _, connection := range system.MissingServiceConnections {
				if !yield(drawingGap{
					Kind: "service_connection", SystemKey: system.SystemKey, From: connection.From, To: connection.To,
				}.entry(fmt.Sprintf("Services connection missing: %s to %s", connection.From, connection.To))) {
					return
				}
			}
		}
	}
	return section
}

// entry makes the gap visible with the owning system and preserves full keys
// when the caller opens its item.
func (gap drawingGap) entry(label string) designEvidenceEntry {
	return designEvidenceEntry{
		key: gap.Kind, scope: gap.SystemKey, label: label, format: "json",
		body: func() ([]byte, error) { return json.Marshal(gap) },
	}
}
