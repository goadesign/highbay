// This file persists submitted briefs and their files under the Change Card owner's lock.
package controlplane

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
)

type (
	// briefRecord keeps the original request and the Architect's progress before a proposal.
	briefRecord struct {
		ChangeID        string                    `json:"change_id"`
		Owner           string                    `json:"owner"`
		SubmissionKey   string                    `json:"submission_key"`
		Brief           string                    `json:"brief"`
		Attachments     []briefAttachment         `json:"attachments"`
		SubmittedAt     time.Time                 `json:"submitted_at"`
		ArchitectReadAt *time.Time                `json:"architect_read_at,omitempty"`
		Outcomes        *genhighbay.BriefOutcomes `json:"outcomes,omitempty"`
		// ScopeRevision is the brief revision the last replacement of the
		// request's repository scope produced (see noteScopeChanged). Before
		// any direction it is the revision an Architect write names. Zero
		// until the scope is first replaced.
		ScopeRevision int64 `json:"scope_revision,omitempty"`
		// Corrections retains accepted feedback and its disposition in submission order.
		Corrections []briefCorrection `json:"corrections,omitempty"`
		Delivery    *briefDelivery    `json:"delivery,omitempty"`
		// OriginalSubmission keeps browser replay stable after the owner explicitly
		// starts a saved request or replaces an earlier scope.
		OriginalSubmission *briefSubmissionScope `json:"original_submission,omitempty"`
		// ArchitectureRepairFor names the feature that authorized this repair request.
		ArchitectureRepairFor string `json:"architecture_repair_for,omitempty"`
	}

	// briefRepositoryScope persists the authorized commit and the optional
	// union only when the owner needed to choose a service.
	briefRepositoryScope struct {
		Commit   genhighbay.RepositoryCommit    `json:"commit"`
		Service  *genhighbay.AdoptionService    `json:"service,omitempty"`
		Strategy *genhighbay.RepositoryStrategy `json:"strategy,omitempty"`
	}

	// briefSubmissionScope records what the browser originally submitted, so
	// a repeated submission is matched exactly.
	briefSubmissionScope struct {
		Scope *briefRepositoryScope `json:"scope,omitempty"`
		// Progress is the button the person chose when submitting a repository
		// request: save, plan or start. Empty for a submission without a
		// repository scope. A request saved with save has no delivery until the
		// person plans or starts it; see savedOnly.
		Progress genhighbay.BriefProgress `json:"progress,omitempty"`
	}

	// briefDelivery records the currently authorized scope and whether it was sent.
	briefDelivery struct {
		briefRepositoryScope
		State     string               `json:"state"`
		Migration *repositoryMigration `json:"migration,omitempty"`
		// DesignTarget identifies the module the owner authorized for checks and
		// design. A commit can contain several modules. Older requests may omit it.
		DesignTarget *adoptionTarget `json:"design_target,omitempty"`
		// ImportCheck identifies the evidence the owner chose to keep or migrate.
		ImportCheck string `json:"import_check,omitempty"`
		// KeptServiceImports preserves the count shown when the owner accepted that check.
		KeptServiceImports *int `json:"kept_service_imports,omitempty"`
		// Planning is true when the person allowed only the Architect's planning
		// on this commit: Highbay runs no check or design for the request, owes
		// the Architect no notice when the checks pass, and design waits for the
		// person's start.
		Planning bool `json:"planning,omitempty"`
		// Resume is Highbay's remaining duty to a request the Architect can read
		// before the checks on its commit finish. "checking": the Architect
		// holds the request, delivered while those checks ran or by a plan on
		// this commit before the person's start, or the request started again
		// with a Change Card, and the checks still owe a result: a notice only
		// when the card then has work for the Architect.
		// "owed": the Architect was told to wait; one notice is due once the
		// checks pass. "sending": that notice is claimed. "retry": it could not
		// be confirmed, and only the owner's retry sends it again. Empty when
		// nothing is owed. It never leaves the owner.
		Resume string `json:"resume,omitempty"`
	}

	// briefAttachment binds a submitted file's metadata and content without storing its path.
	briefAttachment struct {
		Name      string `json:"name"`
		MediaType string `json:"media_type"`
		SizeBytes int64  `json:"size_bytes"`
		Digest    string `json:"digest"`
	}

	// unevaluatedBriefs describes submitted briefs outside the readable cards.
	unevaluatedBriefs struct {
		pending []briefRecord
		// cardBriefs has an entry for each unreadable card, under the hashed
		// change ID that names both its file and its request's folder (see
		// records.CardFileKey). The entry is the text that was submitted, or
		// empty when that text can't name the request for the owner.
		cardBriefs map[string]briefRecord
		unreadable []unreadableChangeFile
	}
)

