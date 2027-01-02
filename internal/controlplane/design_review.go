// This file implements bounded evidence reads for coding agents reviewing designs.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strconv"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// designEvidencePageBytes bounds text and catalog JSON before MCP encoding.
// JSON escapes expand by at most six bytes per input byte. The legacy MCP
// response can also include the structured result encoded once more as text.
const designEvidencePageBytes = 16 << 10

// designEvidenceSection indexes one collection and encodes only a selected item.
type designEvidenceSection struct {
	kind    genhighbay.DesignEvidenceKind
	target  string
	count   int
	entries iter.Seq[designEvidenceEntry]
}

// designEvidenceEntry holds display metadata and the encoder for one domain item.
type designEvidenceEntry struct {
	key, scope, label string
	verification      *string
	exampleCount      *int
	format            string
	body              func() ([]byte, error)
}

// designEvidenceRecord preserves the complete identity alongside its selected
// value, including paths and scopes that did not fit in a catalog page.
type designEvidenceRecord struct {
	Key   string          `json:"key,omitempty"`
	Scope string          `json:"scope,omitempty"`
	Value json.RawMessage `json:"value"`
}

// GetDesignOverview returns the exact revision and indexes the design evidence
// an Architect, Skeptic or Builder needs to decide what to open first.
func (c *ControlPlane) GetDesignOverview(
	ctx context.Context, p *genhighbay.GetDesignOverviewPayload,
) (*genhighbay.DesignOverview, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if p != nil && p.ReviewID != nil && (principal.Kind != CallerSkeptic || p.ChangeID == nil || p.RequestRevision == nil) {
		return nil, genhighbay.MakeUnprocessable(errors.New("an assigned review requires the Skeptic session and its exact proposal revision"))
	}
	var design *studioDesign
	var err error
	switch {
	case p == nil || p.ChangeID == nil && p.RequestRevision == nil:
		design, err = c.studioRepositoryHeadSnapshot(ctx, principal, nil)
	case p.ChangeID == nil:
		return nil, genhighbay.MakeUnprocessable(errors.New("reading request_revision requires change_id"))
	default:
		design, err = c.studioChangeCardSnapshot(ctx, principal, &genhighbay.GetStudioSnapshotPayload{
			ChangeID: p.ChangeID, RequestRevision: p.RequestRevision,
		}, p.ReviewID)
	}
	if err != nil {
		return nil, err
	}
	snapshot := design.snapshot
	result := &genhighbay.DesignOverview{
		ChangeID: snapshot.ChangeID, RequestRevision: snapshot.RequestRevision,
		SubjectKind: snapshot.SubjectKind, RefreshState: snapshot.RefreshState,
		SkepticStatus: snapshot.SkepticStatus, ComparedWith: snapshot.ComparedWith,
		Stale: snapshot.Stale, HeadVerified: snapshot.HeadVerified,
	}
	if p != nil {
		result.ReviewID = p.ReviewID
	}
	if snapshot.HeadCommit != nil {
		commit := genhighbay.RepositoryCommit(*snapshot.HeadCommit)
		result.HeadCommit = &commit
	}
	if snapshot.BaseCommit != nil {
		commit := genhighbay.RepositoryCommit(*snapshot.BaseCommit)
		result.BaseCommit = &commit
	}
	if snapshot.Agreement != nil {
		result.AgreementState = &snapshot.Agreement.State
	}
	result.Sections, result.Evidence, err = summarizeDesignEvidence(
		studioDesignEvidence(design), "flows", "changes", "agreement_blockers", "diagnostics",
		"decisions", "decision_answers", "findings", "documents", "verification_plan", "unused_tools",
	)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// GetArchitectureOverview preserves the saved-only Checkpoint 2 checks and
// returns references to evaluated architecture evidence without its schema bodies.
func (c *ControlPlane) GetArchitectureOverview(
	ctx context.Context, p *genhighbay.PreviewArchitecturePayload,
) (*genhighbay.ArchitectureOverview, error) {
	preview, err := c.PreviewArchitecture(ctx, p)
	if err != nil {
		return nil, err
	}
	sections := bindDesignEvidence(architectureEvidence(savedArchitecture{
		DesignDigest: preview.DesignDigest, SystemName: preview.SystemName,
		Containers: preview.Containers, Edges: preview.Edges,
		AgentPolicies: preview.AgentPolicies, Tools: preview.Tools,
	}), preview.ChangeID, preview.RequestRevision, "")
	counts, evidence, err := summarizeDesignEvidence(
		sections, "architecture_summary", "containers", "relationships", "agent_policies", "agent_tools",
	)
	if err != nil {
		return nil, err
	}
	return &genhighbay.ArchitectureOverview{
		ChangeID: preview.ChangeID, RequestRevision: preview.RequestRevision,
		DesignDigest: preview.DesignDigest, Sections: counts, Evidence: evidence,
	}, nil
}

// ReadDesignDetail reauthorizes the exact design on every read. A changed
// catalog or item invalidates its continuation instead of changing its meaning.
func (c *ControlPlane) ReadDesignDetail(
	ctx context.Context, p *genhighbay.DesignEvidenceQuery,
) (*genhighbay.DesignEvidenceResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	catalog, browse := p.Selection.AsCatalog()
	item, open := p.Selection.AsItem()
	var kind genhighbay.DesignEvidenceKind
	switch {
	case browse:
		kind = catalog.Kind
	case open:
		kind = item.Kind
	default:
		return nil, genhighbay.MakeUnprocessable(errors.New("select a catalog or item to read"))
	}

	var sections []designEvidenceSection
	var err error
	if revision, ok := p.Target.AsRevision(); ok {
		if p.ReviewID != nil && principal.Kind != CallerSkeptic {
			return nil, genhighbay.MakeUnprocessable(errors.New("only the Skeptic can open an assigned review"))
		}
		sections, err = c.savedDesignEvidence(ctx, principal, revision, p.ReviewID, kind)
	} else if head, ok := p.Target.AsHeadCommit(); ok {
		if kind == architectureRepairEvidenceKind {
			return nil, genhighbay.MakeUnprocessable(errors.New("Open the exact proposal named in the drawing review's brief."))
		}
		if p.ReviewID != nil {
			return nil, genhighbay.MakeUnprocessable(errors.New("an assigned review requires its exact proposal revision"))
		}
		commit := string(head)
		design, readErr := c.studioRepositoryHeadSnapshot(ctx, principal, &commit)
		if readErr != nil {
			return nil, readErr
		}
		sections = studioDesignEvidence(design)
	} else {
		return nil, genhighbay.MakeUnprocessable(errors.New("select an exact saved revision or repository HEAD"))
	}
	if err != nil {
		return nil, err
	}

	for _, section := range sections {
		if section.kind != kind {
			continue
		}
		if browse {
			page, err := designCatalogPage(section, catalog, designEvidencePageBytes)
			if err != nil {
				return nil, err
			}
			return &genhighbay.DesignEvidenceResult{Detail: genhighbay.NewDesignEvidenceDetailCatalog(page)}, nil
		}
		page, err := designContentPage(section, item, designEvidencePageBytes)
		if err != nil {
			return nil, err
		}
		return &genhighbay.DesignEvidenceResult{Detail: genhighbay.NewDesignEvidenceDetailItem(page)}, nil
	}
	return nil, genhighbay.MakeUnprocessable(errors.New("unknown design evidence collection"))
}

// savedDesignEvidence selects stored architecture independently of the checkout.
// Studio review details share the browser's authoritative revision and verdict.
func (c *ControlPlane) savedDesignEvidence(
	ctx context.Context, principal Principal, revision *genhighbay.StudioSourceRevision,
	reviewID *genhighbay.ReviewID, kind genhighbay.DesignEvidenceKind,
) ([]designEvidenceSection, error) {
	switch kind {
	case architectureRepairEvidenceKind:
		if reviewID != nil {
			return nil, genhighbay.MakeUnprocessable(errors.New("Open the repair's proposal as named in its brief."))
		}
		section, err := c.savedArchitectureRepairEvidence(principal, revision)
		if err != nil {
			return nil, err
		}
		return []designEvidenceSection{section}, nil
	case "architecture_summary", "containers", "relationships", "agent_policies", "agent_tools":
		c.mu.RLock()
		record, err := c.ownedCardWorkflow(principal.ID, revision.ChangeID)
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		selected, err := studioReviewRevisionAt(&record, &revision.RequestRevision, reviewID)
		if err != nil {
			return nil, err
		}
		if err := c.cards.readRevisionDetail(&selected.revision); err != nil {
			return nil, err
		}
		target := []string{revision.ChangeID, revision.RequestRevision, ""}
		if reviewID != nil {
			target = append(target, string(*reviewID))
		}
		return bindDesignEvidence(architectureEvidence(studioEvidenceArchitecture(
			selected.revision.architecture, selected.revision.systemEval,
		)), target...), nil
	}
	design, err := c.studioChangeCardSnapshot(ctx, principal, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &revision.ChangeID, RequestRevision: &revision.RequestRevision,
	}, reviewID)
	if err != nil {
		return nil, err
	}
	return studioDesignEvidence(design), nil
}

