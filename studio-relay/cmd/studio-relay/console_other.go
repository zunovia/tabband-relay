//go:build !windows

package main

// enableUTF8Console: macOS and Linux terminals are UTF-8 already.
func enableUTF8Console() bool { return true }