const (
	// briefsDirectory holds committed brief directories under the locked card store.
	briefsDirectory = "briefs"
	// briefManifest identifies a committed brief's metadata within its directory.
	briefManifest = "brief.json"
)

// briefIdentity deterministically assigns an opaque change ID from its owner's submission.
// A browser key names one submission; an Architect can repeat a request after its card exists.
func briefIdentity(owner, source, request string, ordinal int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %d", owner, source, request, ordinal))
	return "change-" + hex.EncodeToString(sum[:16])
}

// briefAttachmentInfo binds exact request bytes for idempotent browser replay.
func briefAttachmentInfo(files []*genhighbay.TeamMessageAttachment) []briefAttachment {
	result := make([]briefAttachment, 0, len(files))
	for _, file := range files {
		digest := sha256.Sum256(file.Data)
		result = append(result, briefAttachment{
			Name: file.Name, MediaType: file.MediaType, SizeBytes: int64(len(file.Data)),
			Digest: hex.EncodeToString(digest[:]),
		})
	}
	return result
}

// briefDirectoryName gives every change a filesystem-safe directory name, including when
// a caller supplies a change ID that the server has never issued.
func briefDirectoryName(changeID string) string {
	sum := sha256.Sum256([]byte(changeID))
	return hex.EncodeToString(sum[:])
}

// briefFileName locates a file by attachment order without interpreting the submitted name.
func briefFileName(index int) string { return "file-" + strconv.Itoa(index+1) }

// loadBrief reads an accepted brief under the control plane's existing store lock.
func (s *cardStore) loadBrief(changeID string) (briefRecord, bool, error) {
	if s.files.Closed() {
		return briefRecord{}, false, records.ErrClosed
	}
	return s.loadBriefDirectory(briefDirectoryName(changeID))
}

// originalBrief loads the brief the record's owner submitted to create its
// card. ListChanges, GetWorkspace and ProjectStatus treat a card whose brief
// is missing, damaged or saved by another owner as unreadable, like damage
// to the card itself.
func (s *cardStore) originalBrief(record storedChangeCard) (briefRecord, error) {
	brief, found, err := s.loadBrief(record.card.ChangeID)
	if err == nil && (!found || brief.Owner != record.owner) {
		err = errNoOriginalBrief
	}
	return brief, err
}

// cardBrief returns the text submitted for the request whose card file has
// this name. It is empty when the text can't name the request for owner.
func (s *cardStore) cardBrief(owner, name string) briefRecord {
	key, _ := records.CardFileKey(name)
	brief, found, err := s.loadBriefDirectory(key)
	if err != nil || !found || brief.Owner != owner {
		return briefRecord{}
	}
	return brief
}

