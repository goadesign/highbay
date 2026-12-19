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
	// record, changes and credentials. The CLI shows it before the person
	// confirms, and Reset reads it again under the start lock and refuses
	// when it changed, so a reset never removes more than was shown.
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
	scope, _, err := s.inspectReset(ctx)
	return scope, err
}

// Reset removes s's private state: its record, changes, verification runs,
// settings, credentials, attachments and Skeptic folder. The caller holds
// lock, the start lock Reopen took for the project the person confirmed, and
// has stopped the project server and its managed agents. Reset refuses
// without removing anything while a verification run, a check helper or a
// started service may still be running, when a checkout now holds work that
// removing it would lose, and when the scope differs from confirmed. It then
// removes each checkout with git worktree remove, moves the state out of
// project discovery and removes it. When that removal is interrupted, the
// next highbay down finishes it.
func (s *State) Reset(ctx context.Context, lock *Lock, confirmed ResetScope) (err error) {
	opened, err := os.OpenRoot(filepath.Dir(s.Dir))
	if err != nil {
		return fmt.Errorf("open project state root: %w", err)
	}
	defer func() { err = errors.Join(err, opened.Close()) }()
	idle, err := controlplane.WithIdleCardStore(s.CardsDir(), func() error {
		if err := s.resetInUse(); err != nil {
			return err
		}
		current, checkouts, err := s.inspectReset(ctx)
		if err != nil {
			return err
		}
		if !slices.Equal(current.Checkouts, confirmed.Checkouts) ||
			current.Attachments != confirmed.Attachments || !slices.Equal(current.Settings, confirmed.Settings) {
			return ErrResetScopeChanged
		}
		for _, checkout := range checkouts {
			if err := removeStateCheckout(ctx, checkout); err != nil {
				return err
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
// may still use the state, as the removed-project sweep does.
func (s *State) resetInUse() error {
	inUse, err := verifyrun.RunsInUse(filepath.Join(s.Dir, "runs"))
	if err != nil {
		return err
	}
	if inUse {
		return errors.New("a verification run is still finishing; nothing was removed. Run highbay reset again when it ends")
	}
	inUse, err = controlplane.CheckOperationsInUse(s.CardsDir())
	if err != nil {
		return err
	}
	if inUse {
		return errors.New("a project check is still finishing; nothing was removed. Run highbay reset again when it ends")
	}
	leftovers, err := verifyrun.LeftoverLiveDirs(controlplane.LiveRoot(s.CardsDir()))
	if err != nil {
		return err
	}
	if len(leftovers) > 0 {
		return fmt.Errorf("an earlier project server left the live target folder %s, whose service may still be running; nothing was removed. Remove that folder once its processes have stopped, then run highbay reset again",
			leftovers[0])
	}
	return nil
}

// inspectReset reads the reset scope together with the checkouts Reset
// removes, so the scope compared under the lock names exactly those.
func (s *State) inspectReset(ctx context.Context) (ResetScope, []stateCheckout, error) {
	checkouts, err := s.stateCheckouts(ctx)
	if err != nil {
		return ResetScope{}, nil, err
	}
	scope := ResetScope{Checkouts: make([]string, 0, len(checkouts))}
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
	return scope, checkouts, nil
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
// or ignored files and with its commit kept by a ref. Each refusal names what
// the person can do before running the reset again.
func inspectStateCheckout(ctx context.Context, dir string) (stateCheckout, error) {
	refuse := func(reason, recovery string) (stateCheckout, error) {
		return stateCheckout{}, fmt.Errorf("the checkout %s %s; nothing was removed. %s, then run highbay reset again", dir, reason, recovery)
	}
	unknown := func() (stateCheckout, error) {
		return refuse("is not a Git working tree Highbay can check", "Move anything you need out of it and delete the folder")
	}
	// A folder Git does not list as a linked working tree of the repository
	// it finds from there, such as one without a .git file or a copy of a
	// checkout, is refused.
	listing, err := readStateGit(ctx, dir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return unknown()
	}
	var main string
	registered, locked := false, false
	for i, record := range strings.Split(strings.TrimRight(listing, "\x00"), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		path, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok {
			continue
		}
		if i == 0 {
			main = path
			continue
		}
		if filepath.Clean(path) == dir {
			registered = true
			locked = slices.ContainsFunc(fields, func(field string) bool { return strings.HasPrefix(field, "locked") })
		}
	}
	switch {
	case !registered || main == "":
		return unknown()
	case locked:
		return refuse("is locked in its repository", "Once nothing uses it, unlock it with git worktree unlock")
	}
	changes, err := readStateGit(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return unknown()
	}
	if changes != "" {
		return refuse("has uncommitted or untracked files", "Commit or remove them")
	}
	// git worktree remove deletes the files a repository ignores, such as a
	// local .env, without asking, so a checkout that holds any is refused.
	ignored, err := readStateGit(ctx, dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return unknown()
	}
	if first, _, _ := strings.Cut(ignored, "\x00"); first != "" {
		return refuse("has files Git ignores, such as "+first+", that removing it would delete",
			"Move any you need out of the checkout and delete the others")
	}
	if _, err := readStateGit(ctx, dir, "symbolic-ref", "--quiet", "HEAD"); err != nil {
		head, err := readStateGit(ctx, dir, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return unknown()
		}
		kept, err := readStateGit(ctx, dir, "for-each-ref", "--count=1", "--format=%(refname)", "--contains", head)
		if err != nil {
			return unknown()
		}
		if kept == "" {
			return refuse("holds commit "+head[:min(len(head), 12)]+", which no branch or tag keeps", "Create a branch for it")
		}
	}
	return stateCheckout{path: dir, main: main}, nil
}

// readStateGit runs a read-only Git query in dir and returns its output
// without the final line break.
func readStateGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitread.Command(ctx, dir, args...).Output()
	return string(bytes.TrimSuffix(out, []byte("\n"))), err
}

// removeStateCheckout removes one checkout through its repository. Without
// --force, Git itself refuses a working tree that gained changes since the
// check.
func removeStateCheckout(ctx context.Context, checkout stateCheckout) error {
	cmd := exec.CommandContext(ctx, "git", "-C", checkout.main, "-c", "core.hooksPath=/dev/null",
		"worktree", "remove", "--", checkout.path)
	cmd.Env = gitread.Environment()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("remove the Git working tree %s: %w: %s", checkout.path, err, bytes.TrimSpace(out))
	}
	return nil
}
