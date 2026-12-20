//go:build windows

package main

import "syscall"

// enableUTF8Console switches the console output code page to UTF-8 (65001) so
// the QR code blocks show correctly. It reports whether that worked.
// Only kernel32 through the standard syscall package is used.
func enableUTF8Console() bool {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	proc := k32.NewProc("SetConsoleOutputCP")
	if err := proc.Find(); err != nil {
		return false
	}
	r, _, _ := proc.Call(uintptr(65001))
	return r != 0
}
