// Package appui is the relay's "app form": a small page that only this computer
// can open (127.0.0.1), showing the pairing QR code, the state of ACE Music and
// the paired phones, with buttons to make a new QR code and to stop the relay.
//
// The page is a local web server, so everything that could let another web page
// or another program on this computer drive it is closed:
//   - the Host header must be 127.0.0.1:<port> or localhost:<port> (DNS rebinding);
//   - every request must carry the key k (128 random bits made at start, compared
//     in constant time);
//   - writing requests are POST and must come from this very page (Origin);
//   - no CORS headers, a Content-Security-Policy that allows only this origin and
//     no inline script or style, nosniff, no caching.
package appui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"studiorelay/internal/qr"
)

// Port range for the page.
const (
	FirstPort = 23810
	LastPort  = 23819
)

// AppName is what /api/ping answers, so a second start can tell "my page" from
// some other program that happens to hold the port.
const AppName = "studio-relay-app"

//go:embed web/index.html web/app.js web/strings.js web/app.css web/logo.svg
var webFS embed.FS

// Snapshot is what the page shows. It is the JSON of /api/state.
type Snapshot struct {
	Version   string `json:"version"`
	PCName    string `json:"pc_name"`
	Paired    int    `json:"paired"`
	NoAddress bool   `json:"no_address"`
	// AddrChanged is true when this computer's address changed after the QR code was made.
	AddrChanged bool        `json:"addr_changed"`
	Pairing     PairingInfo `json:"pairing"`
	ACE         ACEInfo     `json:"ace"`
	// MDNS is "on", "off" (switched off by the user) or "error".
	MDNS string `json:"mdns"`
	// Devices are the registered phones. It never carries a token or its hash.
	Devices []DeviceInfo `json:"devices"`
	// DevicesError is true when the record of phones (devices.json) could not be
	// read: the list is empty then, but "none yet" would be wrong, and the relay
	// refuses every phone until it can be read again.
	DevicesError bool `json:"devices_error"`
}

// DeviceInfo is one registered phone as the page shows it. ID is the short id
// that "revoke" takes; there is deliberately no field for the token or its hash.
type DeviceInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Created and LastSeen are local dates (2006-01-02); LastSeen is "" when unknown.
	Created  string `json:"created"`
	LastSeen string `json:"last_seen"`
}

// PairingInfo describes the open pairing window, if any.
type PairingInfo struct {
	Open bool `json:"open"`
	// URI is the text inside the QR code (empty when closed).
	URI       string `json:"uri"`
	ExpiresIn int    `json:"expires_in"` // seconds
	// Serial changes with every new code; the page uses it to reload the picture.
	Serial int64 `json:"serial"`
}

// ACEInfo is the state of ACE Music as the relay sees it.
type ACEInfo struct {
	Reachable bool `json:"reachable"`
	// Readiness is ready, warming, failed, cold or "" (not said).
	Readiness string `json:"readiness"`
}

// Backend is what the page controls. The relay program implements it.
type Backend interface {
	Snapshot(ctx context.Context) Snapshot
	// RenewPairing opens a new pairing window (replacing the old code).
	RenewPairing() error
	// PairingURI is the text for the QR code, while a window is open.
	PairingURI() (string, bool)
	// Devices lists the registered phones, oldest first.
	// The error means the record of phones could not be read (the list is empty then).
	Devices() ([]DeviceInfo, error)
	// RevokeDevice removes a phone by id (the same path as `studio-relay revoke`:
	// its token stops working at once). It reports whether one was removed.
	RevokeDevice(id string) (bool, error)
	// Stop shuts the relay down (it is called after the answer was sent).
	Stop()
}

// Deps for New.
type Deps struct {
	Key     string // the k value
	Port    int    // the port the page listens on (for the Host check)
	Version string
	Backend Backend
}

// NewKey makes a 128-bit random key as 32 hex characters.
func NewKey() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Listen takes the first free port in 23810-23819 on 127.0.0.1 only.
func Listen() (net.Listener, int, error) {
	var last error
	for p := FirstPort; p <= LastPort; p++ {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
		if err == nil {
			return ln, p, nil
		}
		last = err
	}
	return nil, 0, fmt.Errorf("ports %d-%d are all busy: %w", FirstPort, LastPort, last)
}

// URL is the address to open in the browser.
func URL(port int, key string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/?k=%s", port, key)
}

// csp allows only this origin. There is no 'unsafe-inline': the page has no
// inline script or style (the JS and the CSS are separate files).
const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

type handler struct {
	d     Deps
	hosts [2]string
	index string
	mux   *http.ServeMux
}

