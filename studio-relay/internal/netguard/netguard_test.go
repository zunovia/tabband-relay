package netguard

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"10.0.0.5", true},
		{"172.16.0.1", true},
		{"172.31.255.255", true},
		{"172.32.0.1", false},
		{"172.15.0.1", false},
		{"192.168.1.5", true},
		{"192.169.1.5", false},
		{"::ffff:192.168.1.5", true},
		{"::ffff:8.8.8.8", false},
		{"100.64.0.1", true},
		{"100.127.255.254", true},
		{"100.128.0.1", false},
		{"100.63.255.255", false},
		{"169.254.10.10", true},
		{"fe80::1", true},
		{"fe80::1%eth0", true},
		{"fd00::1", true},
		{"fc00::1", true},
		{"fb00::1", false},
		{"2001:db8::1", false},
		{"2606:4700::1111", false},
		{"8.8.8.8", false},
		{"1.1.1.1", false},
		{"0.0.0.0", false},
		{"::", false},
		{"224.0.0.1", false},
		{"ff02::1", false},
	}
	for _, c := range cases {
		ip, err := netip.ParseAddr(c.ip)
		if err != nil {
			t.Fatalf("parse %q: %v", c.ip, err)
		}
		if got := Allowed(ip); got != c.want {
			t.Errorf("Allowed(%s) = %v, want %v", c.ip, got, c.want)
		}
	}
	if Allowed(netip.Addr{}) {
		t.Error("invalid address must be refused")
	}
}

func TestAllowedAddrTCP(t *testing.T) {
	if !AllowedAddr(&net.TCPAddr{IP: net.ParseIP("192.168.0.9"), Port: 1}) {
		t.Error("192.168.0.9 should pass")
	}
	if AllowedAddr(&net.TCPAddr{IP: net.ParseIP("203.0.113.9"), Port: 1}) {
		t.Error("203.0.113.9 should be refused")
	}
	if AllowedAddr(nil) {
		t.Error("nil should be refused")
	}
}

// fakeListener hands out connections with chosen remote addresses.
type fakeListener struct {
	conns chan net.Conn
}

func (f *fakeListener) Accept() (net.Conn, error) {
	c, ok := <-f.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (f *fakeListener) Close() error   { close(f.conns); return nil }
func (f *fakeListener) Addr() net.Addr { return &net.TCPAddr{} }

type fakeConn struct {
	net.Conn
	remote net.Addr
	closed chan struct{}
}

func (c *fakeConn) RemoteAddr() net.Addr { return c.remote }
func (c *fakeConn) Close() error         { close(c.closed); return nil }

func TestListenerClosesDisallowed(t *testing.T) {
	fl := &fakeListener{conns: make(chan net.Conn, 2)}
	bad := &fakeConn{remote: &net.TCPAddr{IP: net.ParseIP("8.8.8.8"), Port: 5}, closed: make(chan struct{})}
	good := &fakeConn{remote: &net.TCPAddr{IP: net.ParseIP("192.168.1.2"), Port: 6}, closed: make(chan struct{})}
	fl.conns <- bad
	fl.conns <- good
	var rejected []net.Addr
	l := Wrap(fl, func(a net.Addr) { rejected = append(rejected, a) })
	got, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if got != net.Conn(good) {
		t.Fatal("expected the allowed connection")
	}
	select {
	case <-bad.closed:
	case <-time.After(time.Second):
		t.Fatal("disallowed connection was not closed")
	}
	if len(rejected) != 1 {
		t.Fatalf("OnReject calls = %d, want 1", len(rejected))
	}
}
