// This file keeps a person's migration authorization under the Change Card
// store's lock, separately from the behavior brief the Architect may frame.
package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
)

type (
	// standaloneMigration records the owner's start without creating a brief.
	// It retains stopped submissions so replay cannot authorize work again.
	standaloneMigration struct {
		// ChangeID is reserved for the Architect's eventual behavior brief.
		ChangeID string `json:"change_id"`
		// Owner is the project owner that accepted the migration.
		Owner string `json:"owner"`
		// Service is the person's choice when the repository needs one.
		Service *genhighbay.AdoptionService `json:"service,omitempty"`
		// ImportCheck names the passing rerun the person reviewed, when required.
		ImportCheck string `json:"import_check,omitempty"`
		// Migration preserves the checked-out module, branch, and lifecycle.
		Migration repositoryMigration `json:"migration"`
		// Stopped releases the pre-framing authorization while retaining its identity.
		Stopped bool `json:"stopped,omitempty"`
	}

	// migrationAuthorization locates the one saved record that can authorize
	// migration work. A joint start commits it with the real feature and files.
	migrationAuthorization struct {
		// changeID is the identity of the migration itself, even before framing.
		changeID string
		// binding points into the manifest that supplies and owns the authorization.
		binding *repositoryMigration
		// feature is present only for a migration accepted with a real feature.
		feature *briefRecord
		// standalone owns the authorization when there is no held feature.
		standalone *standaloneMigration
	}
)

// migrationAuthorizationsDirectory holds standalone starts in the card store.
// Each start has the file name its change's card will have
// (records.CardFileName).
const migrationAuthorizationsDirectory = "migration-authorizations"

// migrationAuthorizations reads joint and standalone starts under the card
// lock. Joint authorization remains in the same manifest as its feature files.
func (c *ControlPlane) migrationAuthorizations() ([]migrationAuthorization, error) {
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return nil, err
	}
	return c.migrationAuthorizationsFor(briefs.pending)
}

// loadMigrationAuthorization reads the specific start named by a browser
// action or Architect notice, including when it has since stopped or settled.
func (c *ControlPlane) loadMigrationAuthorization(changeID string) (migrationAuthorization, error) {
	standalone, err := c.cards.loadStandaloneMigration(changeID)
	if err != nil {
		return migrationAuthorization{}, err
	}
	if standalone != nil && standalone.Owner == c.team.Owner {
		return standaloneMigrationAuthorization(standalone), nil
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return migrationAuthorization{}, err
	}
	for _, feature := range briefs.pending {
		if feature.Delivery != nil && feature.Delivery.Migration != nil && migrationChangeID(feature) == changeID {
			return jointMigrationAuthorization(feature), nil
		}
	}
	return migrationAuthorization{}, genhighbay.MakeNotFound(errors.New("this migration is unavailable; reopen Discover or read list_changes for the current assignment"))
}

// loadActiveMigration reads the one start still holding authority
// (activeMigration), or none, under the card lock the caller holds.
func (c *ControlPlane) loadActiveMigration() (migrationAuthorization, error) {
	starts, err := c.migrationAuthorizations()
	if err != nil {
		return migrationAuthorization{}, err
	}
	return activeMigration(starts)
}

// migrationAuthorizationsFor combines standalone starts with the caller's
// saved features. The caller holds the card lock across both reads.
func (c *ControlPlane) migrationAuthorizationsFor(briefs []briefRecord) ([]migrationAuthorization, error) {
	var starts []migrationAuthorization
	for _, brief := range briefs {
		if brief.Delivery != nil && brief.Delivery.Migration != nil {
			starts = append(starts, jointMigrationAuthorization(brief))
		}
	}
	entries, err := os.ReadDir(filepath.Join(c.cards.dir, migrationAuthorizationsDirectory))
	if errors.Is(err, fs.ErrNotExist) {
		return starts, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read migration authorizations: %w", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		start, err := c.cards.readStandaloneMigration(entry.Name())
		if err != nil {
			return nil, err
		}
		if start.Owner == c.team.Owner {
			starts = append(starts, standaloneMigrationAuthorization(start))
		}
	}
	return starts, nil
}

// activeMigration finds the only start still holding authority. A stopped or
// settled standalone migration remains readable without preventing a new one.
func activeMigration(starts []migrationAuthorization) (migrationAuthorization, error) {
	var active migrationAuthorization
	for _, start := range starts {
		if start.standalone != nil && (start.standalone.Stopped ||
			start.binding.Cleanup != nil && start.binding.Cleanup.settled()) {
			continue
		}
		if active.binding != nil {
			return migrationAuthorization{}, genhighbay.MakeConflict(errors.New("the project records more than one active migration"))
		}
		active = start
	}
	return active, nil
}