// summarizeDesignEvidence counts each collection and budgets a first look at
// the most relevant sections independently so one large list cannot crowd out
// flows, diagnostics or the decisions needed before Agreement.
func summarizeDesignEvidence(
	sections []designEvidenceSection, priority ...genhighbay.DesignEvidenceKind,
) ([]*genhighbay.DesignEvidenceCount, []*genhighbay.DesignEvidenceReference, error) {
	counts := make([]*genhighbay.DesignEvidenceCount, 0, len(sections))
	for _, section := range sections {
		counts = append(counts, &genhighbay.DesignEvidenceCount{Kind: section.kind, Count: section.count})
	}
	evidence := []*genhighbay.DesignEvidenceReference{}
	for _, kind := range priority {
		for _, section := range sections {
			if section.kind != kind {
				continue
			}
			items, _, err := collectDesignReferences(section, nil, 0, designEvidencePageBytes/len(priority))
			if err != nil {
				return nil, nil, err
			}
			evidence = append(evidence, items...)
			break
		}
	}
	return counts, evidence, nil
}

// designCatalogPage binds the continuation to the collection's current
// owner-projected identities in the exact scope.
func designCatalogPage(
	section designEvidenceSection, p *genhighbay.DesignEvidenceCatalog, budget int,
) (*genhighbay.DesignEvidencePage, error) {
	fingerprint := designCatalogFingerprint(section, p.Scope)
	start, err := designContinuation(p.Cursor, fingerprint, section.count)
	if err != nil {
		return nil, err
	}
	items, next, err := collectDesignReferences(section, p.Scope, start, budget)
	if err != nil {
		return nil, err
	}
	page := &genhighbay.DesignEvidencePage{Items: items}
	if next != section.count {
		cursor := encodeCursor(fingerprint, int64(next))
		page.NextCursor = &cursor
	}
	return page, nil
}

