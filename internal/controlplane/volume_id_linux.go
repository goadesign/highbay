// This file implements volumeIDForFD on Linux. Linux fstatfs(2) f_fsid does not
// establish unique durable mount identity across overlayfs (which can share the
// upper filesystem's fsid) or tmpfs (which can generate a non-zero fsid per
// mount), so Linux keeps strict (dev, ino) verification.
package controlplane

// volumeIDForFD returns "" on Linux so workspace recovery requires exact
// (dev, ino) matching.
func volumeIDForFD(int) (string, error) {
	return "", nil
}