// jointMigrationAuthorization addresses a migration saved with a feature.
func jointMigrationAuthorization(feature briefRecord) migrationAuthorization {
	return migrationAuthorization{
		changeID: migrationChangeID(feature), binding: feature.Delivery.Migration, feature: &feature,
	}
}

// standaloneMigrationAuthorization addresses a migration with no feature.
func standaloneMigrationAuthorization(start *standaloneMigration) migrationAuthorization {
	return migrationAuthorization{changeID: start.ChangeID, binding: &start.Migration, standalone: start}
}

// holds reports whether this migration holds the project's first use: a
// standalone migration, or one whose feature still waits for it. The Work
// page reads its progress (projectChanges) and keeps its new-request composer
// closed meanwhile, and Plan keeps only its failing-tests case (canPlan).
func (m migrationAuthorization) holds() bool {
	return m.binding != nil && (m.feature == nil || briefNeedsMigration(*m.feature))
}

// frames reports whether brief is the request the Architect framed for this
// migration, which BeginMigrationChange saves under the migration's own
// change ID. Only that request holds the person's Start migration; the
// feature a migration holds keeps its own Start.
func (m migrationAuthorization) frames(brief briefRecord) bool {
	return m.binding != nil && brief.ChangeID == m.changeID
}

// save records a transition in the same manifest that authorized the start.
func (m migrationAuthorization) save(store *cardStore) error {
	if m.feature != nil {
		return store.replaceBriefManifest(*m.feature)
	}
	return store.saveStandaloneMigration(*m.standalone, false)
}

// importCheck names the passing check the owner accepted for service imports.
func (m migrationAuthorization) importCheck() string {
	if m.feature != nil {
		return m.feature.Delivery.ImportCheck
	}
	return m.standalone.ImportCheck
}

// canStop is the withdrawal gate shared by the workspace and the write.
func (m migrationAuthorization) canStop(framed bool) bool {
	return m.standalone != nil && !m.standalone.Stopped && !framed && m.binding.Notice != "sending"
}

// loadStandaloneMigration resolves a submitted identity inside the card store.
func (s *cardStore) loadStandaloneMigration(changeID string) (*standaloneMigration, error) {
	start, err := s.readStandaloneMigration(records.CardFileName(changeID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return start, err
}

// readStandaloneMigration validates the binding before it can authorize work.
func (s *cardStore) readStandaloneMigration(name string) (*standaloneMigration, error) {
	if s.files.Closed() {
		return nil, records.ErrClosed
	}
	data, err := os.ReadFile(filepath.Join(s.dir, migrationAuthorizationsDirectory, name))
	if err != nil {
		return nil, fmt.Errorf("read migration authorization: %w", err)
	}
	var start standaloneMigration
	if err := json.Unmarshal(data, &start); err != nil {
		return nil, fmt.Errorf("decode migration authorization: %w", err)
	}
	if start.Owner == "" || start.ChangeID == "" || records.CardFileName(start.ChangeID) != name ||
		start.ImportCheck != "" && !opIDPattern.MatchString(start.ImportCheck) ||
		start.Stopped && (start.Migration.Notice == "sending" || start.Migration.Cleanup != nil) {
		return nil, errors.New("saved migration authorization does not match its identity or stage")
	}
	if start.Service != nil {
		if err := genhighbay.ValidateRepositoryScopeValue(&genhighbay.RepositoryScope{
			Commit: start.Migration.Target.Commit, Service: *start.Service,
		}); err != nil {
			return nil, fmt.Errorf("decode migration service choice: %w", err)
		}
	}
	if err := validateRepositoryMigration(&start.Migration); err != nil {
		return nil, err
	}
	return &start, nil
}

// saveStandaloneMigration atomically publishes the owner-authorized start or
// its next state. The caller keeps the card lock through publication.
func (s *cardStore) saveStandaloneMigration(start standaloneMigration, create bool) error {
	if s.files.Closed() {
		return records.ErrClosed
	}
	data, err := json.Marshal(start)
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, migrationAuthorizationsDirectory)
	if create {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	_, err = writeAtomic(int(dir.Fd()), records.CardFileName(start.ChangeID), data, create)
	if err := errors.Join(err, dir.Close()); err != nil {
		return err
	}
	if create {
		return syncDir(s.dir)
	}
	return nil
}
