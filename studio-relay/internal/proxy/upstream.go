package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ACE Music tries 23765 and takes the next free port up to 23784.
const (
	FirstUpstreamPort = 23765
	LastUpstreamPort  = 23784
)

// ErrNoUpstream means no ACE Music service answered.
var ErrNoUpstream = errors.New("no upstream service found")

// Status is what /relay/v1/status reports about the upstream.
type Status struct {
	URL       string `json:"url"`
	Reachable bool   `json:"reachable"`
	Version   string `json:"version"`
	// Readiness is /api/info's readiness: ready, warming, failed or cold. Empty
	// when the upstream is unreachable or did not say (the field is then left
	// out of the JSON, so a phone must treat "missing" as "unknown").
	Readiness string `json:"readiness,omitempty"`
}

// Upstream finds and remembers where ACE Music listens.
// The relay never starts or stops ACE Music.
type Upstream struct {
	// Ports to scan in auto mode (default 23765..23784).
	Ports []int
	// ProbeTimeout bounds each identity request.
	ProbeTimeout time.Duration
	// RetryAfterFail is the pause between scans after a scan found nothing.
	RetryAfterFail time.Duration

	fixed  *url.URL
	client *http.Client

	mu       sync.Mutex
	cur      *url.URL
	version  string
	lastFail time.Time
}

func newUpstream() *Upstream {
	return &Upstream{
		ProbeTimeout:   800 * time.Millisecond,
		RetryAfterFail: time.Second,
		client: &http.Client{Transport: &http.Transport{
			Proxy:             nil, // never through an environment proxy: this is loopback
			DisableKeepAlives: true,
		}},
	}
}

// NewAuto scans 23765..23784 for the service.
func NewAuto() *Upstream {
	u := newUpstream()
	for p := FirstUpstreamPort; p <= LastUpstreamPort; p++ {
		u.Ports = append(u.Ports, p)
	}
	return u
}

// NewFixed uses the given URL (http://127.0.0.1:PORT). Only loopback hosts
// are accepted: the relay talks to ACE Music on the same computer.
func NewFixed(raw string) (*Upstream, error) {
	base, err := ParseUpstreamURL(raw)
	if err != nil {
		return nil, err
	}
	u := newUpstream()
	u.fixed = base
	return u, nil
}

// ParseUpstreamURL validates --upstream.
func ParseUpstreamURL(raw string) (*url.URL, error) {
	base, err := url.Parse(raw)
	if err != nil || base.Scheme != "http" || base.Host == "" {
		return nil, fmt.Errorf("upstream must look like http://127.0.0.1:23765 (got %q)", raw)
	}
	if base.Path != "" && base.Path != "/" || base.RawQuery != "" || base.User != nil {
		return nil, errors.New("upstream must be a plain http://host:port")
	}
	if !isLoopbackHost(base.Hostname()) {
		return nil, errors.New("upstream must be on this computer (127.0.0.1, ::1 or localhost)")
	}
	if base.Port() == "" {
		return nil, errors.New("upstream needs a port")
	}
	if p, err := strconv.Atoi(base.Port()); err != nil || p < 1 || p > 65535 {
		return nil, errors.New("upstream port is out of range")
	}
	return &url.URL{Scheme: "http", Host: base.Host}, nil
}

func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

// HostHeader is the Host the upstream's guard accepts: 127.0.0.1:<port>.
func HostHeader(base *url.URL) string {
	return net.JoinHostPort("127.0.0.1", base.Port())
}

// Resolve returns the upstream base URL, scanning if it is not known.
func (u *Upstream) Resolve(ctx context.Context) (*url.URL, error) {
	if u.fixed != nil {
		return u.fixed, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cur != nil {
		return u.cur, nil
	}
	return u.scanLocked(ctx)
}

// Invalidate forgets a discovered address after a connection failure so the
// next request scans again. A fixed upstream is never forgotten.
func (u *Upstream) Invalidate(base *url.URL) {
	if u.fixed != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cur != nil && base != nil && u.cur.Host == base.Host {
		u.cur = nil
	}
}

func (u *Upstream) scanLocked(ctx context.Context) (*url.URL, error) {
	if !u.lastFail.IsZero() && time.Since(u.lastFail) < u.RetryAfterFail {
		return nil, ErrNoUpstream
	}
	for _, port := range u.Ports {
		base := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
		ver, err := u.probe(ctx, base)
		if err == nil {
			u.cur, u.version = base, ver
			u.lastFail = time.Time{}
			return base, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	u.lastFail = time.Now()
	return nil, ErrNoUpstream
}

// probe asks GET /api/identity and expects {"service":"acemusic"}.
func (u *Upstream) probe(ctx context.Context, base *url.URL) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, u.ProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String()+"/api/identity", nil)
	if err != nil {
		return "", err
	}
	req.Host = HostHeader(base)
	resp, err := u.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("identity: status %d", resp.StatusCode)
	}
	var id struct {
		Service string `json:"service"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&id); err != nil {
		return "", err
	}
	if id.Service != "acemusic" {
		return "", errors.New("identity: another service")
	}
	return id.Version, nil
}

// readiness asks GET /api/info and returns its "readiness" ("" if unknown).
func (u *Upstream) readiness(ctx context.Context, base *url.URL) string {
	ctx, cancel := context.WithTimeout(ctx, u.ProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String()+"/api/info", nil)
	if err != nil {
		return ""
	}
	req.Host = HostHeader(base)
	resp, err := u.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var info struct {
		Readiness string `json:"readiness"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return ""
	}
	if len(info.Readiness) > 32 { // a label, not a message
		return ""
	}
	return info.Readiness
}

// Status checks the upstream now (a fresh identity request, then /api/info for
// the readiness) and reports it.
func (u *Upstream) Status(ctx context.Context) Status {
	st := u.status(ctx)
	if st.Reachable {
		if base, err := url.Parse(st.URL); err == nil {
			st.Readiness = u.readiness(ctx, base)
		}
	}
	return st
}

func (u *Upstream) status(ctx context.Context) Status {
	if u.fixed != nil {
		ver, err := u.probe(ctx, u.fixed)
		return Status{URL: u.fixed.String(), Reachable: err == nil, Version: ver}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cur != nil {
		if ver, err := u.probe(ctx, u.cur); err == nil {
			u.version = ver
			return Status{URL: u.cur.String(), Reachable: true, Version: ver}
		}
		u.cur = nil
	}
	u.lastFail = time.Time{} // an explicit status request may scan at once
	if base, err := u.scanLocked(ctx); err == nil {
		return Status{URL: base.String(), Reachable: true, Version: u.version}
	}
	return Status{}
}
