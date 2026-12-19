// This file preserves Unix socket support when a check must run on a long
// operation-local path because no short physical directory is available.
package controlplane

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
)

type (
	// tempLink is the TMPDIR an operation gives its Go commands: a link,
	// <system temporary folder>/highbay-<digits>/t, to the operation's tmp
	// folder, with the identity the private folder holding it had when the
	// operation created it. Only that operation's checkOperation holds it.
	tempLink struct {
		// path is the link's path, the TMPDIR value.
		path string
		// dev is the private folder's device number at creation.
		dev uint64
		// ino is the private folder's inode number at creation.
		ino uint64
	}
)

const (
	// tempLinkRoot is the system temporary folder. Highbay uses it, never the
	// developer's TMPDIR, which can be long or inside the project folder.
	tempLinkRoot = "/tmp"
	// tempLinkPattern names the operation's private folder in tempLinkRoot;
	// os.MkdirTemp replaces the star with random digits.
	tempLinkPattern = "highbay-*"
	// tempLinkName is the link inside that folder.
	tempLinkName = "t"
)

// createTempLink sets op.tempLink. A Unix socket path holds at most 103
// bytes on macOS and 107 on Linux, and dir/tmp inside the project data
// folder is already longer, so a test that binds a socket in a fresh
// temporary folder could not run there. The link is at most about 35 bytes
// long and points at dir/tmp, where every file the tests write still lives.
// Whether a given socket fits still depends on the names the test chooses.
//
// A source grant that contains the system temporary folder would copy other
// operations' links into this check, so it is refused before anything is
// created. op.finish removes the link once no Go command can still use it.
func (op *checkOperation) createTempLink() error {
	root, err := shortCheckSystemRoot(op.grantRoot)
	if err != nil {
		return err
	}
	holder, err := os.MkdirTemp(root, tempLinkPattern)
	if err != nil {
		return fmt.Errorf("create the check's short temporary folder: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(holder, &st); err != nil {
		return errors.Join(fmt.Errorf("read the check's short temporary folder: %w", err), unix.Rmdir(holder))
	}
	link := filepath.Join(holder, tempLinkName)
	if err := os.Symlink(op.workPath("tmp"), link); err != nil {
		return errors.Join(fmt.Errorf("link the check's short temporary folder: %w", err), unix.Rmdir(holder))
	}
	op.tempLink = &tempLink{path: link, dev: uint64(st.Dev), ino: st.Ino}
	return nil
}

// shortCheckSystemRoot refuses a grant broad enough to copy other operations'
// files from the system temporary folder, even when this check runs elsewhere.
func shortCheckSystemRoot(grant string) (string, error) {
	root, err := abspath.Eval(tempLinkRoot)
	if err != nil {
		return "", fmt.Errorf("resolve the system temporary folder %s: %w", tempLinkRoot, err)
	}
	if grant == "" {
		return root, nil
	}
	inside, err := abspath.Within(grant, root)
	if err != nil {
		return "", fmt.Errorf("compare the project folder with the system temporary folder: %w", err)
	}
	if inside {
		return "", genhighbay.MakeUnprocessable(fmt.Errorf(
			"the project folder %s contains the system temporary folder %s, where checks can create "+
				"short temporary folders; move the project out of %s", grant, root, root))
	}
	return root, nil
}

// removeTempLink removes op.tempLink and the private folder holding it. It
// acts only on the folder the operation created: the folder must still have
// the recorded device and inode, so the link inside it is the operation's
// own. It removes the link only while it still points at dir/tmp, and the
// folder only when that leaves it empty, so anything else found there stays.
// An operation without a link, or whose folder is gone, has nothing to remove.
func (op *checkOperation) removeTempLink() error {
	if op.tempLink == nil {
		return nil
	}
	holder := filepath.Dir(op.tempLink.path)
	var st unix.Stat_t
	if err := unix.Lstat(holder, &st); errors.Is(err, unix.ENOENT) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read the check's short temporary folder: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || uint64(st.Dev) != op.tempLink.dev || st.Ino != op.tempLink.ino {
		return nil
	}
	if target, err := os.Readlink(op.tempLink.path); err == nil && target == op.workPath("tmp") {
		if err := os.Remove(op.tempLink.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the check's short temporary folder link: %w", err)
		}
	}
	err := unix.Rmdir(holder)
	if err == nil || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return nil
	}
	return fmt.Errorf("remove the check's short temporary folder: %w", err)
}
