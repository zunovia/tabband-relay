//go:build !windows

package config

import "os"

// openShared opens a file for reading. On macOS and Linux a rename over an
// open file is always allowed.
func openShared(path string) (*os.File, error) { return os.Open(path) }
