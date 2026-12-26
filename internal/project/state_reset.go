// This file removes one project's private Highbay state when the person resets
// the project, keeping the project's files and every Git ref.
package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

	// stateCheckout is one Git working tree inside the private folders and
	// the Git directories that identify its registration and repository.
	stateCheckout struct {
		// path is the checkout's top folder.
		path string
		// main is the repository's main working tree, where git worktree
		// remove runs.
		main string
		// gitDir is the checkout's per-worktree Git administration folder.
		gitDir string
		// commonDir is the repository's shared Git administration folder.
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
	// checkout: its folder, its worktree admin dir, its repository common
	// Git dir, and (for non-bare repos) its main working tree dir.
	pinnedCheckout struct {
		checkout  pinnedDir
		gitDir    pinnedDir
		commonDir pinnedDir
		mainDir   *pinnedDir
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

// InspectReset reads what resetting s removes, without changing anything, and
// pins the live directory identity of every checkout it found so Reset can
// verify the exact same checkouts and repositories before removing them. It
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
	scope, checkouts, err := s.inspectResetPinned(ctx, checks)
	if err != nil {
		return nil, err
	}
	return &ResetPlan{
		Scope:     scope,
		stateDir:  s.Dir,
		projectID: s.Record.ID,
		checkouts: checkouts,
	}, nil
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

// Reset removes s's private state: its record, changes, verification runs,
// settings, credentials, attachments and Skeptic folder. The caller holds
// lock, the start lock Reopen took for the project the person confirmed, and
// has stopped the project server and its managed agents. confirmed must be
// the live, unclosed ResetPlan returned by s.InspectReset. Reset refuses
// without removing anything while a verification run, a check helper or a
// started service may still be running, when a checkout now holds work that
// removing it would lose, and when the scope or any checkout's live directory
// or repository identity differs from confirmed, including the finished
// checks whose files it leaves. It then checks each checkout and its pinned
// directory identity again just before removing it with git worktree remove.
// When a later checkout now holds work or was replaced, Reset keeps it and
// the rest of the saved state and names the checkouts it already removed.
// Last it verifies no new checkout directory appeared in the cards folder,
// moves the state out of project discovery and removes it. When that removal
// is interrupted, the next highbay down finishes it. Note that the final
// recheck and git worktree remove, and the final directory check and state
// retirement, are separate filesystem operations, so a swap racing after the
// last check is not atomic with deletion.
func (s *State) Reset(ctx context.Context, lock *Lock, confirmed *ResetPlan) (err error) {
	if confirmed == nil || confirmed.closed || confirmed.stateDir == "" ||
		confirmed.stateDir != s.Dir || confirmed.projectID != s.Record.ID ||
		len(confirmed.checkouts) != len(confirmed.Scope.Checkouts) {
		return errors.New("reset requires an active confirmed reset plan for this project; nothing was removed")
	}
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
		current, checkouts, err := s.inspectResetUnpinned(ctx, checks)
		if err != nil {
			return err
		}
		if !slices.Equal(current.Checkouts, confirmed.Scope.Checkouts) ||
			current.Attachments != confirmed.Scope.Attachments ||
			!slices.Equal(current.Settings, confirmed.Scope.Settings) ||
			!slices.Equal(current.KeptCheckFiles, confirmed.Scope.KeptCheckFiles) ||
			!slices.Equal(current.UnconfirmedCheckFiles, confirmed.Scope.UnconfirmedCheckFiles) ||
			!checkoutsMatchPinned(checkouts, confirmed.checkouts) {
			return ErrResetScopeChanged
		}
		// A person can save a file in or replace a later checkout while Git
		// removes an earlier one, and git worktree remove deletes ignored
		// files and commits no ref keeps without asking, so each checkout is
		// re-inspected and matched against its live pinned directory identity
		// just before Git removes it.
		for i, checkout := range checkouts {
			fresh, err := inspectStateCheckout(ctx, checkout.path)
			if err == nil && !confirmed.checkouts[i].matches(fresh) {
				err = &checkoutRefusal{
					dir:      checkout.path,
					reason:   "was replaced after you confirmed the reset",
					recovery: "Review what is now at that path",
				}
			}
			if err == nil {
				err = removeStateCheckout(ctx, checkout)
			}
			if err != nil {
				return stoppedAfterCheckouts(checkouts[:i], checkout, err)
			}
		}
		// Before retiring the state directory, confirm no private checkout
		// directory remains or appeared while earlier checkouts were removed.
		if remaining, err := firstStateCheckoutDir(s.CardsDir()); err != nil {
			return err
		} else if remaining != "" {
			return stoppedAfterCheckouts(checkouts, stateCheckout{path: remaining}, &checkoutRefusal{
				dir:      remaining,
				reason:   "appeared after you confirmed the reset",
				recovery: "Review what is now at that path",
			})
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
// it once via inspectStateCheckout, pins the worktree admin, common Git, and
// main working tree directories, and confirms the live on-disk Git links still
// connect those exact pinned directories.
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
	var mainDirPin *pinnedDir
	if checkout.main != checkout.commonDir {
		pin, err := openPinnedDir(checkout.main)
		if err != nil {
			return pinnedCheckout{}, errors.Join(unconfirmed(), checkoutPin.close(), gitDirPin.close(), commonDirPin.close())
		}
		mainDirPin = &pin
	}
	pinned := pinnedCheckout{
		checkout:  checkoutPin,
		gitDir:    gitDirPin,
		commonDir: commonDirPin,
		mainDir:   mainDirPin,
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

// readPinnedGitLink reads one single-line Git link file (such as .git,
// commondir, or gitdir) directly from dir's open handle without following a
// symlink and resolves a relative target against dir.path.
func readPinnedGitLink(dir pinnedDir, name, prefix string) (string, error) {
	if dir.file == nil {
		return "", errors.New("pinned directory handle is closed")
	}
	fd, err := unix.Openat(int(dir.file.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(fd), filepath.Join(dir.path, name))
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("expected a regular Git link file")
	}
	const maxLinkBytes = 8192
	raw, err := io.ReadAll(io.LimitReader(file, maxLinkBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxLinkBytes {
		return "", errors.New("Git link file exceeds expected size")
	}
	line := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if prefix != "" {
		var ok bool
		line, ok = strings.CutPrefix(line, prefix)
		if !ok {
			return "", errors.New("missing expected Git link prefix")
		}
	}
	if line == "" || strings.ContainsAny(line, "\n\r\x00") {
		return "", errors.New("invalid Git link path")
	}
	if !filepath.IsAbs(line) {
		line = filepath.Join(dir.path, line)
	}
	return filepath.Clean(line), nil
}

// checkoutsMatchPinned reports whether every checkout in current matches its
// corresponding live pinned checkout in confirmed.
func checkoutsMatchPinned(current []stateCheckout, confirmed []pinnedCheckout) bool {
	if len(current) != len(confirmed) {
		return false
	}
	for i := range current {
		if !confirmed[i].matches(current[i]) {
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
			path: dir, main: removal.Main, gitDir: removal.GitDir, commonDir: removal.CommonDir,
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

// inspectResetPinned reads the reset scope together with live pinned checkouts
// for InspectReset. Any error closes all already-opened handles before returning.
func (s *State) inspectResetPinned(
	ctx context.Context, checks controlplane.CheckOperations,
) (ResetScope, []pinnedCheckout, error) {
	pinned, err := s.pinnedStateCheckouts(ctx)
	if err != nil {
		return ResetScope{}, nil, err
	}
	paths := make([]string, 0, len(pinned))
	for _, checkout := range pinned {
		paths = append(paths, checkout.checkout.path)
	}
	scope, err := s.resetScopeDetails(paths, checks)
	if err != nil {
		return ResetScope{}, nil, errors.Join(err, closePinnedCheckouts(pinned))
	}
	return scope, pinned, nil
}

// inspectResetUnpinned re-reads the reset scope and live checkout metadata
// under the card-store lock for comparison against confirmed's pinned handles.
func (s *State) inspectResetUnpinned(
	ctx context.Context, checks controlplane.CheckOperations,
) (ResetScope, []stateCheckout, error) {
	checkouts, err := s.stateCheckouts(ctx)
	if err != nil {
		return ResetScope{}, nil, err
	}
	paths := make([]string, 0, len(checkouts))
	for _, checkout := range checkouts {
		paths = append(paths, checkout.path)
	}
	scope, err := s.resetScopeDetails(paths, checks)
	if err != nil {
		return ResetScope{}, nil, err
	}
	return scope, checkouts, nil
}

// resetScopeDetails populates the attachment, settings, and check-file counts
// beside the inspected checkout paths.
func (s *State) resetScopeDetails(
	checkoutPaths []string, checks controlplane.CheckOperations,
) (ResetScope, error) {
	scope := ResetScope{
		Checkouts: checkoutPaths, KeptCheckFiles: checks.Kept,
		UnconfirmedCheckFiles: checks.Unconfirmed,
	}
	entries, err := os.ReadDir(s.AttachmentsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ResetScope{}, fmt.Errorf("list the project's attachments: %w", err)
	}
	scope.Attachments = len(entries)
	for _, kind := range []string{"verification", "promotion"} {
		_, err := s.ReadSettings(kind)
		if err == nil {
			scope.Settings = append(scope.Settings, kind)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return ResetScope{}, fmt.Errorf("read the project's %s settings: %w", kind, err)
		}
	}
	return scope, nil
}

// pinnedStateCheckouts inspects each private checkout and pins its live
// directories so Reset can confirm the same checkout and repository remain
// in place. Any failure closes every handle opened so far.
func (s *State) pinnedStateCheckouts(ctx context.Context) ([]pinnedCheckout, error) {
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

// stateCheckouts finds the checkouts Highbay made in the project's private
// folders and checks that removing each loses nothing. Highbay adds working
// trees there only for test repair and Legacy cleanup, as folders directly
// in the cards folder named by their operation, so only those entries are
// read. A link with such a name is never followed, and a .git file anywhere
// else, such as in an attachment or a verification run, is removed with the
// state without running Git in it.
func (s *State) stateCheckouts(ctx context.Context) ([]stateCheckout, error) {
	paths, err := stateCheckoutPaths(s.CardsDir())
	if err != nil {
		return nil, err
	}
	var found []stateCheckout
	for _, dir := range paths {
		checkout, err := inspectStateCheckout(ctx, dir)
		if err != nil {
			return nil, err
		}
		found = append(found, checkout)
	}
	return found, nil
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

// matches reports whether target resolves via Lstat to the exact live
// directory identity held open in d.
func (d *pinnedDir) matches(target string) bool {
	if d == nil || d.info == nil {
		return false
	}
	current, err := os.Lstat(target)
	return err == nil && current.IsDir() && os.SameFile(d.info, current)
}

// mainPath returns the main working tree path bound to p.
func (p *pinnedCheckout) mainPath() string {
	if p.mainDir != nil {
		return p.mainDir.path
	}
	return p.commonDir.path
}

// close releases every open handle owned by p.
func (p *pinnedCheckout) close() error {
	return errors.Join(p.checkout.close(), p.gitDir.close(), p.commonDir.close(), p.mainDir.close())
}

// matches reports whether fresh names the exact same checkout and repository
// directories pinned in p, those live paths still resolve to the same open
// directory identities, and the on-disk Git worktree links read through p's
// pinned handles still connect them.
func (p *pinnedCheckout) matches(fresh stateCheckout) bool {
	if p.checkout.path != fresh.path || p.gitDir.path != fresh.gitDir ||
		p.commonDir.path != fresh.commonDir || p.mainPath() != fresh.main {
		return false
	}
	if !p.checkout.matches(p.checkout.path) || !p.gitDir.matches(p.gitDir.path) || !p.commonDir.matches(p.commonDir.path) {
		return false
	}
	if p.mainDir != nil && !p.mainDir.matches(p.mainDir.path) {
		return false
	}
	dotGit, err := readPinnedGitLink(p.checkout, ".git", "gitdir: ")
	if err != nil || !p.gitDir.matches(dotGit) {
		return false
	}
	common, err := readPinnedGitLink(p.gitDir, "commondir", "")
	if err != nil || !p.commonDir.matches(common) {
		return false
	}
	back, err := readPinnedGitLink(p.gitDir, "gitdir", "")
	if err != nil || filepath.Base(back) != ".git" {
		return false
	}
	return p.checkout.matches(filepath.Dir(back))
}

// Error states the refusal for a reset that has removed nothing yet.
func (r *checkoutRefusal) Error() string {
	return fmt.Sprintf("the checkout %s %s; nothing was removed. %s, then run highbay reset again", r.dir, r.reason, r.recovery)
}
