// Package relay wires the parts together: settings folder, certificate,
// pairing, authentication, upstream discovery and the TLS server.
package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"studiorelay/internal/auth"
	"studiorelay/internal/certs"
	"studiorelay/internal/config"
	"studiorelay/internal/netguard"
	"studiorelay/internal/pairing"
	"studiorelay/internal/proxy"
	"studiorelay/internal/server"
)

// Default listening range.
const (
	FirstPort = 23800
	LastPort  = 23809
)

// Options for Start.
type Options struct {
	// Dir is the settings folder (cert.pem, key.pem, devices.json, relay_id).
	Dir string
	// Listen is "host:port". Empty means ":23800", then the next free port up to 23809.
	Listen string
	// Upstream is a fixed http://127.0.0.1:PORT. Empty means: find ACE Music on 23765-23784.
	Upstream string
	Version  string
	Logger   *slog.Logger
	Clock    func() time.Time
	// IPs go into the certificate SAN and the pairing URI. nil means: the address in Listen
	// when it names one (for example 127.0.0.1), otherwise the computer's LAN addresses.
	IPs []net.IP
	// Name is the PC's name shown in the app (default: the host name).
	Name         string
	ProxyOptions proxy.Options
	// OnPaired is called after a phone has paired.
	OnPaired func(config.Device)
	// MaxConns caps open connections (default 64); HandshakeTimeout bounds the
	// TLS handshake of a new one (default 10 s). Zero means the default.
	MaxConns         int
	HandshakeTimeout time.Duration
	// WrapListener, if set, wraps the raw TCP listener before the address guard
	// (tests use it to fake a remote address). Production leaves it nil.
	WrapListener func(net.Listener) net.Listener
}

// Relay is a running (or ready to run) relay.
type Relay struct {
	Store    *config.Store
	Pairing  *pairing.Manager
	Upstream *proxy.Upstream
	Pin      string
	Port     int
	IPs      []net.IP
	Name     string
	Dir      string
	// CertCreated and CertReissued tell what happened to the certificate at start.
	CertCreated  bool
	CertReissued bool

	log *slog.Logger
	srv *http.Server
	ln  net.Listener

	ipMu   sync.RWMutex
	curIPs []net.IP // nil until SetIPs; then these replace IPs in new pairing URIs
}

// CurrentIPs are the addresses new pairing URIs carry: the ones given to SetIPs,
// or the ones the relay started with.
func (r *Relay) CurrentIPs() []net.IP {
	r.ipMu.RLock()
	defer r.ipMu.RUnlock()
	if r.curIPs != nil {
		return r.curIPs
	}
	return r.IPs
}

// SetIPs replaces the addresses used in pairing URIs made from now on (the
// computer's address changed while the relay was running). The certificate is
// not made again: phones check its public key pin, not the address in it.
func (r *Relay) SetIPs(ips []net.IP) {
	r.ipMu.Lock()
	defer r.ipMu.Unlock()
	if ips == nil {
		ips = []net.IP{}
	}
	r.curIPs = ips
}

// Start prepares everything and begins listening (call Serve to accept).
func Start(o Options) (*Relay, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Dir == "" {
		d, err := config.DefaultDir()
		if err != nil {
			return nil, err
		}
		o.Dir = d
	}
	store, err := config.Open(o.Dir, o.Clock)
	if err != nil {
		return nil, err
	}
	ips := o.IPs
	if ips == nil {
		ips = IPsForListen(o.Listen)
	}
	cert, err := certs.LoadOrCreate(o.Dir, ips, o.Clock())
	if err != nil {
		return nil, err
	}

	var up *proxy.Upstream
	if o.Upstream != "" {
		up, err = proxy.NewFixed(o.Upstream)
		if err != nil {
			return nil, err
		}
	} else {
		up = proxy.NewAuto()
	}

	ln, err := listen(o.Listen)
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if o.WrapListener != nil {
		ln = o.WrapListener(ln)
	}

	name := o.Name
	if name == "" {
		name, _ = os.Hostname()
	}
	r := &Relay{
		Store: store, Pairing: pairing.NewManager(o.Clock), Upstream: up, Pin: cert.Pin,
		Port: port, IPs: ips, Name: name, Dir: o.Dir,
		CertCreated: cert.Created, CertReissued: cert.Reissued, log: o.Logger,
	}

	guarded := netguard.Wrap(ln, func(a net.Addr) {
		o.Logger.Warn("connection refused: source address is not on a local network", "from", a.String())
	})
	// TLS handshake under a deadline and a cap on open connections (limits.go).
	tlsLn := newTLSLimitListener(guarded, &tls.Config{
		Certificates: []tls.Certificate{cert.Certificate},
		MinVersion:   tls.VersionTLS13,
	}, o.MaxConns, o.HandshakeTimeout, func(a net.Addr, why string) {
		o.Logger.Warn("connection closed", "reason", why, "from", a.String())
	})
	r.ln = tlsLn

	limiter := auth.NewLimiter(o.Clock)
	authn := &auth.Authenticator{Store: store, Limiter: limiter}
	handler := server.Handler(server.Deps{
		Version: o.Version, Store: store, Pairing: r.Pairing, Auth: authn, Upstream: up,
		Proxy: proxy.New(up, o.ProxyOptions), Logger: o.Logger, OnPaired: o.OnPaired,
	})
	r.srv = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: server.ReadHeaderTimeout,
		IdleTimeout:       server.IdleTimeout,
		MaxHeaderBytes:    server.MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(o.Logger.Handler(), slog.LevelDebug),
	}
	return r, nil
}

func listen(addr string) (net.Listener, error) {
	if addr != "" {
		return net.Listen("tcp", addr)
	}
	var lastErr error
	for p := FirstPort; p <= LastPort; p++ {
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err == nil {
			return ln, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("ports %d-%d are all busy: %w", FirstPort, LastPort, lastErr)
}

// Serve accepts connections until Shutdown. It returns nil after a Shutdown.
func (r *Relay) Serve() error {
	err := r.srv.Serve(r.ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops listening and waits for requests to end (up to ctx).
func (r *Relay) Shutdown(ctx context.Context) error {
	err := r.srv.Shutdown(ctx)
	if err != nil {
		_ = r.srv.Close()
	}
	return err
}

// Addr is where the relay listens.
func (r *Relay) Addr() net.Addr { return r.ln.Addr() }

// OpenPairing starts a 10-minute window and returns the URI for the QR code.
func (r *Relay) OpenPairing() (pairing.URI, time.Time, error) {
	code, expires, err := r.Pairing.Open()
	if err != nil {
		return pairing.URI{}, time.Time{}, err
	}
	return r.URIFor(code), expires, nil
}

// URIFor builds the pairing URI for a code.
func (r *Relay) URIFor(code string) pairing.URI {
	hosts := make([]string, 0, pairing.MaxHosts)
	for _, ip := range r.CurrentIPs() {
		if len(hosts) == pairing.MaxHosts {
			break
		}
		hosts = append(hosts, ip.String())
	}
	name := r.Name
	if len([]rune(name)) > pairing.MaxName {
		name = string([]rune(name)[:pairing.MaxName])
	}
	return pairing.URI{Version: pairing.URIVersion, Hosts: hosts, Port: r.Port, Code: code, Pin: r.Pin, Name: name}
}
