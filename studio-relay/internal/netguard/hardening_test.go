package netguard

import (
	"net"
	"net/netip"
	"testing"
)

// IPv4 addresses written as IPv6 (::ffff:a.b.c.d) are judged as IPv4, including
// the one range that Go's own helpers do not look through: 100.64.0.0/10.
func TestMappedIPv4IsJudgedAsIPv4(t *testing.T) {
	for _, c := range []struct {
		ip   string
		want bool
	}{
		{"::ffff:192.168.1.5", true},
		{"::ffff:10.1.2.3", true},
		{"::ffff:172.16.0.1", true},
		{"::ffff:127.0.0.1", true},
		{"::ffff:169.254.1.1", true},
		{"::ffff:100.64.0.1", true},
		{"::ffff:100.127.255.254", true},
		{"::ffff:100.128.0.1", false},
		{"::ffff:100.63.255.255", false},
		{"::ffff:8.8.8.8", false},
		{"::ffff:172.32.0.1", false},
		{"::ffff:0.0.0.0", false},
		{"::ffff:224.0.0.1", false},
	} {
		if got := Allowed(netip.MustParseAddr(c.ip)); got != c.want {
			t.Errorf("Allowed(%s) = %v, want %v", c.ip, got, c.want)
		}
	}
}

func TestAddrOfJudgesMappedAddressesAsIPv4(t *testing.T) {
	mapped := &net.TCPAddr{IP: net.ParseIP("::ffff:100.64.0.7"), Port: 1}
	if ip, ok := AddrOf(mapped); !ok || !ip.Is4() {
		t.Errorf("AddrOf(%v) = %v, %v; want a plain IPv4 address", mapped, ip, ok)
	}
	if !AllowedAddr(mapped) {
		t.Error("::ffff:100.64.0.7 should pass")
	}
	if AllowedAddr(&net.TCPAddr{IP: net.ParseIP("::ffff:8.8.8.8"), Port: 1}) {
		t.Error("::ffff:8.8.8.8 should be refused")
	}
	// the text form ("host:port") that other net.Addr kinds give
	if !AllowedAddr(textAddr("[::ffff:192.168.1.5]:77")) || AllowedAddr(textAddr("[::ffff:8.8.8.8]:77")) {
		t.Error("text addresses are judged wrongly")
	}
	if AllowedAddr(textAddr("not an address")) {
		t.Error("garbage must be refused")
	}
	// an unspecified or multicast source never passes
	for _, s := range []string{"0.0.0.0", "::", "224.0.0.1", "ff02::1"} {
		if AllowedAddr(&net.TCPAddr{IP: net.ParseIP(s), Port: 1}) {
			t.Errorf("%s should be refused", s)
		}
	}
}

type textAddr string

func (a textAddr) Network() string { return "x" }
func (a textAddr) String() string  { return string(a) }
