//go:build windows

package config

import (
	"os"
	"syscall"
	"unsafe"
)

const (
	lockfileFailImmediately = 0x1 // LOCKFILE_FAIL_IMMEDIATELY
	lockfileExclusiveLock   = 0x2 // LOCKFILE_EXCLUSIVE_LOCK
	errorLockViolation      = syscall.Errno(33)
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

// tryLockFile takes an exclusive LockFileEx lock on the first byte of f without
// blocking. ok=false with a nil error means another handle holds it. The lock
// is per handle, so a second open in the same process is excluded too.
func tryLockFile(f *os.File) (ok bool, err error) {
	var ol syscall.Overlapped
	r, _, e := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately,
		0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r != 0 {
		return true, nil
	}
	if en, isErrno := e.(syscall.Errno); isErrno && en == errorLockViolation {
		return false, nil
	}
	return false, e
}

// unlockFile releases the lock (closing the handle would too).
func unlockFile(f *os.File) {
	var ol syscall.Overlapped
	_, _, _ = procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
}
