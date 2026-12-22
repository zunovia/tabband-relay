//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

const (
	mbOK              = 0x00000000
	mbIconError       = 0x00000010
	mbSetForeground   = 0x00010000
	mbTopMost         = 0x00040000
	boxTitle          = "TABband relay"
	maxBoxTextRunes16 = 1500
)

// windowNotices are the boxes of the double-click build, where standard error
// goes nowhere. With a console window the text is already there, so nothing is shown.
var windowNotices = notices{
	failed:        func(dir, reason string, running bool) { showBox(failureText(dir, reason, running)) },
	browserFailed: func(dir string) { showBox(browserFailureText(dir)) },
}

// showBox shows one message box, only when there is no console window.
// Only user32.dll / kernel32.dll through the standard syscall package.
func showBox(text string) {
	if hasConsoleWindow() {
		return
	}
	if r := []rune(text); len(r) > maxBoxTextRunes16 {
		text = string(r[:maxBoxTextRunes16])
	}
	t, err1 := syscall.UTF16PtrFromString(text)
	c, err2 := syscall.UTF16PtrFromString(boxTitle)
	if err1 != nil || err2 != nil {
		return
	}
	proc := syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")
	if proc.Find() != nil {
		return
	}
	_, _, _ = proc.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), mbOK|mbIconError|mbSetForeground|mbTopMost)
}

func hasConsoleWindow() bool {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow")
	if proc.Find() != nil {
		return true // cannot tell: do not pop a box
	}
	h, _, _ := proc.Call()
	return h != 0
}
