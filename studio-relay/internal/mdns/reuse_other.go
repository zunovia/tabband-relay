//go:build !windows && !linux && !darwin

package mdns

import "syscall"

// ReuseControl does nothing on systems this program is not built for.
func ReuseControl(network, address string, c syscall.RawConn) error { return nil }