// missingBrief says why changeID has no text although its folder was saved.
// It returns nil when no folder was ever saved for that ID.
func (s *cardStore) missingBrief(changeID string) error {
	_, err := os.Lstat(filepath.Join(s.dir, briefsDirectory, briefDirectoryName(changeID)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return cmp.Or(err, errNoBriefManifest)
}

// loadBriefDirectory verifies both the saved contents and their identifying directory.
func (s *cardStore) loadBriefDirectory(name string) (briefRecord, bool, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, briefsDirectory, name, briefManifest))
	if errors.Is(err, fs.ErrNotExist) {
		return briefRecord{}, false, nil
	}
	if err != nil {
		return briefRecord{}, false, fmt.Errorf("read brief: %w", err)
	}
	var brief briefRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&brief); err != nil {
		return briefRecord{}, false, fmt.Errorf("decode brief: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return briefRecord{}, false, errors.New("decode brief: trailing data")
	}
	if briefDirectoryName(brief.ChangeID) != name || brief.Owner == "" || brief.SubmissionKey == "" ||
		strings.TrimSpace(brief.Brief) == "" || brief.Attachments == nil || brief.SubmittedAt.IsZero() {
		return briefRecord{}, false, errors.New("saved brief is incomplete or does not match its directory")
	}
	if brief.ScopeRevision < 0 {
		return briefRecord{}, false, errors.New("decode brief: negative scope revision")
	}
	if brief.Outcomes != nil {
		if err := genhighbay.ValidateBriefOutcomesValue(brief.Outcomes); err != nil {
			return briefRecord{}, false, fmt.Errorf("decode brief outcomes: %w", err)
		}
	}
	if err := brief.validateBriefCorrections(); err != nil {
		return briefRecord{}, false, fmt.Errorf("decode brief corrections: %w", err)
	}
	if delivery := brief.Delivery; delivery != nil {
		if err := genhighbay.ValidateBriefDeliveryValue(delivery.result()); err != nil {
			return briefRecord{}, false, fmt.Errorf("decode brief notification: %w", err)
		}
		if !slices.Contains([]string{"", "checking", "owed", "sending", "retry"}, delivery.Resume) {
			return briefRecord{}, false, fmt.Errorf("decode brief notification: unknown resume state %q", delivery.Resume)
		}
		kept := delivery.Strategy != nil && *delivery.Strategy == "leave_as_is"
		migrate := delivery.Strategy != nil && *delivery.Strategy == "migrate_first"
		if kept != (delivery.KeptServiceImports != nil) || (kept && delivery.ImportCheck == "") ||
			(delivery.ImportCheck != "" && (!opIDPattern.MatchString(delivery.ImportCheck) || (!kept && !migrate))) {
			return briefRecord{}, false, errors.New("saved service import decision does not match the repository strategy")
		}
		if err := validateSavedRepositoryMigration(brief); err != nil {
			return briefRecord{}, false, err
		}
	}
	if original := brief.OriginalSubmission; original != nil {
		if original.Scope != nil {
			if err := genhighbay.ValidateRepositoryScopeValue(original.Scope.result()); err != nil {
				return briefRecord{}, false, fmt.Errorf("decode original repository scope: %w", err)
			}
		}
		if original.Progress != "" {
			if original.Scope == nil {
				return briefRecord{}, false, errors.New("decode original request progress: no repository scope")
			}
			if err := genhighbay.ValidateBriefProgressValue(original.Progress); err != nil {
				return briefRecord{}, false, fmt.Errorf("decode original request progress: %w", err)
			}
		}
	}
	return brief, true, nil
}

// ofCardFile returns the text found for the unreadable card whose file has this
// name. It is empty for any other file.
func (b unevaluatedBriefs) ofCardFile(name string) briefRecord {
	key, _ := records.CardFileKey(name)
	return b.cardBriefs[key]
}

