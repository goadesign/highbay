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

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// ResetScope is what resetting a project removes besides its saved
	// record, changes and credentials, the draft folder it moves aside, and
	// the files of finished checks and saved working-copy review references it
	// leaves. The CLI shows it before the person confirms, and Reset reads it
	// again under the start lock and refuses when it changed, so a reset never
	// removes or moves more, or leaves other check files or working-copy
	// reviews, than was shown.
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
		// Draft is where Reset moves the Architect's draft folder, so that a
		// new project can make its own. It is zero when there is no draft.
		Draft controlplane.DraftMove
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
		// disk or Git state (locating a saved stage may inspect Git worktree
		// registrations read-only). Reset removes the saved review records
		// while leaving any working copies, Git staging state, and private
		// preparation folders untouched.
		WorkingCopyReviews controlplane.WorkingCopyResetSummary
	}

	// ResetPlan pairs the previewed ResetScope with live open handles to each
	// confirmed checkout's working tree and Git administration directories.
	// Holding those handles in the same process prevents the operating system
	// from reusing their directory identities between preview and removal,
	// even if another checkout or repository takes over the exact same path
	// spellings. Callers own the plan's lifetime and must call Close on every
	// exit path, including failed previews and canceled confirmations.
	ResetPlan struct {
		// Scope is the human-facing summary shown before confirmation.
		Scope ResetScope
		// stateDir and projectID bind the plan to the exact State that
		// produced it so Reset refuses zero-value or cross-project plans.
		stateDir  string
		projectID string
		// checkouts holds the live pinned directory identities in Scope order.
		checkouts []pinnedCheckout
		// closed prevents using a plan whose directory handles were released.
		closed bool
	}

	// ResetRefusal carries the reason Reset stopped before attempting to remove
	// a private checkout or retire the saved project.
	ResetRefusal struct {
		// cause preserves the exact failed check and its recovery instruction.
		cause error
		// idleChecked confirms the idle store was read and its lock released
		// without any additional error.
		idleChecked bool
	}

	// stateCheckout is one Git working tree inside the private folders and
	// the Git directories that identify its registration and repository.
	stateCheckout struct {
		// path is the checkout's top folder.
		path string
		// gitDir is the checkout's per-worktree Git administration folder.
		gitDir string
		// commonDir is the repository's shared Git administration folder,
		// passed explicitly to git --git-dir during removal.
		commonDir string
	}

	// pinnedDir holds one live O_DIRECTORY|O_NOFOLLOW handle and its fstat
	// metadata so os.SameFile detects any same-path directory replacement.
	pinnedDir struct {
		path string
		file *os.File
		info fs.FileInfo
	}

	// pinnedCheckout holds the live directory handles for one confirmed
	// checkout: its folder, its worktree admin dir, and its repository's
	// shared Git administration directory.
	pinnedCheckout struct {
		checkout  pinnedDir
		gitDir    pinnedDir
		commonDir pinnedDir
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

	// resetWorkInUse names the outstanding work and tells the owner when
	// or how to retry it.
	resetWorkInUse struct{ error }
)

var (
	// ErrResetScopeChanged reports that the state a reset would remove
	// differs from the preview. The CLI reports any stops it already made.
	ErrResetScopeChanged = errors.New("the project's saved state changed since the reset preview")
)

// InspectReset can finish removing verified temporary files from idle checks.
// It reads what a confirmed reset removes and pins the live directory identity
// of each checkout so Reset can verify the checkout and repository. It
// refuses when a test repair or Legacy cleanup checkout holds work that
// removing it would lose: uncommitted, untracked or ignored files, a lock, or
// a detached commit no ref keeps. It also refuses a checkout folder that is not
// a working tree its repository lists, such as one Highbay kept for recovery
// after the repository changed. On error, any already-opened handles are closed
// before returning. On success, the caller must call plan.Close on every exit.
func (s *State) InspectReset(ctx context.Context) (*ResetPlan, error) {
	checks, err := controlplane.RecoverCheckOperations(s.CardsDir())
	if err != nil {
		return nil, err
	}
	return s.inspectReset(ctx, checks)
}

