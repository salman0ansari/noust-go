// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	pendingName = ".pending"
	siteName    = "site"
	exportName  = "site.tar.gz"
)

func (nativeStageOps) publish(parent *os.File) error {
	return publishPending(parent, siteName)
}

// No existing entry may be replaced, even an empty directory created after
// the last check. Go 1.23 syscall lacks Renameat2 on these targets. Linux
// UAPI: x86_64 unistd_64.h, asm-generic/unistd.h and linux/fs.h. Both names
// are constants relative to the same pinned FD. Never fall back to Rename.
func publishPending(parent *os.File, name string) error {
	if name != siteName && name != exportName {
		return ErrStageConflict
	}
	const noReplace = 1
	var trap uintptr
	switch runtime.GOARCH {
	case "amd64":
		trap = 316
	case "arm64":
		trap = 276
	default:
		return ErrStageUnsupported
	}
	from, _ := syscall.BytePtrFromString(pendingName)
	to, _ := syscall.BytePtrFromString(name)
	fd := parent.Fd()
	_, _, errno := syscall.Syscall6(trap, fd, uintptr(unsafe.Pointer(from)), fd, uintptr(unsafe.Pointer(to)), noReplace, 0)
	runtime.KeepAlive(parent)
	switch errno {
	case 0:
		return nil
	case syscall.EEXIST, syscall.ENOTEMPTY:
		return ErrStageConflict
	case syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.EINVAL:
		return ErrStageUnsupported
	default:
		return ErrIO
	}
}