// collectDesignReferences charges the encoded reference bytes against the
// page. Each reference gets the opportunity to fit on a fresh page.
func collectDesignReferences(
	section designEvidenceSection, scope *string, start, budget int,
) ([]*genhighbay.DesignEvidenceReference, int, error) {
	items := []*genhighbay.DesignEvidenceReference{}
	index := -1
	remaining := budget
	for entry := range section.entries {
		index++
		if index < start || scope != nil && entry.scope != *scope {
			continue
		}
		ref, size, err := fitDesignReference(section, index, entry, budget)
		if err != nil {
			return nil, 0, err
		}
		if size > remaining {
			return items, index, nil
		}
		remaining -= size
		items = append(items, ref)
	}
	return items, section.count, nil
}

// fitDesignReference preserves the continuation and verification status first,
// then adds the exact key, scope and label as the encoded page permits.
func fitDesignReference(
	section designEvidenceSection, index int, entry designEvidenceEntry, budget int,
) (*genhighbay.DesignEvidenceReference, int, error) {
	id := designEntryID(section, index, entry)
	ref := &genhighbay.DesignEvidenceReference{
		Kind: section.kind, Reference: encodeCursor(id, int64(index)),
		Verification: entry.verification, ExampleCount: entry.exampleCount,
	}
	encoded, err := genhighbay.EncodeDesignEvidenceReference(ref)
	if err != nil {
		return nil, 0, err
	}
	size := len(encoded) + 1
	if size > budget {
		return nil, 0, errors.New("design index page budget cannot fit an item reference")
	}
	for _, candidate := range []struct {
		field **string
		value string
	}{
		{&ref.Key, entry.key},
		{&ref.Scope, entry.scope},
		{&ref.Label, entry.label},
	} {
		if candidate.value == "" || len(candidate.value) > budget-size {
			continue
		}
		*candidate.field = &candidate.value
		encoded, err = genhighbay.EncodeDesignEvidenceReference(ref)
		if err != nil {
			return nil, 0, err
		}
		if len(encoded)+1 > budget {
			*candidate.field = nil
			continue
		}
		size = len(encoded) + 1
	}
	return ref, size, nil
}

