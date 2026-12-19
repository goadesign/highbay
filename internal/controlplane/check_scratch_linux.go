// This file checks whether Go can execute a test binary on a Linux volume.
package controlplane

import "golang.org/x/sys/unix"

// checkMountExecutable reports whether the held directory permits execution.
func checkMountExecutable(fd int) (bool, error) {
	var mount unix.Statfs_t
	err := unix.Fstatfs(fd, &mount)
	return mount.Flags&unix.ST_NOEXEC == 0, err
}
