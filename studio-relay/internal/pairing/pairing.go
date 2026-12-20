// Package pairing issues the one-time pairing code and builds and reads the
// studiorelay:// URI that the QR code carries.
package pairing

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// WindowTTL is how long a pairing window stays open.
	WindowTTL = 10 * time.Minute
	// MaxAttempts is how many wrong codes close the window.
	MaxAttempts = 5
	// CodeBytes is 128 bits.
	CodeBytes = 16
)

var (
	// ErrClosed means no pairing window is open (never opened, used, expired, or too many tries).
	ErrClosed = errors.New("pairing window is closed")
	// ErrInvalid means the code did not match.
	ErrInvalid = errors.New("pairing code is wrong")
)

// Manager holds at most one pairing code at a time.
type Manager struct {
	clock func() time.Time

	mu       sync.Mutex
	code     string
	expires  time.Time
	attempts int
	open     bool
}

// NewManager makes a manager. clock may be nil.
func NewManager(clock func() time.Time) *Manager {
	if clock == nil {
		clock = time.Now
	}
	return &Manager{clock: clock}
}

// NewCode returns 128 random bits as base64url (22 characters).
func NewCode() (string, error) {
	b := make([]byte, CodeBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Open starts a window with a fresh code, replacing any earlier one.
func (m *Manager) Open() (code string, expires time.Time, err error) {
	code, err = NewCode()
	if err != nil {
		return "", time.Time{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.code = code
	m.expires = m.clock().Add(WindowTTL)
	m.attempts = 0
	m.open = true
	return code, m.expires, nil
}

// Close ends the window.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closeLocked()
}

func (m *Manager) closeLocked() {
	m.open = false
	m.code = ""
}

// IsOpen reports whether a window is open now.
func (m *Manager) IsOpen() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked()
	return m.open
}

// Expires returns the closing time of the open window.
func (m *Manager) Expires() (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked()
	return m.expires, m.open
}

func (m *Manager) expireLocked() {
	if m.open && !m.clock().Before(m.expires) {
		m.closeLocked()
	}
}

// Redeem checks a code. A right code closes the window at once (one use only);
// the check and the close are one step under a lock, so two requests with the
// same code cannot both succeed. A wrong code counts; the fifth closes the window.
func (m *Manager) Redeem(code string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked()
	if !m.open {
		return ErrClosed
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(m.code)) == 1 {
		m.closeLocked()
		return nil
	}
	m.attempts++
	if m.attempts >= MaxAttempts {
		m.closeLocked()
	}
	return ErrInvalid
}

// ---- URI ----

// Scheme and the fixed parts of the pairing URI.
const (
	Scheme     = "studiorelay"
	URIHost    = "pair"
	URIVersion = 1
	MaxHosts   = 4
	MaxName    = 64
)

var (
	codeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)
	pinRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// URI is the content of the pairing QR code.
type URI struct {
	Version int
	Hosts   []string // IP addresses
	Port    int
	Code    string
	Pin     string
	Name    string
}

// String builds studiorelay://pair?v=1&h=…&p=…&c=…&f=…&n=… .
func (u URI) String() string {
	hosts := make([]string, len(u.Hosts))
	for i, h := range u.Hosts {
		hosts[i] = esc(h)
	}
	var b strings.Builder
	b.WriteString(Scheme + "://" + URIHost + "?v=" + strconv.Itoa(u.Version))
	b.WriteString("&h=" + strings.Join(hosts, ","))
	b.WriteString("&p=" + strconv.Itoa(u.Port))
	b.WriteString("&c=" + esc(u.Code))
	b.WriteString("&f=" + esc(u.Pin))
	if u.Name != "" {
		b.WriteString("&n=" + esc(u.Name))
	}
	return b.String()
}

// ParseURI reads and strictly validates a pairing URI.
func ParseURI(s string) (URI, error) {
	var zero URI
	if len(s) > 1024 {
		return zero, errors.New("uri too long")
	}
	parsed, err := url.Parse(s)
	if err != nil {
		return zero, errors.New("not a URL")
	}
	if parsed.Scheme != Scheme {
		return zero, errors.New("wrong scheme")
	}
	if parsed.Host != URIHost || (parsed.Path != "" && parsed.Path != "/") || parsed.User != nil || parsed.Fragment != "" {
		return zero, errors.New("wrong target")
	}
	q, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return zero, errors.New("bad query")
	}
	get := func(key string, required bool) (string, error) {
		vals := q[key]
		switch len(vals) {
		case 0:
			if required {
				return "", errors.New("missing " + key)
			}
			return "", nil
		case 1:
			return vals[0], nil
		}
		return "", errors.New("duplicate " + key)
	}

	var u URI
	v, err := get("v", true)
	if err != nil {
		return zero, err
	}
	if v != strconv.Itoa(URIVersion) {
		return zero, errors.New("unsupported version")
	}
	u.Version = URIVersion

	h, err := get("h", true)
	if err != nil {
		return zero, err
	}
	if h == "" {
		return zero, errors.New("empty h")
	}
	parts := strings.Split(h, ",")
	if len(parts) > MaxHosts {
		return zero, errors.New("too many hosts")
	}
	for _, p := range parts {
		addr, err := netip.ParseAddr(p)
		if err != nil || addr.Zone() != "" {
			return zero, errors.New("bad host")
		}
		u.Hosts = append(u.Hosts, p)
	}

	ps, err := get("p", true)
	if err != nil {
		return zero, err
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != ps {
		return zero, errors.New("bad port")
	}
	u.Port = port

	c, err := get("c", true)
	if err != nil {
		return zero, err
	}
	if !codeRe.MatchString(c) {
		return zero, errors.New("bad code")
	}
	u.Code = c

	f, err := get("f", true)
	if err != nil {
		return zero, err
	}
	if !pinRe.MatchString(f) {
		return zero, errors.New("bad pin")
	}
	u.Pin = f

	n, err := get("n", false)
	if err != nil {
		return zero, err
	}
	if len([]rune(n)) > MaxName {
		return zero, errors.New("name too long")
	}
	for _, r := range n {
		if unicode.IsControl(r) {
			return zero, errors.New("bad name")
		}
	}
	u.Name = n
	return u, nil
}

// esc percent-encodes a query value; spaces become %20, not "+", so that every
// URI parser reads them the same way.
func esc(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