// designContentPage checks the owner-issued reference and binds every later
// page to the exact content bytes already sent to the caller.
func designContentPage(
	section designEvidenceSection, p *genhighbay.DesignEvidenceItem, budget int,
) (*genhighbay.DesignEvidenceContent, error) {
	id, position, err := decodeCursor(p.Reference)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"Malformed evidence reference. Copy the item's reference exactly from the overview or catalog.",
		))
	}
	index := int64(-1)
	for entry := range section.entries {
		index++
		if index != position {
			continue
		}
		if id != designEntryID(section, int(index), entry) {
			break
		}
		body, err := entry.body()
		if err != nil {
			return nil, fmt.Errorf("encode selected design evidence: %w", err)
		}
		if !utf8.Valid(body) {
			return nil, errors.New("design evidence is not valid UTF-8")
		}
		if entry.format != "json" {
			body, err = json.Marshal(string(body))
			if err != nil {
				return nil, fmt.Errorf("encode authored design text: %w", err)
			}
		}
		record, err := json.Marshal(designEvidenceRecord{Key: entry.key, Scope: entry.scope, Value: body})
		if err != nil {
			return nil, fmt.Errorf("encode design evidence record: %w", err)
		}
		return pageDesignContent(entry.format, record, p.Cursor, id, budget)
	}
	return nil, genhighbay.MakeConflict(errors.New(
		"The evidence reference does not match the selected design or kind. " +
			"For the selected design, read the overview or catalog again " +
			"and use kind and reference from the same current row.",
	))
}

// pageDesignContent advances on UTF-8 rune boundaries without changing bytes.
func pageDesignContent(
	format string, body []byte, cursor *string, id string, budget int,
) (*genhighbay.DesignEvidenceContent, error) {
	sum := sha256.Sum256(body)
	fingerprint := designDigest(id, hex.EncodeToString(sum[:]))
	start, err := designContinuation(cursor, fingerprint, len(body))
	if err != nil {
		return nil, err
	}
	if start != len(body) && !utf8.RuneStart(body[start]) {
		return nil, genhighbay.MakeUnprocessable(errors.New("cursor does not start at a UTF-8 boundary"))
	}
	end := start + min(budget, len(body)-start)
	for end < len(body) && end > start && !utf8.RuneStart(body[end]) {
		end--
	}
	if end == start && start != len(body) {
		return nil, errors.New("design content page budget cannot fit one rune")
	}
	result := &genhighbay.DesignEvidenceContent{
		Format: format, Text: string(body[start:end]), TotalBytes: len(body),
	}
	if end < len(body) {
		next := encodeCursor(fingerprint, int64(end))
		result.NextCursor = &next
	}
	return result, nil
}

// designContinuation validates an opaque position against the current content.
func designContinuation(cursor *string, fingerprint string, size int) (int, error) {
	if cursor == nil {
		return 0, nil
	}
	id, position, err := decodeCursor(*cursor)
	if err != nil || position == 0 {
		return 0, genhighbay.MakeUnprocessable(errors.New(
			"Invalid evidence cursor. Pass next_cursor from the previous page of this selection, " +
				"or omit cursor to start again.",
		))
	}
	if id != fingerprint || position >= int64(size) {
		return 0, genhighbay.MakeConflict(errors.New(
			"The cursor does not match this selection. Omit cursor to start this read again.",
		))
	}
	return int(position), nil
}

// designEntryID prevents a different item from taking over an earlier reference.
func designEntryID(section designEvidenceSection, index int, entry designEvidenceEntry) string {
	return designDigest(section.target, string(section.kind), strconv.Itoa(index), entry.key, entry.scope, entry.label)
}

// designCatalogFingerprint detects insertion, removal or changes in order.
func designCatalogFingerprint(section designEvidenceSection, scope *string) string {
	digest := sha256.New()
	header := designDigest(section.target, string(section.kind), derefStr(scope))
	digest.Write([]byte(header))
	index := -1
	for entry := range section.entries {
		index++
		if scope == nil || entry.scope == *scope {
			digest.Write([]byte(designEntryID(section, index, entry)))
		}
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// designDigest hashes length-delimited fields so their boundaries are preserved.
func designDigest(fields ...string) string {
	digest := sha256.New()
	for _, field := range fields {
		digest.Write(strconv.AppendInt(nil, int64(len(field)), 10))
		digest.Write([]byte{':'})
		digest.Write([]byte(field))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// studioEvidenceArchitecture selects the same evaluated C4, policies and tool
// contracts the saved Checkpoint 2 preview uses, or the committed evaluation.
func studioEvidenceArchitecture(
	saved *savedArchitecture, evaluation *designeval.SystemEvaluation,
) savedArchitecture {
	if saved != nil {
		return *saved
	}
	if evaluation == nil {
		return savedArchitecture{}
	}
	return savedArchitecture{
		SystemName: evaluation.SystemName, Containers: evaluation.Containers, Edges: evaluation.Edges,
		AgentPolicies: evaluation.AgentPolicies, Tools: evaluation.Tools,
	}
}
