package relay

import (
	"bufio"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func dialTLS(t *testing.T, r *Relay) (*tls.Conn, error) {
	t.Helper()
	d := &net.Dialer{Timeout: 3 * time.Second}
	return tls.DialWithDialer(d, "tcp", r.Addr().String(), &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
}

func hello(c net.Conn) (int, error) {
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte("GET /relay/v1/hello HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
		return 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}

// closedByPeer reports whether the other side closes the connection within d.
func closedByPeer(c net.Conn, d time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(d))
	_, err := c.Read(make([]byte, 1))
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return false
	}
	return err != nil
}

// A client that connects and sends nothing is dropped when the handshake
// deadline passes, and its slot is free again.
func TestSilentConnectionIsDroppedAtTheHandshakeDeadline(t *testing.T) {
	r, logs := startForTest(t, Options{HandshakeTimeout: 300 * time.Millisecond, MaxConns: 2})
	var silent []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("tcp", r.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		silent = append(silent, c)
	}
	// Both slots are taken by silent sockets: a real client is turned away...
	if c, err := dialTLS(t, r); err == nil {
		c.Close()
		t.Fatal("a third connection got through while two silent ones held the slots")
	}
	// ...and not for good: after the deadline the silent ones are cut.
	for i, c := range silent {
		if !closedByPeer(c, 3*time.Second) {
			t.Fatalf("silent connection %d was not dropped", i)
		}
	}
	c, err := dialTLS(t, r)
	if err != nil {
		t.Fatalf("slots were not given back: %v", err)
	}
	defer c.Close()
	if code, err := hello(c); err != nil || code != 200 {
		t.Fatalf("hello: %d %v", code, err)
	}
	if !strings.Contains(logs.String(), "too many connections") || !strings.Contains(logs.String(), "handshake") {
		t.Errorf("limits were not logged:\n%s", logs)
	}
}

// The deadline is only for the handshake: an established connection can stay
// quiet far longer than HandshakeTimeout (a long PCM stream, a big upload) and
// still works; it keeps its slot until it is closed.
func TestEstablishedConnectionIsNotCut(t *testing.T) {
	r, _ := startForTest(t, Options{HandshakeTimeout: 200 * time.Millisecond, MaxConns: 1})
	c, err := dialTLS(t, r)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	time.Sleep(700 * time.Millisecond) // 3.5 x the handshake deadline
	if code, err := hello(c); err != nil || code != 200 {
		t.Fatalf("after a quiet spell: %d %v", code, err)
	}
	// The one slot is still in use by this connection...
	if c2, err := dialTLS(t, r); err == nil {
		c2.Close()
		t.Fatal("the limit of 1 was not enforced")
	}
	// ...and closing it frees the slot.
	c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c3, err := dialTLS(t, r)
		if err == nil {
			c3.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot never came back: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The defaults leave room for a household and are not zero.
func TestDefaultLimits(t *testing.T) {
	if DefaultMaxConns < 32 || DefaultMaxConns > 256 {
		t.Errorf("DefaultMaxConns = %d", DefaultMaxConns)
	}
	if DefaultHandshakeTimeout < 3*time.Second || DefaultHandshakeTimeout > 30*time.Second {
		t.Errorf("DefaultHandshakeTimeout = %v", DefaultHandshakeTimeout)
	}
}

// flakyListener fails the first n Accepts with a temporary error (what running
// out of file handles looks like), then behaves.
type flakyListener struct {
	net.Listener
	mu    sync.Mutex
	fails int
	calls int
}

type tempErr struct{}

func (tempErr) Error() string   { return "too many open files (test)" }
func (tempErr) Temporary() bool { return true }
func (tempErr) Timeout() bool   { return false }

func (f *flakyListener) Accept() (net.Conn, error) {
	f.mu.Lock()
	f.calls++
	fail := f.fails > 0
	if fail {
		f.fails--
	}
	f.mu.Unlock()
	if fail {
		return nil, tempErr{}
	}
	return f.Listener.Accept()
}

// A temporary Accept failure must not end the accept loop for good (P1).
func TestAcceptLoopSurvivesTemporaryFailures(t *testing.T) {
	oldStart, oldMax := acceptBackoffStart, acceptBackoffMax
	acceptBackoffStart, acceptBackoffMax = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { acceptBackoffStart, acceptBackoffMax = oldStart, oldMax })
	var fl *flakyListener
	r, logs := startForTest(t, Options{WrapListener: func(ln net.Listener) net.Listener {
		fl = &flakyListener{Listener: ln, fails: 6}
		return fl
	}})
	c, err := dialTLS(t, r)
	if err != nil {
		t.Fatalf("the relay stopped accepting after temporary errors: %v", err)
	}
	defer c.Close()
	if code, err := hello(c); err != nil || code != 200 {
		t.Fatalf("hello: %d %v", code, err)
	}
	fl.mu.Lock()
	calls := fl.calls
	fl.mu.Unlock()
	if calls < 7 {
		t.Errorf("Accept called %d times, want at least 7 (6 failures, then a success)", calls)
	}
	if !strings.Contains(logs.String(), "accept failed, retrying") {
		t.Errorf("the retry was not logged:\n%s", logs)
	}
}

// A closed listener still ends the loop (it is not a temporary failure).
func TestAcceptLoopEndsWhenTheListenerIsClosed(t *testing.T) {
	if isTemporary(net.ErrClosed) {
		t.Error("net.ErrClosed must not be retried")
	}
	if !isTemporary(tempErr{}) {
		t.Error("a temporary error must be retried")
	}
}
