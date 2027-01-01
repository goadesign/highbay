// This file validates saved Design updates and their archived proposal references.
package controlplane

import (
	"encoding/json"
	"errors"
	"io/fs"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// UnmarshalJSON keeps old one-file waits readable without treating their
// incomplete choice as an approval of the complete set.
func (u *savedDesignUpdate) UnmarshalJSON(data []byte) error {
	type savedUpdate savedDesignUpdate
	if err := json.Unmarshal(data, (*savedUpdate)(u)); err != nil {
		return err
	}
	review := u.waitingOverlap()
	if review == nil || review.RequestRevision != "" || !cardFileDigestPattern.MatchString(u.LegacyResolveAgainst) {
		return nil
	}
	var legacy struct {
		Item struct {
			Status struct {
				Attention struct {
					Path *string
				}
			}
		}
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	u.Item.Status = unavailableDesignOverlap(
		u.LegacyResolveAgainst, legacy.Item.Status.Attention.Path,
		"This update was paused on an older one-file review. Stop it to keep the current proposal, then request the update again to review all affected files.",
	)
	u.LegacyResolveAgainst = ""
	return nil
}

// validateSavedDesignUpdates checks the historical identity and typed inputs
// before callers use them to open a document or update.
func validateSavedDesignUpdates(file cardFile) error {
	for revision, archived := range file.DesignHistory {
		if archived.Revision == nil || archived.Revision.Card == nil ||
			archived.Revision.Card.ChangeID != file.Card.ChangeID || archived.Revision.Card.RequestRevision != revision ||
			!isDesignCommit(archived.Revision.DesignCommit) {
			return errors.New("a historical design does not identify its saved change and revision")
		}
	}
	retries := make(map[string]bool, len(file.DesignUpdates))
	for _, update := range file.DesignUpdates {
		if update.Item.UpdateID == "" || update.RetryKey == "" || update.Item.Base == nil ||
			update.Item.Base.From.Validate() != nil || update.Item.Input.Validate() != nil || update.Item.Status.Validate() != nil {
			return errors.New("a saved Design update has an invalid identity, input or state")
		}
		if overlap := update.ApprovedOverlap; overlap != nil && !validOverlapReview(overlap) {
			return errors.New("a saved Design update has an invalid overlap approval")
		}
		if waiting, ok := update.Item.Status.AsNeedsAttention(); ok {
			if overlap, ok := waiting.Attention.AsConflict(); ok && !validOverlapReview(overlap) {
				return errors.New("a saved Design update has an invalid overlap review")
			}
		}
		if retries[update.RetryKey] {
			return errors.New("saved Design updates reuse a retry key")
		}
		retries[update.RetryKey] = true
		for _, key := range update.RetryAliases {
			if update.Item.Input.Kind() != genhighbay.DesignUpdateEditKindProjectRefresh || key == "" || len(key) > 128 || retries[key] {
				return errors.New("a saved proposal refresh has an invalid repeated submission")
			}
			retries[key] = true
		}
		if update.Item.Input.Kind() == genhighbay.DesignUpdateEditKindAnswer && update.Item.Base.From.Kind() != genhighbay.DesignTextSourceKindRevision {
			return errors.New("a saved answer does not name the revision the person read")
		}
		if update.Item.Input.Kind() == genhighbay.DesignUpdateEditKindRestore && update.Item.Base.From.Kind() != genhighbay.DesignTextSourceKindRevision {
			return errors.New("a saved restore does not name the revision the person reviewed")
		}
		if request, ok := update.Item.Input.AsChangeRequest(); ok {
			base, byRevision := update.Item.Base.From.AsRevision()
			if !byRevision || !cardFileDigestPattern.MatchString(base.RequestRevision) ||
				request.Subject == nil || request.Subject.Target.Validate() != nil ||
				strings.TrimSpace(request.SubjectTitle) == "" || strings.TrimSpace(request.Text) == "" {
				return errors.New("a saved change request does not identify the proposal, subject, or requested change")
			}
		}
		if refresh, ok := update.Item.Input.AsProjectRefresh(); ok {
			base, byRevision := update.Item.Base.From.AsRevision()
			if !byRevision || !cardFileDigestPattern.MatchString(base.RequestRevision) ||
				validateProposalSource(file.Card.ChangeID, refresh.Source) != nil {
				return errors.New("a saved proposal refresh does not identify the proposal and selected source")
			}
		}
		if answer := update.Item.Reply; answer != nil && answer.SeenRevision == "" {
			return errors.New("a saved reply does not name the revision the person read")
		}
		if removal, ok := update.Item.Input.AsResolveRemoval(); ok {
			if update.Item.Base.From.Kind() != genhighbay.DesignTextSourceKindRevision || removal.DecisionKey == "" ||
				removal.Action != "keep" && removal.Action != "remove" {
				return errors.New("a saved removal response has an invalid revision or action")
			}
			previous := removal.Previous
			if previous == nil || previous.Source == nil || previous.Source.ChangeID == "" ||
				!cardFileDigestPattern.MatchString(previous.Source.RequestRevision) || previous.Commitment == "" {
				return errors.New("a saved removal response does not name the earlier accepted commitment")
			}
		}
		if response, ok := update.Item.Input.AsResolveQuestionAnswer(); ok {
			previous := response.Previous
			if update.Item.Base.From.Kind() != genhighbay.DesignTextSourceKindRevision ||
				previous == nil || previous.Source == nil || previous.Source.ChangeID != file.Card.ChangeID ||
				!cardFileDigestPattern.MatchString(previous.Source.RequestRevision) ||
				previous.QuestionID == "" || previous.Question == "" || previous.Answer == "" ||
				response.Response.Validate() != nil {
				return errors.New("a saved question response does not identify the earlier answer or its revision")
			}
		}
	}
	for copyID, copy := range file.EditableDocuments {
		if !opIDPattern.MatchString(copyID) || !validDesignDocumentPath(copy.Path) ||
			copy.Base == nil || copy.Base.From.Validate() != nil {
			return errors.New("an editable document has an invalid ID, path or base")
		}
	}
	return nil
}

// validOverlapReview checks the exact revision and sorted, unique paths in
// the stored review before any caller can use it to select a Git file.
func validOverlapReview(review *genhighbay.DesignOverlapReview) bool {
	if !cardFileDigestPattern.MatchString(review.RequestRevision) || len(review.Files) == 0 {
		return false
	}
	last := ""
	for _, file := range review.Files {
		if file == nil || file.Path <= last || file.Path == "." || !fs.ValidPath(file.Path) {
			return false
		}
		switch file.StartingResult {
		case "file", "empty_file", "replaced_file", "restored_file", "restored_empty_file", "deleted":
		default:
			return false
		}
		last = file.Path
	}
	return true
}
