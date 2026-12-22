//go:build windows

package mdns

import "syscall"

// ReuseControl lets this socket share UDP port 5353 with other mDNS programs
// (Windows itself uses it too).
func ReuseControl(network, address string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return serr
}
