package relay

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"
)

// Connection limits. The relay serves one household: a phone or two, each with
// a handful of connections (events polling, a PCM stream, an upload). 64 is far
// above that and still stops a flood of idle sockets from using up memory and
// file handles. The limit counts every open connection, including the ones
// still in the TLS handshake; a long PCM stream or a 300 MB upload is one
// connection that is not cut (the limit never closes an established one).
const (
	DefaultMaxConns = 64
	// DefaultHandshakeTimeout is how long a new connection may take to finish
	// the TLS handshake. net/http sets no deadline for it, so a client that
	// connects and says nothing would hold a socket forever.
	DefaultHandshakeTimeout = 10 * time.Second
)

// tlsLimitListener accepts raw connections, finishes the TLS handshake of each
// one in its own goroutine under a deadline, and hands out only connections
// whose handshake succeeded. A connection over the limit is closed at once.
type tlsLimitListener struct {
	raw       net.Listener
	cfg       *tls.Config
	hsTimeout time.Duration
	sem       chan struct{}
	onReject  func(net.Addr, string)

	results chan acceptResult
	done    chan struct{}
	once    sync.Once
}

type acceptResult struct {
	conn net.Conn
	err  error
}

func newTLSLimitListener(raw net.Listener, cfg *tls.Config, maxConns int, hsTimeout time.Duration, onReject func(net.Addr, string)) *tlsLimitListener {
	if maxConns <= 0 {
		maxConns = DefaultMaxConns
	}
	if hsTimeout <= 0 {
		hsTimeout = DefaultHandshakeTimeout
	}
	l := &tlsLimitListener{
		raw: raw, cfg: cfg, hsTimeout: hsTimeout, onReject: onReject,
		sem:     make(chan struct{}, maxConns),
		results: make(chan acceptResult),
		done:    make(chan struct{}),
	}
	go l.loop()
	return l
}

// Wait between Accept retries after a temporary failure (running out of file
// handles, a connection reset before it was accepted): it starts small, doubles,
// and stops growing at the cap, as net/http does. Variables only so a test is quick.
var (
	acceptBackoffStart = 5 * time.Millisecond
	acceptBackoffMax   = time.Second
)

// isTemporary tells a failure that may pass (EMFILE and the like, or a timeout)
// from a closed listener. Temporary is deprecated for general use, but it is how
// the net package still reports "out of descriptors" on every platform.
func isTemporary(err error) bool {
	if errors.Is(err, net.ErrClosed) {
		return false
	}
	var t interface{ Temporary() bool }
	if errors.As(err, &t) && t.Temporary() {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (l *tlsLimitListener) loop() {
	var wait time.Duration
	for {
		c, err := l.raw.Accept()
		if err != nil {
			if isTemporary(err) {
				if wait == 0 {
					wait = acceptBackoffStart
				} else if wait *= 2; wait > acceptBackoffMax {
					wait = acceptBackoffMax
				}
				if l.onReject != nil {
					l.onReject(l.Addr(), "accept failed, retrying: "+err.Error())
				}
				select {
				case <-time.After(wait):
					continue
				case <-l.done:
					return
				}
			}
			select {
			case l.results <- acceptResult{err: err}:
			case <-l.done:
			}
			return
		}
		wait = 0
		select {
		case l.sem <- struct{}{}:
		default:
			if l.onReject != nil {
				l.onReject(c.RemoteAddr(), "too many connections")
			}
			_ = c.Close()
			continue
		}
		go l.handshake(c)
	}
}

func (l *tlsLimitListener) handshake(c net.Conn) {
	tc := tls.Server(c, l.cfg)
	_ = c.SetDeadline(time.Now().Add(l.hsTimeout))
	if err := tc.Handshake(); err != nil {
		if l.onReject != nil {
			l.onReject(c.RemoteAddr(), "TLS handshake failed or timed out")
		}
		_ = c.Close()
		<-l.sem
		return
	}
	_ = c.SetDeadline(time.Time{}) // the handshake deadline must not cut a long stream
	lc := &limitedConn{Conn: tc, release: func() { <-l.sem }}
	select {
	case l.results <- acceptResult{conn: lc}:
	case <-l.done:
		_ = lc.Close()
	}
}

// Accept returns the next connection whose TLS handshake is done.
func (l *tlsLimitListener) Accept() (net.Conn, error) {
	select {
	case r := <-l.results:
		return r.conn, r.err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close stops accepting. Connections already handed out stay open.
func (l *tlsLimitListener) Close() error {
	var err error
	l.once.Do(func() {
		close(l.done)
		err = l.raw.Close()
	})
	return err
}

func (l *tlsLimitListener) Addr() net.Addr { return l.raw.Addr() }

// limitedConn gives its slot back exactly once, when it is closed.
type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
