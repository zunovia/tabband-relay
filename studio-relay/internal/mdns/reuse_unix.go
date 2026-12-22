//go:build linux || darwin

package mdns

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// ReuseControl lets this socket share UDP port 5353 with other mDNS programs
// (avahi, mDNSResponder).
func ReuseControl(network, address string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		if serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); serr != nil {
			return
		}
		serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
	}); err != nil {
		return err
	}
	return serr
}
