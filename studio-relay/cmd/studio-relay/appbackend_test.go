package main

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"

	"studiorelay/internal/relay"
)

func newBackendForTest(t *testing.T) *appBackend {
	t.Helper()
	rl, err := relay.Start(relay.Options{Dir: t.TempDir(), Listen: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rl.Shutdown(context.Background()) })
	return &appBackend{rl: rl, listen: "127.0.0.1:0", mdns: mdnsOff, logger: slog.New(slog.DiscardHandler), stop: func() {}}
}

func TestBackendPairingFlow(t *testing.T) {
	b := newBackendForTest(t)
	if _, ok := b.PairingURI(); ok {
		t.Fatal("a code before any window")
	}
	s := b.Snapshot(context.Background())
	if s.Pairing.Open || s.Paired != 0 || s.NoAddress || s.ACE.Reachable || s.MDNS != mdnsOff {
		t.Errorf("snapshot = %+v", s)
	}
	if err := b.RenewPairing(); err != nil {
		t.Fatal(err)
	}
	u1, ok := b.PairingURI()
	if !ok || !strings.HasPrefix(u1, "studiorelay://pair?v=1&h=127.0.0.1&p=") {
		t.Fatalf("uri = %q ok=%v", u1, ok)
	}
	s = b.Snapshot(context.Background())
	if !s.Pairing.Open || s.Pairing.URI != u1 || s.Pairing.ExpiresIn < 590 || s.Pairing.ExpiresIn > 600 {
		t.Errorf("snapshot = %+v", s.Pairing)
	}
	// a new window makes a new code and a new picture serial
	if err := b.RenewPairing(); err != nil {
		t.Fatal(err)
	}
	u2, _ := b.PairingURI()
	s2 := b.Snapshot(context.Background())
	if u2 == u1 || s2.Pairing.Serial == s.Pairing.Serial {
		t.Errorf("new window: same uri or serial (%d, %d)", s.Pairing.Serial, s2.Pairing.Serial)
	}
}

// When the computer's address changes, the QR code is made from the new one.
func TestBackendFollowsAddressChange(t *testing.T) {
	b := newBackendForTest(t)
	if err := b.RenewPairing(); err != nil {
		t.Fatal(err)
	}
	s1 := b.Snapshot(context.Background())
	b.rl.SetIPs([]net.IP{net.ParseIP("10.9.9.9")}) // pretend the relay still had an old address
	s2 := b.Snapshot(context.Background())
	if !strings.Contains(s2.Pairing.URI, "h=127.0.0.1&") || strings.Contains(s2.Pairing.URI, "10.9.9.9") {
		t.Errorf("uri after the change: %q", s2.Pairing.URI)
	}
	if s2.Pairing.Serial == s1.Pairing.Serial {
		t.Error("the picture was not asked to reload")
	}
	if s1.AddrChanged || !s2.AddrChanged {
		t.Errorf("addr_changed before/after the change: %v/%v, want false/true", s1.AddrChanged, s2.AddrChanged)
	}
	// the note stays until a new code is made, then goes away
	if s3 := b.Snapshot(context.Background()); !s3.AddrChanged {
		t.Error("the note went away by itself")
	}
	if err := b.RenewPairing(); err != nil {
		t.Fatal(err)
	}
	if s4 := b.Snapshot(context.Background()); s4.AddrChanged {
		t.Error("the note stayed after a new code")
	}
}

// Without a code on the page there is nothing to say about the address.
func TestBackendNoAddrNoteWithoutCode(t *testing.T) {
	b := newBackendForTest(t)
	b.rl.SetIPs([]net.IP{net.ParseIP("10.9.9.9")})
	if s := b.Snapshot(context.Background()); s.AddrChanged || s.Pairing.Open {
		t.Errorf("snapshot = %+v", s)
	}
}

func TestListensOnLoopbackOnly(t *testing.T) {
	for listen, want := range map[string]bool{"127.0.0.1:23850": true, "[::1]:1": true, ":23800": false, "": false, "0.0.0.0:23800": false, "192.168.1.5:23800": false} {
		if got := listensOnLoopbackOnly(listen); got != want {
			t.Errorf("%q: %v, want %v", listen, got, want)
		}
	}
	rl, _ := relay.Start(relay.Options{Dir: t.TempDir(), Listen: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Logger: slog.New(slog.DiscardHandler)})
	defer rl.Shutdown(context.Background())
	if st, stop, err := startMDNS(rl, "127.0.0.1:0", false, slog.New(slog.DiscardHandler)); st != mdnsOff || err != nil {
		t.Errorf("loopback: %s %v", st, err)
	} else {
		stop()
	}
	if st, _, _ := startMDNS(rl, "", true, slog.New(slog.DiscardHandler)); st != mdnsOff {
		t.Errorf("--no-mdns: %s", st)
	}
}