// New builds the page's http.Handler.
func New(d Deps) (http.Handler, error) {
	if len(d.Key) < 32 || d.Backend == nil || d.Port <= 0 {
		return nil, errors.New("appui: Key (at least 32 characters), Port and Backend are required")
	}
	raw, err := webFS.ReadFile("web/index.html")
	if err != nil {
		return nil, err
	}
	h := &handler{
		d:     d,
		hosts: [2]string{"127.0.0.1:" + strconv.Itoa(d.Port), "localhost:" + strconv.Itoa(d.Port)},
		index: strings.ReplaceAll(string(raw), "{{K}}", d.Key),
		mux:   http.NewServeMux(),
	}
	h.mux.HandleFunc("GET /{$}", h.serveIndex)
	h.mux.HandleFunc("GET /app.js", h.static("web/app.js", "text/javascript; charset=utf-8"))
	h.mux.HandleFunc("GET /strings.js", h.static("web/strings.js", "text/javascript; charset=utf-8"))
	h.mux.HandleFunc("GET /app.css", h.static("web/app.css", "text/css; charset=utf-8"))
	h.mux.HandleFunc("GET /logo.svg", h.static("web/logo.svg", "image/svg+xml"))
	h.mux.HandleFunc("GET /api/ping", h.ping)
	h.mux.HandleFunc("GET /api/state", h.state)
	h.mux.HandleFunc("GET /qr.svg", h.qrSVG)
	h.mux.HandleFunc("POST /api/pair", h.pair)
	h.mux.HandleFunc("POST /api/revoke", h.revoke)
	h.mux.HandleFunc("POST /api/stop", h.stopPost)
	return h, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", csp)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "no-store")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Frame-Options", "DENY")
	// 1. Host: only the page's own address (rebinding to another name is refused).
	if !h.hostOK(r.Host) {
		deny(w)
		return
	}
	// 2. The key, in constant time.
	if !h.keyOK(r.URL.Query().Get("k")) {
		deny(w)
		return
	}
	// 3. Writing requests must come from this page.
	if r.Method == http.MethodPost && !h.originOK(r) {
		deny(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	h.mux.ServeHTTP(w, r)
}

func deny(w http.ResponseWriter) {
	http.Error(w, "forbidden", http.StatusForbidden)
}

func (h *handler) hostOK(host string) bool {
	return host == h.hosts[0] || strings.EqualFold(host, h.hosts[1])
}

func (h *handler) keyOK(k string) bool {
	return subtle.ConstantTimeCompare([]byte(k), []byte(h.d.Key)) == 1
}

// originOK: the browser sends Origin on every POST; it must be this page's own
// origin. A request without Origin, or from another site, is refused.
func (h *handler) originOK(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin != "http://"+h.hosts[0] && !strings.EqualFold(origin, "http://"+h.hosts[1]) {
		return false
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" {
		return false
	}
	return true
}

func (h *handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(h.index))
}

func (h *handler) static(name, ctype string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := webFS.ReadFile(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", ctype)
		_, _ = w.Write(b)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func (h *handler) ping(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"app": AppName, "version": h.d.Version})
}

func (h *handler) state(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	s := h.d.Backend.Snapshot(ctx)
	s.Version = h.d.Version
	var derr error
	s.Devices, derr = h.d.Backend.Devices()
	s.DevicesError = derr != nil // the message itself is not sent (it may hold a path)
	if s.Devices == nil {
		s.Devices = []DeviceInfo{}
	}
	if !s.Pairing.Open { // never hand out a stale code
		s.Pairing.URI = ""
		s.Pairing.ExpiresIn = 0
	}
	writeJSON(w, s)
}

func (h *handler) qrSVG(w http.ResponseWriter, r *http.Request) {
	uri, ok := h.d.Backend.PairingURI()
	if !ok {
		http.NotFound(w, r)
		return
	}
	m, err := qr.Matrix(uri)
	if err != nil {
		http.Error(w, "cannot draw the code", http.StatusInternalServerError)
		return
	}
	svg, err := qr.SVG(m)
	if err != nil {
		http.Error(w, "cannot draw the code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	_, _ = w.Write(svg)
}

func (h *handler) pair(w http.ResponseWriter, r *http.Request) {
	if err := h.d.Backend.RenewPairing(); err != nil {
		w.WriteHeader(http.StatusConflict)
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// deviceIDRe is the shape of an id made by the store (4 random bytes, hex).
var deviceIDRe = regexp.MustCompile(`^[0-9a-f]{8}$`)

// revoke takes {"id":"<8 hex>"} in the body. The key, Host and Origin were
// checked before. The id is checked here, so nothing odd reaches the store.
func (h *handler) revoke(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		writeJSON(w, map[string]any{"ok": false, "error": "content type must be application/json"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() || !deviceIDRe.MatchString(req.ID) {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"ok": false, "error": "bad request"})
		return
	}
	removed, err := h.d.Backend.RevokeDevice(req.ID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, map[string]any{"ok": false, "error": "could not save the change"})
		return
	}
	if !removed {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, map[string]any{"ok": false, "error": "no such phone"})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *handler) stopPost(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	// After the answer has been sent, so the page can show that the relay stopped.
	go func() {
		time.Sleep(200 * time.Millisecond)
		h.d.Backend.Stop()
	}()
}
