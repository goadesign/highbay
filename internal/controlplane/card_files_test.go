// This file tells this package's tests where the records package keeps its
// files, so that a test can damage, remove or block one.
package controlplane

import (
	"path/filepath"

	"github.com/goadesign/highbay/internal/controlplane/internal/records"
)

const (
	// cardEvidenceDirectory holds the saved evaluations, inside the cards
	// directory.
	cardEvidenceDirectory = "evaluations"
	// stagingFile is the name a card save writes before it replaces the card.
	stagingFile = "pending"
)

// path returns the file of changeID's card.
func (s *cardStore) path(changeID string) string {
	return filepath.Join(s.dir, records.CardFileName(changeID))
}