// CheckResetWorkingCopyReviews compares the saved review and attempt identities
// with the preview before the CLI stops live work. The caller holds the start
// lock. Reset compares them again after shutdown because the server can save
// work between this read and the release of the card store.
func (s *State) CheckResetWorkingCopyReviews(
	ctx context.Context, expected controlplane.WorkingCopyResetSummary,
) error {
	current, err := controlplane.InspectResetWorkingCopies(ctx, s.Record.Directory, s.CardsDir())
	if err != nil {
		return err
	}
	if !sameResetWorkingCopyReviews(expected, current) {
		return ErrResetScopeChanged
	}
	return nil
}

// Close releases every live directory handle held by p. Calling Close on a
// nil plan or more than once is safe and returns nil.
func (p *ResetPlan) Close() error {
	if p == nil || p.closed {
		return nil
	}
	p.closed = true
	return closePinnedCheckouts(p.checkouts)
}

// Error reports the check that refused the reset.
func (r *ResetRefusal) Error() string { return r.cause.Error() }

// Unwrap preserves the identity and details of the original refusal.
func (r *ResetRefusal) Unwrap() error { return r.cause }

// CanReopen reports whether the saved project was readable and idle, and
// Reset stopped at changed review or checkout evidence.
func (r *ResetRefusal) CanReopen() bool {
	var checkout *checkoutRefusal
	return r.idleChecked && (errors.Is(r.cause, ErrResetScopeChanged) || errors.As(r.cause, &checkout))
}

// IncludesRecovery reports whether the refusal names a specific step to
// finish before the owner tries the reset again.
func (r *ResetRefusal) IncludesRecovery() bool {
	var checkout *checkoutRefusal
	var work *resetWorkInUse
	return errors.As(r.cause, &checkout) || errors.As(r.cause, &work)
}

