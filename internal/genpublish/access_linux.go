// POSIX access lists can restrict specific users and propagate to children.
package genpublish

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// checkFileSecurity rejects protected files and both direct and inherited
// access lists. A new inode would lose those restrictions even after chmod.
func checkFileSecurity(file *os.File, info fs.FileInfo) error {
	var stat unix.Statx_t
	if err := unix.Statx(int(file.Fd()), "", unix.AT_EMPTY_PATH, 0, &stat); err != nil {
		return err
	}
	if stat.Attributes&(unix.STATX_ATTR_IMMUTABLE|unix.STATX_ATTR_APPEND|unix.STATX_ATTR_VERITY) != 0 {
		return errors.New("cannot replace an immutable or append-only entry")
	}
	attrs := []string{"system.posix_acl_access"}
	if info.IsDir() {
		attrs = append(attrs, "system.posix_acl_default")
	}
	for _, attr := range attrs {
		_, err := unix.Fgetxattr(int(file.Fd()), attr, nil)
		switch {
		case errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP):
			continue
		case err != nil:
			return err
		default:
			return errors.New("cannot preserve an extended access control list")
		}
	}
	return nil
}
