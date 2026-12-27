// This file owns the recovery of the one authorized migration that the
// project's first merge left pending. A migration held for a saved feature
// was authorized on its starting commit; once another change lands, that
// commit is no longer the branch head. Before the person restarts the
// feature on the new head, the migration still needs that commit's first-use
// checks, on its original repository, module, folder and branch. Only those
// checks and that feature's admission run after first use (requireFirstUseCheck,
// requireFirstUseRequest). The migration card carries their reading, and every
// other request and view sees an established project.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// migrationCheckout is how the inspected checkout relates to a pending
// migration's original checkout.
type migrationCheckout int

const (
	// recoveryCheckout is the migration's original folder, branch, Git
	// repository and Go module.
	recoveryCheckout migrationCheckout = iota
	// otherFolder is a different folder from the one the migration selected.
	otherFolder
	// otherBranch is the original folder on another branch or a detached HEAD.
	otherBranch
	// otherModule is the original folder and branch whose Git repository or
	// Go module is no longer the migration's: another module path, no Go
	// module, or another repository root (migrationModuleChanged).
	otherModule
)

// migrationModuleChanged is the state of a migration whose card has not
// begun while the checkout in its folder is not the Go module of its
// original repository that the person approved it for (otherModule). No
// check of that checkout serves the migration, no Start of a feature it holds
// is accepted, and the card names that module (module_path) to restore.
const migrationModuleChanged = "module_changed"

// migrationRecovery returns the active migration and whether the inspected
// checkout (insp, observed) is its recovery. That holds for a migration
// held for a feature that still needs it, while its own card has not begun,
// on its original repository, module, folder and branch (recoversOn). The
// caller has established that first use ended and holds the card lock.
func (c *ControlPlane) migrationRecovery(
	insp repoclass.Inspection, observed adoptionTarget,
) (migrationAuthorization, bool, error) {
	start, err := c.loadActiveMigration()
	if err != nil || !start.holdsFeature() {
		return migrationAuthorization{}, false, err
	}
	if _, begun, err := c.cards.loadBrief(start.changeID); err != nil || begun {
		return migrationAuthorization{}, false, err
	}
	return start, c.recoversOn(*start.binding, insp, observed) == recoveryCheckout, nil
}

// holdsFeature reports a migration authorized with a saved feature that
// still waits for it. A standalone migration has no feature to restart on a
// newer commit, so it has no recovery.
func (start migrationAuthorization) holdsFeature() bool {
	return start.binding != nil && start.feature != nil && briefNeedsMigration(*start.feature)
}

// recoversOn compares the inspected checkout with migration's original
// folder, Git repository, branch and Go module, whatever commit is checked
// out there. The repository comes before the branch, whose name means
// nothing in another repository. The branch is the one the inspection read,
// empty at a detached HEAD.
func (c *ControlPlane) recoversOn(
	migration repositoryMigration, insp repoclass.Inspection, observed adoptionTarget,
) migrationCheckout {
	switch {
	case !c.sameAdoptionWorkspace(migration.Target, observed):
		return otherFolder
	case insp.GitRoot != migration.Repo || insp.ModulePrefix != migration.Prefix:
		return otherModule
	case "refs/heads/"+insp.Git.Branch != migration.Ref:
		return otherBranch
	case !observed.Class.IsGo() || observed.Module != migration.Target.Module:
		return otherModule
	}
	return recoveryCheckout
}

// addMigrationRecovery gives result, the card of start once first use ended,
// the reading of the checks its feature waits for: the checks of the
// inspected checkout (insp, observed), as Discover showed them in first use,
// with their running, stopped and failed states and the operations that open
// their output. The reading is added only on the migration's own checkout.
// Once the checks pass it stays, with send_request, as the evidence beside
// the card's restart or ready state, whose Start is the only step: the
// passing tests and the service import findings the person has not reviewed,
// which a restart's separate migration covers. On
// another folder or branch the card names the one to return to; the caller
// has already given another module its own state (migrationModuleChanged).
// The caller holds the workspace and card locks.
func (c *ControlPlane) addMigrationRecovery(
	start migrationAuthorization, result *genhighbay.RepositoryMigration,
	insp repoclass.Inspection, observed adoptionTarget, saved savedAdoption,
) {
	switch c.recoversOn(*start.binding, insp, observed) {
	case otherFolder:
		result.State = migrationOriginalFolderRequired
	case otherBranch:
		result.State = "checkout_changed"
	case recoveryCheckout:
		recovery := c.adoptionForDesign(insp, observed, saved, c.activeAdoptionBaseline)
		if result.State == "restart" || result.State == "ready" {
			// migrationRestartPoint admitted these checks for the saved
			// migrate-first choice, with every finding owned by a service, and
			// rerunMigrationStep asked no fresh choice: none of their steps
			// remains, and the card's Start comes next.
			recovery.NextAction = "send_request"
		}
		result.Recovery = recovery
	}
}
