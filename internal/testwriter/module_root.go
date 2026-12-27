// This file opens a suite module's folder inside a working copy, or inside
// the private snapshot of one, without following a symbolic link on the way
// (openFolder, in check.go, opens each step) and, for a pinned copy, only in
// the folder the pin holds.

package testwriter

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// openModule opens the folder at the slash path rel below the copy's root,
// which is the slash path copyDir below the real folder top, one folder at a
// time, each through the folder above it. Each step is checked with Lstat and
// then opened, and the opened folder must be the one checked, so a symbolic
// link anywhere on the way, even one swapped in meanwhile, is refused with
// ErrLinkedFolder naming it, and nothing outside top is opened. A message
// names a folder on rel relative to the copy's root, which is how the copy's
// author sees it, and a folder on copyDir, the copy's own folder, relative to
// top. When top and copyDir name wc's own folder and wc is pinned, the folder
// copyDir opens must be the one the pin holds, or the walk stops with
// ErrCopyReplaced before following rel: every file Prepare then reads or
// writes through the returned root is in the folder the pin's operation
// opened, whatever is put at its path later. When a pinned copy's own
// folder cannot be opened on the way, the pin's Check says why:
// ErrCopyTemporarilyMissing, ErrCopyReplaced or, with the held folder back
// at its path, ErrCopyInterrupted. A failure on rel, inside the copy, is
// returned as it is. The caller closes the result.
func openModule(wc WorkingCopy, top, copyDir, rel string) (_ *os.Root, err error) {
	held := wc.heldFolder(filepath.Join(top, filepath.FromSlash(copyDir)))
	cur, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	for i, part := range []string{copyDir, rel} {
		walked := ""
		for _, name := range strings.Split(path.Clean(part), "/") {
			if name == "." {
				continue
			}
			walked = path.Join(walked, name)
			next, err := openFolder(cur, name, walked)
			if err := errors.Join(err, cur.Close()); err != nil {
				if next != nil {
					err = errors.Join(err, next.Close())
				}
				if i == 0 && held != nil {
					return nil, wc.pin.openFailure(err)
				}
				return nil, err
			}
			cur = next
		}
		if i == 0 && held != nil {
			if err := holdsRoot(held, cur); err != nil {
				return nil, errors.Join(err, cur.Close())
			}
		}
	}
	return cur, nil
}

// holdsRoot returns ErrCopyReplaced unless root is the folder held holds.
func holdsRoot(held *os.File, root *os.Root) error {
	want, err := held.Stat()
	if err != nil {
		return err
	}
	got, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(want, got) {
		return ErrCopyReplaced
	}
	return nil
}
