//go:build windows

package config

import (
	"os"
	"syscall"
)

// openShared opens a file for reading so that another process can still rename
// a new file over it. Go's os.Open on Windows does not allow that
// (no FILE_SHARE_DELETE), so a relay that is reading devices.json would make
// "studio-relay revoke" fail with "Access is denied".
func openShared(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
