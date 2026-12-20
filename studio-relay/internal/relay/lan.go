package relay

import (
	"net"
	"net/netip"
	"sort"
	"strings"

	"studiorelay/internal/pairing"
)

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// rank orders addresses for the QR code: 192.168/16 first (most home routers),
// then 10/8, 172.16/12, 100.64/10, then IPv6 ULA. 0 means "do not list".
func rank(a netip.Addr) int {
	a = a.Unmap()
	switch {
	case a.Is4() && a.IsLinkLocalUnicast(), a.IsLoopback(), a.IsUnspecified():
		return 0
	case a.Is4():
		b := a.As4()
		switch {
		case b[0] == 192 && b[1] == 168:
			return 1
		case b[0] == 10:
			return 2
		case b[0] == 172 && b[1] >= 16 && b[1] <= 31:
			return 3
		case cgnat.Contains(a):
			return 4
		}
		return 0
	case a.Is6() && a.IsPrivate(): // fc00::/7
		return 5
	}
	return 0
}

// IPsForListen returns the addresses to show and to put in the pairing URI for a
// listen address ("host:port"). A specific address (127.0.0.1, 192.168.1.5, ::1) is
// used as it is, because that is the only place the relay can be reached. An empty
// host, 0.0.0.0, "::" or anything that is not an IP address means "every interface",
// so the computer's LAN addresses are listed instead.
func IPsForListen(listen string) []net.IP {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return LANIPs()
	}
	if i := strings.IndexByte(host, '%'); i >= 0 { // drop an IPv6 zone
		host = host[:i]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.IsUnspecified() {
		return LANIPs()
	}
	return []net.IP{net.IP(addr.Unmap().AsSlice())}
}

// LANIPs lists this computer's local-network addresses, private IPv4 first, at most four.
func LANIPs() []net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	type item struct {
		ip   net.IP
		rank int
	}
	var items []item
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		if r := rank(addr); r > 0 {
			items = append(items, item{ip: addr.Unmap().AsSlice(), rank: r})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].rank < items[j].rank })
	var out []net.IP
	for _, it := range items {
		if len(out) == pairing.MaxHosts {
			break
		}
		out = append(out, it.ip)
	}
	return out
}
