//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

// openBrowser opens a web address with "open" (macOS) or "xdg-open" (Linux and
// the rest). The address is passed as one argument, not through a shell.
func openBrowser(url string) error {
	if err := checkLocalURL(url); err != nil {
		return err
	}
	prog := "xdg-open"
	if runtime.GOOS == "darwin" {
		prog = "open"
	}
	cmd := exec.Command(prog, url)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