// readUnevaluatedBriefs finds pending briefs, proofs of ownership for unreadable
// cards, and damaged brief manifests. It skips manifests for readable cards.
func (s *cardStore) readUnevaluatedBriefs(
	owner string, cards []storedChangeCard, unreadable []unreadableChangeFile,
) (unevaluatedBriefs, error) {
	if s.files.Closed() {
		return unevaluatedBriefs{}, records.ErrClosed
	}
	accepted := make(map[string]struct{}, len(cards))
	for _, card := range cards {
		accepted[briefDirectoryName(card.card.ChangeID)] = struct{}{}
	}
	result := unevaluatedBriefs{cardBriefs: make(map[string]briefRecord, len(unreadable))}
	for _, card := range unreadable {
		key, _ := records.CardFileKey(card.name)
		result.cardBriefs[key] = briefRecord{}
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, briefsDirectory))
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return unevaluatedBriefs{}, fmt.Errorf("list briefs: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if _, exists := accepted[entry.Name()]; exists {
			continue
		}
		_, cardFailed := result.cardBriefs[entry.Name()]
		brief, found, err := s.loadBriefDirectory(entry.Name())
		if err != nil || !found {
			if !cardFailed {
				result.unreadable = append(result.unreadable, unreadableChangeFile{
					name: filepath.Join(briefsDirectory, entry.Name()), err: cmp.Or(err, errNoBriefManifest),
					withoutDesign: true,
				})
			}
			continue
		}
		if brief.Owner != owner {
			continue
		}
		if cardFailed {
			result.cardBriefs[entry.Name()] = brief
			continue
		}
		authorized, err := s.authorizedArchitectureRepair(brief)
		if err != nil {
			return unevaluatedBriefs{}, err
		}
		if !authorized {
			continue
		}
		result.pending = append(result.pending, brief)
	}
	slices.SortFunc(result.pending, func(a, b briefRecord) int {
		if byTime := b.SubmittedAt.Compare(a.SubmittedAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.ChangeID, b.ChangeID)
	})
	return result, nil
}

// saveBrief publishes the brief and all its attachments together after syncing them.
func (s *cardStore) saveBrief(brief briefRecord, files []*genhighbay.TeamMessageAttachment) (err error) {
	if s.files.Closed() {
		return records.ErrClosed
	}
	root := filepath.Join(s.dir, briefsDirectory)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create briefs directory: %w", err)
	}
	stage, err := os.MkdirTemp(root, ".submit-")
	if err != nil {
		return fmt.Errorf("stage brief: %w", err)
	}
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, os.RemoveAll(stage))
		}
	}()
	for i, file := range files {
		f, err := os.OpenFile(filepath.Join(stage, briefFileName(i)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("stage brief attachment: %w", err)
		}
		if err := writeBriefData(f, file.Data); err != nil {
			return fmt.Errorf("write brief attachment: %w", err)
		}
	}
	if err := writeBriefManifest(stage, brief); err != nil {
		return err
	}
	if err := os.Rename(stage, filepath.Join(root, briefDirectoryName(brief.ChangeID))); err != nil {
		return fmt.Errorf("publish brief: %w", err)
	}
	published = true
	return errors.Join(syncDir(root), syncDir(s.dir))
}

// replaceBriefManifest records Architect progress without replacing the brief's attachment files.
func (s *cardStore) replaceBriefManifest(brief briefRecord) error {
	if s.files.Closed() {
		return records.ErrClosed
	}
	return writeBriefManifest(filepath.Join(s.dir, briefsDirectory, briefDirectoryName(brief.ChangeID)), brief)
}

// writeBriefManifest atomically publishes a synced copy of the brief metadata.
func writeBriefManifest(directory string, brief briefRecord) (err error) {
	data, err := json.Marshal(brief)
	if err != nil {
		return fmt.Errorf("encode brief: %w", err)
	}
	f, err := os.CreateTemp(directory, ".brief-")
	if err != nil {
		return fmt.Errorf("stage brief manifest: %w", err)
	}
	staged := f.Name()
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, os.Remove(staged))
		}
	}()
	if err := writeBriefData(f, data); err != nil {
		return fmt.Errorf("write brief manifest: %w", err)
	}
	if err := os.Rename(staged, filepath.Join(directory, briefManifest)); err != nil {
		return fmt.Errorf("publish brief manifest: %w", err)
	}
	published = true
	return syncDir(directory)
}

// writeBriefData writes, flushes, and closes a file in the private brief store.
func writeBriefData(file *os.File, data []byte) error {
	_, err := file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
