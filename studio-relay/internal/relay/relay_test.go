package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *safeBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func startForTest(t *testing.T, o Options) (*Relay, *safeBuf) {
	t.Helper()
	logs := &safeBuf{}
	o.Dir = t.TempDir()
	o.Listen = "127.0.0.1:0"
	o.Upstream = "http://127.0.0.1:1" // nothing is asked of it in these tests
	o.IPs = []net.IP{net.ParseIP("127.0.0.1")}
	o.Logger = slog.New(slog.NewTextHandler(logs, nil))
	r, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = r.Shutdown(ctx)
	})
	return r, logs
}

// The http.Server is built with the limits of package server: a slow or huge
// header cannot tie the relay up.
func TestHTTPServerLimits(t *testing.T) {
	r, _ := startForTest(t, Options{})
	if r.srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", r.srv.ReadHeaderTimeout)
	}
	if r.srv.MaxHeaderBytes != 16*1024 {
		t.Errorf("MaxHeaderBytes = %d, want 16384", r.srv.MaxHeaderBytes)
	}
	if r.srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", r.srv.IdleTimeout)
	}
}

// remoteConn is a real connection that claims to come from another address.
type remoteConn struct {
	net.Conn
	remote net.Addr
}

func (c remoteConn) RemoteAddr() net.Addr { return c.remote }

type fakeSourceListener struct {
	net.Listener
	n       atomic.Int32
	sources []string
}

func (l *fakeSourceListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	i := int(l.n.Add(1)) - 1
	src := l.sources[len(l.sources)-1]
	if i < len(l.sources) {
		src = l.sources[i]
	}
	return remoteConn{Conn: c, remote: &net.TCPAddr{IP: net.ParseIP(src), Port: 40000 + i}}, nil
}

// The address guard sits in front of TLS: a connection from an address that is
// not on a local network is closed before the handshake, one from a LAN address
// gets a TLS 1.3 handshake.
func TestAddressGuardIsInFrontOfTLS(t *testing.T) {
	fl := &fakeSourceListener{sources: []string{"8.8.8.8", "::ffff:8.8.8.8", "203.0.113.5", "192.168.1.5"}}
	r, logs := startForTest(t, Options{WrapListener: func(ln net.Listener) net.Listener {
		fl.Listener = ln
		return fl
	}})
	handshake := func() (*tls.ConnectionState, error) {
		d := &net.Dialer{Timeout: 3 * time.Second}
		c, err := tls.DialWithDialer(d, "tcp", r.Addr().String(), &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
		if err != nil {
			return nil, err
		}
		defer c.Close()
		st := c.ConnectionState()
		return &st, nil
	}
	for i := 0; i < 3; i++ {
		if _, err := handshake(); err == nil {
			t.Fatalf("connection %d from a public address got a TLS handshake", i+1)
		}
	}
	st, err := handshake()
	if err != nil {
		t.Fatalf("a LAN address was refused: %v", err)
	}
	if st.Version != tls.VersionTLS13 {
		t.Errorf("TLS version %x", st.Version)
	}
	if n := strings.Count(logs.String(), "connection refused"); n != 3 {
		t.Errorf("%d refusals logged, want 3:\n%s", n, logs)
	}
}

// Started with a specific listen address and no IPs, the relay shows and pairs with
// that address, not the LAN addresses.
func TestStartUsesTheListenAddressForTheURI(t *testing.T) {
	o := Options{Dir: t.TempDir(), Listen: "127.0.0.1:0", Upstream: "http://127.0.0.1:1",
		Logger: slog.New(slog.NewTextHandler(&safeBuf{}, nil))}
	r, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Shutdown(context.Background()) }()
	if len(r.IPs) != 1 || r.IPs[0].String() != "127.0.0.1" {
		t.Fatalf("IPs = %v, want [127.0.0.1]", r.IPs)
	}
	uri, _, err := r.OpenPairing()
	if err != nil {
		t.Fatal(err)
	}
	if len(uri.Hosts) != 1 || uri.Hosts[0] != "127.0.0.1" {
		t.Errorf("URI hosts = %v, want [127.0.0.1]", uri.Hosts)
	}
}

// SetIPs changes the addresses of pairing URIs made afterwards; the start-time
// list stays as it was.
func TestSetIPsChangesNewURIs(t *testing.T) {
	r, _ := startForTest(t, Options{})
	if got := r.URIFor("c").Hosts; len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("hosts = %v", got)
	}
	r.SetIPs([]net.IP{net.ParseIP("192.168.5.5"), net.ParseIP("10.0.0.7")})
	if got := r.URIFor("c").Hosts; len(got) != 2 || got[0] != "192.168.5.5" {
		t.Errorf("hosts after SetIPs = %v", got)
	}
	if len(r.IPs) != 1 {
		t.Error("the start-time list changed")
	}
	r.SetIPs(nil) // no address at all
	if got := r.URIFor("c").Hosts; len(got) != 0 {
		t.Errorf("hosts with no address = %v", got)
	}
}
