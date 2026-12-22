//go:build windows

package main

import (
	"errors"
	"syscall"
	"unsafe"
)

// openBrowser opens a web address in the user's default browser with the Windows
// shell (ShellExecuteW, verb "open"). No command line is built and no program
// such as cmd.exe or rundll32 is started, so the address is never parsed by a shell.
func openBrowser(url string) error {
	if err := checkLocalURL(url); err != nil {
		return err
	}
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	shell32 := syscall.NewLazyDLL("shell32.dll")
	proc := shell32.NewProc("ShellExecuteW")
	if err := proc.Find(); err != nil {
		return err
	}
	const swShowNormal = 1
	r, _, _ := proc.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, swShowNormal)
	if r <= 32 { // ShellExecute reports success with a value above 32
		return errors.New("the browser could not be opened")
	}
	return nil
}
