// Package auth issues device tokens, checks Bearer tokens in constant time and
// limits repeated failures per source address.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"studiorelay/internal/apierr"
	"studiorelay/internal/config"
)

const (
	// MaxFailures failures within Window block an address for BlockFor.
	MaxFailures = 20
	Window      = 10 * time.Minute
	BlockFor    = 10 * time.Minute
	// TokenBytes is 256 bits.
	TokenBytes = 32
)

// NewToken returns a device token (base64url, 43 characters) and the SHA-256
// (hex) that is stored in devices.json.
func NewToken() (token, sha256hex string, err error) {
	b := make([]byte, TokenBytes)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken is the stored form of a token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ParseBearer reads "Authorization: Bearer <token>". The scheme is matched
// case-insensitively (RFC 9110); exactly one space must follow.
func ParseBearer(header string) (string, bool) {
	const prefix = "bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	tok := header[len(prefix):]
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") {
		return "", false
	}
	return tok, true
}

// ---- failure limiter ----

type entry struct {
	count        int
	windowStart  time.Time
	blockedUntil time.Time
}

// Limiter counts failures per source address.
type Limiter struct {
	clock func() time.Time

	mu      sync.Mutex
	entries map[string]*entry
}

// NewLimiter makes a limiter; clock may be nil.
func NewLimiter(clock func() time.Time) *Limiter {
	if clock == nil {
		clock = time.Now
	}
	return &Limiter{clock: clock, entries: map[string]*entry{}}
}

// Allow reports whether the address may try; if not, how long to wait.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		return true, 0
	}
	now := l.clock()
	if now.Before(e.blockedUntil) {
		return false, e.blockedUntil.Sub(now)
	}
	return true, 0
}

// Fail records a failure. The MaxFailures-th failure in a window blocks the address.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if len(l.entries) > 4096 {
		l.pruneLocked(now)
	}
	e := l.entries[key]
	if e == nil {
		e = &entry{windowStart: now}
		l.entries[key] = e
	}
	if now.Sub(e.windowStart) >= Window {
		e.count = 0
		e.windowStart = now
	}
	e.count++
	if e.count >= MaxFailures {
		e.blockedUntil = now.Add(BlockFor)
		e.count = 0
		e.windowStart = now
	}
}

func (l *Limiter) pruneLocked(now time.Time) {
	for k, e := range l.entries {
		if now.After(e.blockedUntil) && now.Sub(e.windowStart) >= Window {
			delete(l.entries, k)
		}
	}
}

// ClientKey is the limiter key for a request: the source IP without port.
func ClientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().WithZone("").String()
	}
	return host
}

// ---- middleware ----

type ctxKey struct{}

// DeviceFrom returns the device that authenticated the request.
func DeviceFrom(ctx context.Context) (config.Device, bool) {
	d, ok := ctx.Value(ctxKey{}).(config.Device)
	return d, ok
}

// Authenticator checks tokens against the device store.
type Authenticator struct {
	Store   *config.Store
	Limiter *Limiter
}

// Block answers 429 if the address is blocked and reports whether it did.
func (a *Authenticator) Block(w http.ResponseWriter, r *http.Request) bool {
	ok, wait := a.Limiter.Allow(ClientKey(r))
	if ok {
		return false
	}
	secs := int(wait.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	apierr.Write(w, http.StatusTooManyRequests, apierr.RateLimited, "too many failed attempts, try later")
	return true
}

// Require wraps next: only a request with a valid device token gets through.
// A blocked address gets 429 before the token is looked at; a missing or wrong
// token counts as a failure and gets 401.
func (a *Authenticator) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.Block(w, r) {
			return
		}
		tok, ok := ParseBearer(r.Header.Get("Authorization"))
		if ok {
			if dev, found := a.Store.Find(HashToken(tok)); found {
				a.Store.Touch(dev.ID)
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, dev)))
				return
			}
		}
		a.Limiter.Fail(ClientKey(r))
		w.Header().Set("WWW-Authenticate", "Bearer")
		apierr.Write(w, http.StatusUnauthorized, apierr.Unauthorized, "missing or invalid token")
	})
}
