package relay

import (
	"net/netip"
	"testing"
)

func TestRank(t *testing.T) {
	cases := []struct {
		ip   string
		want int
	}{
		{"192.168.1.20", 1},
		{"10.0.0.5", 2},
		{"172.16.3.4", 3},
		{"172.31.0.1", 3},
		{"172.32.0.1", 0},
		{"100.64.1.1", 4},
		{"fd12::1", 5},
		{"127.0.0.1", 0},
		{"::1", 0},
		{"169.254.9.9", 0},
		{"fe80::1", 0},
		{"8.8.8.8", 0},
		{"2001:db8::1", 0},
		{"::ffff:192.168.1.7", 1},
	}
	for _, c := range cases {
		if got := rank(netip.MustParseAddr(c.ip)); got != c.want {
			t.Errorf("rank(%s) = %d, want %d", c.ip, got, c.want)
		}
	}
}

func TestLANIPsAreListable(t *testing.T) {
	ips := LANIPs()
	if len(ips) > 4 {
		t.Errorf("%d addresses", len(ips))
	}
	for _, ip := range ips {
		a, _ := netip.AddrFromSlice(ip)
		if rank(a) == 0 {
			t.Errorf("%s should not be listed", ip)
		}
	}
}

func TestIPsForListen(t *testing.T) {
	specific := []struct {
		listen string
		want   string
	}{
		{"127.0.0.1:23850", "127.0.0.1"},
		{"192.168.1.5:23800", "192.168.1.5"},
		{"[::1]:23800", "::1"},
		{"[fe80::1%eth0]:23800", "fe80::1"},
		{"[::ffff:10.0.0.7]:23800", "10.0.0.7"},
	}
	for _, c := range specific {
		got := IPsForListen(c.listen)
		if len(got) != 1 || got[0].String() != c.want {
			t.Errorf("IPsForListen(%q) = %v, want [%s]", c.listen, got, c.want)
		}
	}
	// Every interface (or something that is not an address): the LAN list, never loopback.
	for _, listen := range []string{"", ":23800", "0.0.0.0:23800", "[::]:23800", "localhost:23800", "garbage"} {
		got := IPsForListen(listen)
		if len(got) > 4 {
			t.Errorf("IPsForListen(%q) lists %d addresses", listen, len(got))
		}
		for _, ip := range got {
			if ip.IsLoopback() {
				t.Errorf("IPsForListen(%q) listed loopback %s", listen, ip)
			}
		}
	}
}
