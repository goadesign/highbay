// This file removes one project's private Highbay state when the person resets
// the project, keeping the project's files and every Git ref.
package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// ResetScope is what resetting a project removes besides its saved
	// record, changes and credentials, and the files of finished checks it
	// leaves. The CLI shows it before the person confirms, and Reset reads it
	// again under the start lock and refuses when it changed, so a reset
	// never removes more, or leaves other check files, than was shown.
	ResetScope struct {
		// Checkouts are the paths of the test repair and Legacy cleanup
		// checkouts Highbay made in the project's private folders. Each
		// holds only committed work that a ref keeps, and Reset removes it
		// with git worktree remove.
		Checkouts []string
		// Attachments is how many files people attached in Project channel.
		Attachments int
		// Settings names the saved startup settings, "verification" and
		// "promotion", in that order.
		Settings []string
		// KeptCheckFiles are the operation IDs of finished checks whose
		// temporary folder Highbay verified is still the check's own but
		// could not remove. Reset leaves those folders where they are.
		KeptCheckFiles []string
		// UnconfirmedCheckFiles are the operation IDs of finished checks
		// whose temporary files Highbay could not confirm were removed.
		// Reset leaves whatever remains of them, and never touches a folder
		// it could not verify.
		UnconfirmedCheckFiles []string
		// WorkingCopyReviews records saved working-copy reviews and earlier
		// restoration-attempt pointers read from build.json without mutating
		// state or scanning Git registrations. Reset removes the saved review
		// records while leaving any working copies, Git staging state, and
		// private preparation folders untouched.
		WorkingCopyReviews controlplane.WorkingCopyResetSummary
	}

	// stateCheckout is one Git working tree inside the private folders and
	// the main working tree of the repository it belongs to.
	stateCheckout struct {
		// path is the checkout's top folder.
		path string
		// main is the repository's main working tree, where git worktree
		// remove runs.
		main string
	}

	// checkoutRefusal is why removing the checkout dir would lose work, and
	// what the person can do before running the reset again.
	checkoutRefusal struct {
		// dir is the checkout's top folder.
		dir string
		// reason states what removing the checkout would lose.
		reason string
		// recovery is the step that makes the checkout safe to remove.
		recovery string
	}
)

var (
	// ErrResetScopeChanged reports that the state a reset would remove
	// changed after the person confirmed it. Nothing was removed.
	ErrResetScopeChanged = errors.New(
		"the project's saved state changed after you confirmed the reset; nothing was removed. Run highbay reset again to review it")
)

// InspectReset reads what resetting s removes, without changing anything. It
// refuses when a test repair or Legacy cleanup checkout holds work that
// removing it would lose: uncommitted, untracked or ignored files, a lock, or
// a detached commit no ref keeps. It also refuses a checkout folder that is not
// a working tree its repository lists, such as one Highbay kept for recovery
// after the repository changed.
func (s *State) InspectReset(ctx context.Context) (ResetScope, error) {
	checks, err := controlplane.RecoverCheckOperations(s.CardsDir())
	if err != nil {
		return ResetScope{}, err
	}
	scope, _, err := s.inspectReset(ctx, checks)
	return scope, err
}

