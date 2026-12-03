// This file reads the persistent filesystem ID of an open file descriptor on
// Linux via fstatfs(2) so workspace.json survives mount-order st_dev changes
// across reboots on persistent filesystems (ext4, XFS, Btrfs, ZFS) while
// falling back to strict st_dev checks on filesystems with a zero fsid.
package controlplane

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// volumeIDForFD returns the non-zero fstatfs(2) filesystem ID of open
// descriptor fd as "fsid:<16-hex>", or "" when the filesystem reports an
// all-zero fsid (such as tmpfs).
func volumeIDForFD(fd int) (string, error) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return "", err
	}
	if st.Fsid.Val[0] == 0 && st.Fsid.Val[1] == 0 {
		return "", nil
	}
	return fmt.Sprintf("fsid:%08x%08x", uint32(st.Fsid.Val[0]), uint32(st.Fsid.Val[1])), nil
}