// Reset removes s's private state: its record, changes, verification runs,
// settings, credentials, attachments and Skeptic folder. The caller holds
// lock, the start lock Reopen took for the project the person confirmed, and
// has stopped the project server and its managed agents. confirmed must be
// the live, unclosed ResetPlan returned by s.InspectReset. Reset refuses
// without removing anything while a verification run, a check helper or a
// started service may still be running, when a checkout now holds work that
// removing it would lose, and when the scope or any checkout's live directory
// or repository identity differs from confirmed, including the finished
// checks whose files it leaves and any saved working-copy reviews or
// restoration-attempt folders. ResetRefusal identifies a failure before Reset
// attempts a removal. Reset checks each checkout and its pinned
// directory identity again just before removing it with git worktree remove.
// When a later checkout now holds work or was replaced, Reset keeps it and
// the rest of the saved state and names the checkouts it already removed.
// Last it verifies no new checkout directory appeared in the cards folder,
// moves the Architect's draft folder aside, then moves the state out of
// project discovery and removes it. When Reset stops after moving the draft,
// the error names the draft's new place, and another Reset finishes. When the
// state's removal is interrupted, the next highbay down finishes it. Note that
// the final recheck and git worktree remove, and the final directory check and
// state retirement, are separate filesystem operations, so a swap racing after
// the last check is not atomic with deletion.
func (s *State) Reset(ctx context.Context, lock *Lock, confirmed *ResetPlan) error {
	if confirmed == nil || confirmed.closed || confirmed.stateDir == "" ||
		confirmed.stateDir != s.Dir || confirmed.projectID != s.Record.ID ||
		len(confirmed.checkouts) != len(confirmed.Scope.Checkouts) {
		return &ResetRefusal{cause: errors.New("reset requires an active confirmed reset plan for this project")}
	}
	opened, err := os.OpenRoot(filepath.Dir(s.Dir))
	if err != nil {
		return &ResetRefusal{cause: fmt.Errorf("open project state root: %w", err)}
	}
	var refusal error
	var removed []stateCheckout
	var tailReached bool
	var movedDraft string
	var retirement projectRetirement
	idle, err := controlplane.WithIdleCardStore(s.CardsDir(), func() (runErr error) {
		var removalAttempted bool
		defer func() {
			if runErr != nil && !removalAttempted {
				refusal = runErr
				runErr = nil
			}
		}()
		checks, err := s.resetInUse()
		if err != nil {
			return err
		}
		current, err := s.inspectReset(ctx, checks)
		if err != nil {
			return err
		}
		same := sameResetScope(current.Scope, confirmed.Scope) &&
			samePinnedCheckouts(current.checkouts, confirmed.checkouts)
		if err := current.Close(); err != nil {
			return err
		}
		if !same {
			return ErrResetScopeChanged
		}
		// A person can save a file in or replace a later checkout while Git
		// removes an earlier one, and git worktree remove deletes ignored
		// files and commits no ref keeps without asking, so each checkout is
		// re-inspected and matched against its live pinned directory identity
		// just before Git removes it.
		for _, pinned := range confirmed.checkouts {
			checkout := pinned.checkoutInfo()
			fresh, err := inspectStateCheckout(ctx, checkout.path)
			if err == nil && !pinned.matches(fresh) {
				err = &checkoutRefusal{
					dir:      checkout.path,
					reason:   "was replaced after you confirmed the reset",
					recovery: "Review what is now at that path",
				}
			}
			if err == nil {
				removalAttempted = true
				err = removeStateCheckout(ctx, checkout)
			}
			if err != nil {
				return stoppedAfterCheckouts(removed, checkout, err)
			}
			removed = append(removed, checkout)
		}
		// Before retiring the state directory, confirm no private checkout
		// directory remains or appeared while earlier checkouts were removed.
		remaining, err := firstStateCheckoutDir(s.CardsDir())
		if remaining != "" {
			return stoppedAfterCheckouts(removed, stateCheckout{path: remaining}, &checkoutRefusal{
				dir:      remaining,
				reason:   "appeared after you confirmed the reset",
				recovery: "Review what is now at that path",
			})
		}
		tailReached = true
		if err != nil {
			return err
		}
		// The draft moves before the state does. If Reset stops in between,
		// the person can still reset the project, which then has no draft to
		// move. In the other order, a failed move would leave a folder that
		// refuses the next design and no project left to reset.
		if err := confirmed.Scope.Draft.Apply(s.Record.Directory); err != nil {
			return err
		}
		if to := confirmed.Scope.Draft.To; to != "" {
			movedDraft = filepath.Join(s.Record.Directory, to)
		}
		// The removal keeps this marker until every other entry is gone, so
		// highbay down can finish an interrupted removal. If the state's move
		// below fails, highbay down finds the project folder present and
		// clears the marker.
		removalAttempted = true
		marker := filepath.Join(s.Dir, missingSinceFile)
		if err := writePrivate(marker, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
			return fmt.Errorf("write reset marker: %w", err)
		}
		// Once the state is moved out of project discovery, the project is
		// reset: a removal another highbay down holds, or one that stops
		// part way, is finished by the next highbay down.
		retirement, err = retireProjectState(opened, s, lock)
		return err
	})
	err = errors.Join(err, opened.Close())
	if !idle {
		if err == nil {
			err = errors.New("the project server started again during the reset")
		}
		return &ResetRefusal{cause: err}
	}
	if refusal != nil {
		return &ResetRefusal{cause: errors.Join(refusal, err), idleChecked: err == nil}
	}
	if tailReached {
		return resetRetirementFailure(removed, movedDraft, retirement, err)
	}
	return err
}

// stateCheckoutPaths lists the private test-repair and Legacy cleanup folder
// paths directly under cardsDir, skipping symlinks.
func stateCheckoutPaths(cardsDir string) ([]string, error) {
	entries, err := os.ReadDir(cardsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the project's checkouts: %w", err)
	}
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !controlplane.IsTestRepairFolder(name) && !controlplane.IsLegacyCleanupFolder(name) {
			continue
		}
		paths = append(paths, filepath.Join(cardsDir, name))
	}
	return paths, nil
}