// Reset removes s's private state: its record, changes, verification runs,
// settings, credentials, attachments and Skeptic folder. The caller holds
// lock, the start lock Reopen took for the project the person confirmed, and
// has stopped the project server and its managed agents. Reset refuses
// without removing anything while a verification run, a check helper or a
// started service may still be running, when a checkout now holds work that
// removing it would lose, and when the scope differs from confirmed,
// including the finished checks whose files it leaves. It then
// checks each checkout again and removes it with git worktree remove. When a
// later checkout now holds work, Reset keeps it and the rest of the saved
// state and names the checkouts it already removed. Last it moves the state
// out of project discovery and removes it. When that removal is interrupted,
// the next highbay down finishes it.
func (s *State) Reset(ctx context.Context, lock *Lock, confirmed ResetScope) (err error) {
	opened, err := os.OpenRoot(filepath.Dir(s.Dir))
	if err != nil {
		return fmt.Errorf("open project state root: %w", err)
	}
	defer func() { err = errors.Join(err, opened.Close()) }()
	idle, err := controlplane.WithIdleCardStore(s.CardsDir(), func() error {
		checks, err := s.resetInUse()
		if err != nil {
			return err
		}
		current, checkouts, err := s.inspectReset(ctx, checks)
		if err != nil {
			return err
		}
		if !sameResetScope(current, confirmed) {
			return ErrResetScopeChanged
		}
		// A person can save a file in a later checkout while Git removes an
		// earlier one, and git worktree remove deletes ignored files and
		// commits no ref keeps without asking, so each checkout is checked
		// again just before Git removes it. A file saved while Git removes
		// that same checkout is not covered.
		for i, checkout := range checkouts {
			_, err := inspectStateCheckout(ctx, checkout.path)
			if err == nil {
				err = removeStateCheckout(ctx, checkout)
			}
			if err != nil {
				return stoppedAfterCheckouts(checkouts[:i], checkout, err)
			}
		}
		// The removal keeps this marker until every other entry is gone, so
		// highbay down can finish an interrupted removal. If the move below
		// fails, highbay down finds the project folder present and clears it.
		marker := filepath.Join(s.Dir, missingSinceFile)
		if err := writePrivate(marker, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
			return err
		}
		// Once the state is moved out of project discovery, the project is
		// reset: a removal another highbay down holds, or one that stops
		// part way, is finished by the next highbay down.
		if _, err := retireProjectState(opened, s, lock); err != nil {
			if _, moved := os.Lstat(s.Dir); errors.Is(moved, fs.ErrNotExist) {
				return fmt.Errorf("the project is reset, but removing its saved files stopped; highbay down finishes removing them: %w", err)
			}
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !idle {
		return errors.New("the project server started again during the reset; nothing was removed")
	}
	return nil
}

// resetInUse refuses a reset while work that outlives the project server
// may still use the state, as the removed-project sweep does. It returns the
// finished checks whose files recovery could not remove, which the reset
// leaves only when the person confirmed them.
func (s *State) resetInUse() (controlplane.CheckOperations, error) {
	inUse, err := verifyrun.RunsInUse(filepath.Join(s.Dir, "runs"))
	if err != nil {
		return controlplane.CheckOperations{}, err
	}
	if inUse {
		return controlplane.CheckOperations{}, errors.New(
			"a verification run is still finishing; nothing was removed. Run highbay reset again when it ends")
	}
	checks, err := controlplane.RecoverCheckOperations(s.CardsDir())
	if err != nil {
		return controlplane.CheckOperations{}, err
	}
	if checks.InUse {
		return controlplane.CheckOperations{}, errors.New(
			"a project check is still finishing; nothing was removed. Run highbay reset again when it ends")
	}
	leftovers, err := verifyrun.LeftoverLiveDirs(controlplane.LiveRoot(s.CardsDir()))
	if err != nil {
		return controlplane.CheckOperations{}, err
	}
	if len(leftovers) > 0 {
		return controlplane.CheckOperations{}, fmt.Errorf("an earlier project server left the live target folder %s, whose service may still be running; nothing was removed. Remove that folder once its processes have stopped, then run highbay reset again",
			leftovers[0])
	}
	return checks, nil
}

// inspectReset reads the reset scope together with the checkouts Reset
// removes, so the scope compared under the lock names exactly those. checks
// is what recovery of the project's checks found.
func (s *State) inspectReset(
	ctx context.Context, checks controlplane.CheckOperations,
) (ResetScope, []stateCheckout, error) {
	checkouts, err := s.stateCheckouts(ctx)
	if err != nil {
		return ResetScope{}, nil, err
	}
	scope := ResetScope{
		Checkouts: make([]string, 0, len(checkouts)), KeptCheckFiles: checks.Kept,
		UnconfirmedCheckFiles: checks.Unconfirmed,
	}
	for _, checkout := range checkouts {
		scope.Checkouts = append(scope.Checkouts, checkout.path)
	}
	entries, err := os.ReadDir(s.AttachmentsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ResetScope{}, nil, fmt.Errorf("list the project's attachments: %w", err)
	}
	scope.Attachments = len(entries)
	for _, kind := range []string{"verification", "promotion"} {
		_, err := s.ReadSettings(kind)
		if err == nil {
			scope.Settings = append(scope.Settings, kind)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return ResetScope{}, nil, fmt.Errorf("read the project's %s settings: %w", kind, err)
		}
	}
	workingCopies, err := controlplane.InspectResetWorkingCopies(ctx, s.Record.Directory, s.CardsDir())
	if err != nil {
		return ResetScope{}, nil, err
	}
	scope.WorkingCopyReviews = workingCopies
	return scope, checkouts, nil
}

// sameResetScope reports whether two reset previews describe the same paths,
// counts, settings, kept check files, and exact working-copy review and
// restoration-attempt identities.
func sameResetScope(a, b ResetScope) bool {
	return slices.Equal(a.Checkouts, b.Checkouts) &&
		a.Attachments == b.Attachments &&
		slices.Equal(a.Settings, b.Settings) &&
		slices.Equal(a.KeptCheckFiles, b.KeptCheckFiles) &&
		slices.Equal(a.UnconfirmedCheckFiles, b.UnconfirmedCheckFiles) &&
		a.WorkingCopyReviews.Unreadable == b.WorkingCopyReviews.Unreadable &&
		slices.Equal(a.WorkingCopyReviews.Reviews, b.WorkingCopyReviews.Reviews)
}

// stateCheckouts finds the checkouts Highbay made in the project's private
// folders and checks that removing each loses nothing. Highbay adds working
// trees there only for test repair and Legacy cleanup, as folders directly
// in the cards folder named by their operation, so only those entries are
// read. A link with such a name is never followed, and a .git file anywhere
// else, such as in an attachment or a verification run, is removed with the
// state without running Git in it.
func (s *State) stateCheckouts(ctx context.Context) ([]stateCheckout, error) {
	entries, err := os.ReadDir(s.CardsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the project's checkouts: %w", err)
	}
	var found []stateCheckout
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !controlplane.IsTestRepairFolder(name) && !controlplane.IsLegacyCleanupFolder(name) {
			continue
		}
		checkout, err := inspectStateCheckout(ctx, filepath.Join(s.CardsDir(), name))
		if err != nil {
			return nil, err
		}
		found = append(found, checkout)
	}
	return found, nil
}

// inspectStateCheckout confirms that the checkout folder dir is a linked
// working tree its repository lists, unlocked, with no uncommitted, untracked
// or ignored files, no tracked file Git is set not to check and with its
// commit kept by a ref. The cleanup after an approved repair or Legacy cleanup
// applies the same check. Each refusal names what the person can do before
// running the reset again.
func inspectStateCheckout(ctx context.Context, dir string) (stateCheckout, error) {
	refuse := func(reason, recovery string) (stateCheckout, error) {
		return stateCheckout{}, &checkoutRefusal{dir: dir, reason: reason, recovery: recovery}
	}
	removal, err := controlplane.InspectWorktreeRemoval(ctx, dir)
	if errors.Is(err, controlplane.ErrWorktreeUnlisted) {
		return refuse("is not listed as a linked working tree in its Git repository",
			"If this is a spare copy, move the whole folder outside Highbay's saved state or, "+
				"if a move is unavailable, verify a complete copy there before removing the spare folder")
	}
	if err != nil {
		return refuse("could not be fully inspected by Git",
			"Check that the checkout, its .git link, and its Git repository are present and readable")
	}
	switch removal.Loss {
	case controlplane.WorktreeLosesNothing:
		return stateCheckout{path: dir, main: removal.Main}, nil
	case controlplane.WorktreeLocked:
		return refuse("is locked in its repository", "Once nothing uses it, unlock it with git worktree unlock")
	case controlplane.WorktreeChanged:
		return refuse("has uncommitted or untracked files", "Commit or remove them")
	case controlplane.WorktreeIgnoredFiles:
		// git worktree remove deletes the files a repository ignores, such
		// as a local .env, without asking.
		return refuse("has files Git ignores, such as "+removal.Example+", that removing it would delete",
			"Move any you need out of the checkout and delete the others")
	case controlplane.WorktreeUnkeptCommit:
		return refuse("holds commit "+removal.Example+", which no branch or tag keeps", "Create a branch for it")
	case controlplane.WorktreeUncheckedFiles:
		// Git is set not to check some tracked files, as a sparse checkout
		// does, or lists more of them than one read allows. Clearing those
		// settings could change a sparse checkout, so the recovery starts
		// from the person's own review.
		return refuse("has tracked files Highbay could not check for changes",
			"Copy out any changes in it you want to keep and remove it with git worktree remove")
	default:
		return stateCheckout{}, fmt.Errorf("unknown working tree loss %d for %s", removal.Loss, dir)
	}
}

// removeStateCheckout removes one checkout through its repository. Without
// --force, Git checks it again just before it deletes it and refuses
// uncommitted or untracked files, which the setting makes it see whatever the
// repository's own setting says. Neither check is one step with the deletion:
// a file written after Git's check is deleted, and so is an ignored file
// written after the reset's own check.
func removeStateCheckout(ctx context.Context, checkout stateCheckout) error {
	cmd := exec.CommandContext(ctx, "git", "-C", checkout.main, "-c", "core.hooksPath=/dev/null",
		"-c", "status.showUntrackedFiles=all", "worktree", "remove", "--", checkout.path)
	cmd.Env = gitread.Environment()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("remove the Git working tree %s: %w: %s", checkout.path, err, bytes.TrimSpace(out))
	}
	return nil
}

// stoppedAfterCheckouts reports err, which stopped Reset at the checkout at
// after it removed the checkouts in removed. A refusal came before Git ran,
// so it kept that checkout; after a Git failure, Git may have removed part of
// it. Either way the project's record and the rest of its saved state stay
// for a retry to review.
func stoppedAfterCheckouts(removed []stateCheckout, at stateCheckout, err error) error {
	var refusal *checkoutRefusal
	isRefusal := errors.As(err, &refusal)
	if isRefusal && len(removed) == 0 {
		return err
	}
	paths := make([]string, 0, len(removed))
	for _, checkout := range removed {
		paths = append(paths, checkout.path)
	}
	done := "reset removed the checkouts " + strings.Join(paths, ", ")
	if len(paths) == 1 {
		done = "reset removed the checkout " + paths[0]
	}
	if isRefusal {
		return fmt.Errorf("the checkout %s %s; %s before it and kept this one, the project's record and the rest of "+
			"its saved state. %s, then run highbay reset again", refusal.dir, refusal.reason, done, refusal.recovery)
	}
	stopped := "reset stopped at the checkout " + at.path
	if len(paths) > 0 {
		stopped = done + ", then stopped at the checkout " + at.path
	}
	return fmt.Errorf("%s: %w. Git may have removed part of that checkout; the project's record and the rest of its "+
		"saved state are kept. Run highbay reset again to review what is left", stopped, err)
}

// Error states the refusal for a reset that has removed nothing yet.
func (r *checkoutRefusal) Error() string {
	return fmt.Sprintf("the checkout %s %s; nothing was removed. %s, then run highbay reset again", r.dir, r.reason, r.recovery)
}
