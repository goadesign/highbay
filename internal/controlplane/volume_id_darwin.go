// This file reads the persistent volume UUID of an open file descriptor on
// Darwin via fgetattrlist(2) with ATTR_VOL_UUID so workspace.json survives
// macOS APFS st_dev reassignment across reboots while distinguishing different
// mounted volumes that share an inode number (such as volume-root inode 2).
package controlplane

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// darwinAttrBitMapCount is ATTR_BIT_MAP_COUNT from <sys/attr.h>.
	darwinAttrBitMapCount = 5
	// darwinAttrVolInfo is ATTR_VOL_INFO from <sys/attr.h>.
	darwinAttrVolInfo = 0x80000000
	// darwinAttrVolUUID is ATTR_VOL_UUID from <sys/attr.h>.
	darwinAttrVolUUID = 0x00040000
)

// volumeIDForFD returns the persistent volume UUID of open descriptor fd as
// "vol:<32-hex>", or "" when the filesystem does not report a non-zero
// ATTR_VOL_UUID.
func volumeIDForFD(fd int) (string, error) {
	al := unix.Attrlist{
		Bitmapcount: darwinAttrBitMapCount,
		Volattr:     darwinAttrVolInfo | darwinAttrVolUUID,
	}
	var buf [4 + 16]byte
	_, _, errno := unix.Syscall6(
		unix.SYS_FGETATTRLIST,
		uintptr(fd),
		uintptr(unsafe.Pointer(&al)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
		0,
	)
	runtime.KeepAlive(&al)
	runtime.KeepAlive(&buf)
	if errno != 0 {
		if errors.Is(errno, unix.ENOTSUP) ||
			errors.Is(errno, unix.EOPNOTSUPP) ||
			errors.Is(errno, unix.EINVAL) ||
			errors.Is(errno, unix.ENOSYS) {
			return "", nil
		}
		return "", errno
	}
	if binary.NativeEndian.Uint32(buf[:4]) != uint32(len(buf)) {
		return "", nil
	}
	var zero [16]byte
	if [16]byte(buf[4:20]) == zero {
		return "", nil
	}
	return "vol:" + hex.EncodeToString(buf[4:20]), nil
}