// firstStateCheckoutDir returns the first private checkout directory still
// present under cardsDir, or "" when none exists.
func firstStateCheckoutDir(cardsDir string) (string, error) {
	paths, err := stateCheckoutPaths(cardsDir)
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// pinStateCheckout opens the checkout directory before running Git, inspects
// it once via inspectStateCheckout, pins the worktree admin and shared Git
// directories resolved by Git, and confirms the live checkout path still
// points to the directory opened before inspection.
func pinStateCheckout(ctx context.Context, dir string) (pinnedCheckout, error) {
	unconfirmed := func() error {
		return &checkoutRefusal{
			dir:      dir,
			reason:   "could not be fully inspected by Git",
			recovery: "Check that the checkout, its .git link, and its Git repository are present and readable",
		}
	}
	checkoutPin, err := openPinnedDir(dir)
	if err != nil {
		return pinnedCheckout{}, unconfirmed()
	}
	checkout, err := inspectStateCheckout(ctx, dir)
	if err != nil {
		return pinnedCheckout{}, errors.Join(err, checkoutPin.close())
	}
	gitDirPin, err := openPinnedDir(checkout.gitDir)
	if err != nil {
		return pinnedCheckout{}, errors.Join(unconfirmed(), checkoutPin.close())
	}
	commonDirPin, err := openPinnedDir(checkout.commonDir)
	if err != nil {
		return pinnedCheckout{}, errors.Join(unconfirmed(), checkoutPin.close(), gitDirPin.close())
	}
	pinned := pinnedCheckout{
		checkout:  checkoutPin,
		gitDir:    gitDirPin,
		commonDir: commonDirPin,
	}
	if !pinned.matches(checkout) {
		return pinnedCheckout{}, errors.Join(unconfirmed(), pinned.close())
	}
	return pinned, nil
}

// openPinnedDir opens path as a physical directory without following a final
// symlink and snapshots its fstat identity.
func openPinnedDir(path string) (pinnedDir, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return pinnedDir{}, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		return pinnedDir{}, errors.Join(err, file.Close())
	}
	return pinnedDir{path: path, file: file, info: info}, nil
}

// sameResetScope reports whether two reset previews describe the same paths,
// counts, settings, draft move, kept check files, and exact working-copy
// review and restoration-attempt identities.
func sameResetScope(a, b ResetScope) bool {
	return slices.Equal(a.Checkouts, b.Checkouts) &&
		a.Attachments == b.Attachments &&
		slices.Equal(a.Settings, b.Settings) &&
		a.Draft == b.Draft &&
		slices.Equal(a.KeptCheckFiles, b.KeptCheckFiles) &&
		slices.Equal(a.UnconfirmedCheckFiles, b.UnconfirmedCheckFiles) &&
		sameResetWorkingCopyReviews(a.WorkingCopyReviews, b.WorkingCopyReviews)
}

// sameResetWorkingCopyReviews compares the exact review records and whether
// Highbay could read the build record, even when the review count is unchanged.
func sameResetWorkingCopyReviews(a, b controlplane.WorkingCopyResetSummary) bool {
	return a.Unreadable == b.Unreadable && slices.Equal(a.Reviews, b.Reviews)
}

// samePinnedCheckouts reports whether two live reset inventories pinned the
// exact same checkout, worktree admin, and shared Git directories.
func samePinnedCheckouts(a, b []pinnedCheckout) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].sameAs(b[i]) {
			return false
		}
	}
	return true
}

