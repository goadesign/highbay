// Darwin access lists can deny access even when mode bits allow it.
package genpublish

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// checkFileSecurity asks the held descriptor for its extended security
// attribute. Only the fixed header (size and attrreference_t) is needed:
// a nonzero attribute length means chmod alone cannot reproduce access.
func checkFileSecurity(file *os.File, info fs.FileInfo) error {
	if info.Sys().(*syscall.Stat_t).Flags&(unix.UF_IMMUTABLE|unix.UF_APPEND|unix.SF_IMMUTABLE|unix.SF_APPEND) != 0 {
		return errors.New("cannot replace an immutable or append-only entry")
	}
	attrs := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  unix.ATTR_CMN_EXTENDED_SECURITY,
	}
	var header struct {
		size, offset, length uint32
	}
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, file.Fd(),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&header)), unsafe.Sizeof(header), 0, 0)
	runtime.KeepAlive(&attrs)
	runtime.KeepAlive(&header)
	if errno != 0 {
		return errno
	}
	if header.size != uint32(unsafe.Sizeof(header)) || header.length != 0 {
		return errors.New("cannot preserve an extended access control list")
	}
	return nil
}
