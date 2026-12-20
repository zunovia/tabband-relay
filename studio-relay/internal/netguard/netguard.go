// Package netguard limits who may connect to the relay by source address.
//
// Only addresses that a home or office LAN uses are accepted: loopback,
// private IPv4 (10/8, 172.16/12, 192.168/16), shared address space
// (100.64/10, used by carrier NAT and some VPNs), link-local, and IPv6 ULA
// (fc00::/7). Everything else is closed right after Accept, before TLS starts,
// so a forwarded router port does not expose the relay to the Internet.
package netguard

import (
	"net"
	"net/netip"
)

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Allowed reports whether a connection from ip may reach the relay.
// IPv4-mapped IPv6 addresses (::ffff:a.b.c.d) are judged as IPv4.
func Allowed(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap().WithZone("")
	if ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		cgnat.Contains(ip)
}

// AddrOf extracts the IP of a network address (TCP or "host:port" text).
func AddrOf(a net.Addr) (netip.Addr, bool) {
	switch v := a.(type) {
	case *net.TCPAddr:
		ip, ok := netip.AddrFromSlice(v.IP)
		if !ok {
			return netip.Addr{}, false
		}
		return ip.Unmap().WithZone(""), true
	case nil:
		return netip.Addr{}, false
	}
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap().WithZone(""), true
}

// AllowedAddr is Allowed for a net.Addr.
func AllowedAddr(a net.Addr) bool {
	ip, ok := AddrOf(a)
	return ok && Allowed(ip)
}

// Listener closes connections from disallowed addresses inside Accept.
type Listener struct {
	net.Listener
	// OnReject, if set, is called with the refused address (for logging).
	OnReject func(net.Addr)
}

// Wrap returns a listener that only hands out connections from allowed addresses.
func Wrap(l net.Listener, onReject func(net.Addr)) net.Listener {
	return &Listener{Listener: l, OnReject: onReject}
}

// Accept returns the next connection from an allowed address.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if AllowedAddr(c.RemoteAddr()) {
			return c, nil
		}
		remote := c.RemoteAddr()
		_ = c.Close()
		if l.OnReject != nil {
			l.OnReject(remote)
		}
	}
}