// closePinnedCheckouts closes every handle across pinned and joins any errors.
func closePinnedCheckouts(pinned []pinnedCheckout) error {
	var errs []error
	for i := range pinned {
		if err := pinned[i].close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
		return stateCheckout{
			path: dir, gitDir: removal.GitDir, commonDir: removal.CommonDir,
		}, nil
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

// removeStateCheckout removes one checkout through its confirmed shared Git
// administration directory (--git-dir) without -C repository discovery, so
// bare repositories work even under safe.bareRepository=explicit and nested
// repositories elsewhere cannot be discovered. Without --force, Git checks
// the checkout again just before it deletes it and refuses uncommitted or
// untracked files (including untracked nested repositories), which the setting
// makes it see whatever the repository's own setting says. Neither check is
// one step with the deletion: a file written after Git's check is deleted,
// and so is an ignored file written after the reset's own check.
func removeStateCheckout(ctx context.Context, checkout stateCheckout) error {
	cmd := exec.CommandContext(ctx, "git", "--git-dir", checkout.commonDir, "-c", "core.hooksPath=/dev/null",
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
	if isRefusal {
		return fmt.Errorf("the checkout %s %s; %s before it and kept this one, the project's record and the rest of "+
			"its saved state. %s, then run highbay reset again", refusal.dir, refusal.reason,
			"reset "+removedCheckoutDescription(removed), refusal.recovery)
	}
	stopped := "reset stopped at the checkout " + at.path
	if len(removed) > 0 {
		stopped = "reset " + removedCheckoutDescription(removed) + ", then stopped at the checkout " + at.path
	}
	return fmt.Errorf("%s: %w. Git may have removed part of that checkout; the project's record and the rest of its "+
		"saved state are kept. Run highbay reset again to review what is left", stopped, err)
}

// resetRetirementFailure reports verified checkout removals, the new path of
// the Architect's draft folder when Reset moved it, and the state of
// retirement, including late errors from closing the owner's file handles.
func resetRetirementFailure(
	removed []stateCheckout, movedDraft string, outcome projectRetirement, err error,
) error {
	if err == nil && outcome == savedProjectRemoved {
		return nil
	}
	var details []string
	if len(removed) > 0 {
		details = append(details, "Reset "+removedCheckoutDescription(removed)+".")
	}
	if movedDraft != "" {
		details = append(details, "The Architect's draft is now in "+movedDraft+".")
	}
	switch outcome {
	case savedProjectKept:
		details = append(details, "Reset kept the saved project. To try the reset again, run highbay reset and review what remains.")
	case savedProjectMoveUnconfirmed:
		details = append(details, "Highbay could not confirm whether the saved project was moved. "+
			"Run highbay reset from the original project folder to see the preview. "+
			"Check whether it names that exact folder and press Ctrl+C at the prompt without entering the folder name. "+
			"If the preview does not name the original folder, cleanup is still unconfirmed.")
	case savedProjectRetired:
		details = append(details, "The project is reset. When you are ready to stop all local Highbay projects "+
			"and possibly shared Chorus and Herdr Core services, run highbay down to finish removing its saved files.")
	case savedProjectRemoved:
		details = append(details, "The project is reset and its saved files were removed.")
	}
	message := strings.Join(details, " ")
	if err == nil {
		return errors.New(message)
	}
	return fmt.Errorf("%w\n%s", err, message)
}

// removedCheckoutDescription names only checkouts Git confirmed it removed.
func removedCheckoutDescription(removed []stateCheckout) string {
	if len(removed) == 1 {
		return "removed the checkout " + removed[0].path
	}
	paths := make([]string, 0, len(removed))
	for _, checkout := range removed {
		paths = append(paths, checkout.path)
	}
	return "removed the checkouts " + strings.Join(paths, ", ")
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
		return controlplane.CheckOperations{}, &resetWorkInUse{errors.New(
			"a verification run is still finishing. Run highbay reset again when it ends")}
	}
	checks, err := controlplane.RecoverCheckOperations(s.CardsDir())
	if err != nil {
		return controlplane.CheckOperations{}, err
	}
	if checks.InUse {
		return controlplane.CheckOperations{}, &resetWorkInUse{errors.New(
			"a project check is still finishing. Run highbay reset again when it ends")}
	}
	leftovers, err := verifyrun.LeftoverLiveDirs(controlplane.LiveRoot(s.CardsDir()))
	if err != nil {
		return controlplane.CheckOperations{}, err
	}
	if len(leftovers) > 0 {
		return controlplane.CheckOperations{}, &resetWorkInUse{fmt.Errorf(
			"an earlier project server left the live target folder %s, whose service may still be running. Remove that folder once its processes have stopped, then run highbay reset again",
			leftovers[0])}
	}
	return checks, nil
}

// inspectReset builds the one preview and confirmation inventory for s,
// pinning every private checkout's live directories. Any error closes every
// handle already opened before returning.
func (s *State) inspectReset(
	ctx context.Context, checks controlplane.CheckOperations,
) (*ResetPlan, error) {
	pinned, err := s.stateCheckouts(ctx)
	if err != nil {
		return nil, err
	}
	var checkouts []string
	for _, checkout := range pinned {
		checkouts = append(checkouts, checkout.checkout.path)
	}
	scope := ResetScope{
		Checkouts:             checkouts,
		KeptCheckFiles:        checks.Kept,
		UnconfirmedCheckFiles: checks.Unconfirmed,
	}
	entries, err := os.ReadDir(s.AttachmentsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Join(fmt.Errorf("list the project's attachments: %w", err), closePinnedCheckouts(pinned))
	}
	scope.Attachments = len(entries)
	for _, kind := range []string{"verification", "promotion"} {
		_, err := s.ReadSettings(kind)
		if err == nil {
			scope.Settings = append(scope.Settings, kind)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.Join(fmt.Errorf("read the project's %s settings: %w", kind, err), closePinnedCheckouts(pinned))
		}
	}
	workingCopies, err := controlplane.InspectResetWorkingCopies(ctx, s.Record.Directory, s.CardsDir())
	if err != nil {
		return nil, errors.Join(err, closePinnedCheckouts(pinned))
	}
	scope.WorkingCopyReviews = workingCopies
	scope.Draft, err = controlplane.InspectDraftMove(s.Record.Directory)
	if err != nil {
		return nil, errors.Join(err, closePinnedCheckouts(pinned))
	}
	return &ResetPlan{
		Scope:     scope,
		stateDir:  s.Dir,
		projectID: s.Record.ID,
		checkouts: pinned,
	}, nil
}

// stateCheckouts finds the checkouts Highbay made in the project's private
// folders, verifies that removing each loses nothing, and pins its live
// directory identities. Highbay adds working trees there only for test repair
// and Legacy cleanup, as folders directly in the cards folder named by their
// operation, so only those entries are read. A link with such a name is never
// followed, and a .git file anywhere else, such as in an attachment or a
// verification run, is removed with the state without running Git in it. Any
// failure closes every handle opened so far.
func (s *State) stateCheckouts(ctx context.Context) ([]pinnedCheckout, error) {
	paths, err := stateCheckoutPaths(s.CardsDir())
	if err != nil {
		return nil, err
	}
	var pinned []pinnedCheckout
	for _, dir := range paths {
		checkout, err := pinStateCheckout(ctx, dir)
		if err != nil {
			return nil, errors.Join(err, closePinnedCheckouts(pinned))
		}
		pinned = append(pinned, checkout)
	}
	return pinned, nil
}

// close releases the directory handle once.
func (d *pinnedDir) close() error {
	if d == nil || d.file == nil {
		return nil
	}
	err := d.file.Close()
	d.file = nil
	return err
}

// sameAs reports whether d and other hold the same live directory path and
// fstat identity.
func (d *pinnedDir) sameAs(other *pinnedDir) bool {
	if d == nil || other == nil {
		return d == other
	}
	return d.path == other.path && d.info != nil && other.info != nil && os.SameFile(d.info, other.info)
}

// matches reports whether target resolves via Lstat to the exact live
// directory identity held open in d.
func (d *pinnedDir) matches(target string) bool {
	if d == nil || d.info == nil {
		return false
	}
	current, err := os.Lstat(target)
	return err == nil && current.IsDir() && os.SameFile(d.info, current)
}

// checkoutInfo returns the path metadata captured when p was pinned.
func (p *pinnedCheckout) checkoutInfo() stateCheckout {
	return stateCheckout{
		path:      p.checkout.path,
		gitDir:    p.gitDir.path,
		commonDir: p.commonDir.path,
	}
}

// close releases every open handle owned by p.
func (p *pinnedCheckout) close() error {
	return errors.Join(p.checkout.close(), p.gitDir.close(), p.commonDir.close())
}

// sameAs reports whether p and other pinned the exact same live directories.
func (p *pinnedCheckout) sameAs(other pinnedCheckout) bool {
	return p.checkout.sameAs(&other.checkout) &&
		p.gitDir.sameAs(&other.gitDir) &&
		p.commonDir.sameAs(&other.commonDir)
}

// matches reports whether fresh names the exact same checkout and repository
// directories pinned in p and each live path still resolves to p's held open
// directory identity.
func (p *pinnedCheckout) matches(fresh stateCheckout) bool {
	if p.checkout.path != fresh.path || p.gitDir.path != fresh.gitDir || p.commonDir.path != fresh.commonDir {
		return false
	}
	return p.checkout.matches(fresh.path) && p.gitDir.matches(fresh.gitDir) && p.commonDir.matches(fresh.commonDir)
}

// Error states the refusal for a reset that has removed nothing yet.
func (r *checkoutRefusal) Error() string {
	return fmt.Sprintf("the checkout %s %s. %s, then run highbay reset again", r.dir, r.reason, r.recovery)
}
