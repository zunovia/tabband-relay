package appui

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeBackend struct {
	snap      Snapshot
	uri       string
	open      bool
	renewed   atomic.Int32
	stopped   chan struct{}
	failNew   bool
	devices   []DeviceInfo
	revoked   []string
	revokeErr error
	// devicesErr makes Devices fail (devices.json unreadable)
	devicesErr error
}

func (f *fakeBackend) Snapshot(ctx context.Context) Snapshot { return f.snap }
func (f *fakeBackend) RenewPairing() error {
	if f.failNew {
		return errors.New("no address")
	}
	f.renewed.Add(1)
	return nil
}
func (f *fakeBackend) Devices() ([]DeviceInfo, error) {
	if f.devicesErr != nil {
		return nil, f.devicesErr
	}
	return f.devices, nil
}
func (f *fakeBackend) RevokeDevice(id string) (bool, error) {
	if f.revokeErr != nil {
		return false, f.revokeErr
	}
	for i, d := range f.devices {
		if d.ID == id {
			f.devices = append(append([]DeviceInfo(nil), f.devices[:i]...), f.devices[i+1:]...)
			f.revoked = append(f.revoked, id)
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeBackend) PairingURI() (string, bool) { return f.uri, f.open }
func (f *fakeBackend) Stop()                      { close(f.stopped) }

const testKey = "0123456789abcdef0123456789abcdef"
const testPort = 23811

func newTest(t *testing.T) (http.Handler, *fakeBackend) {
	t.Helper()
	fb := &fakeBackend{stopped: make(chan struct{})}
	fb.uri = "studiorelay://pair?v=1&h=192.168.1.20&p=23800&c=0123456789abcdefghijkl&f=0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	fb.open = true
	fb.snap = Snapshot{PCName: "PC", Paired: 0, Pairing: PairingInfo{Open: true, URI: fb.uri, ExpiresIn: 590, Serial: 1}, ACE: ACEInfo{Reachable: true, Readiness: "ready"}, MDNS: "on"}
	h, err := New(Deps{Key: testKey, Port: testPort, Version: "test", Backend: fb})
	if err != nil {
		t.Fatal(err)
	}
	return h, fb
}

func do(h http.Handler, method, path, host string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const goodHost = "127.0.0.1:23811"

var goodOrigin = map[string]string{"Origin": "http://127.0.0.1:23811"}

func TestHostIsChecked(t *testing.T) {
	h, _ := newTest(t)
	for _, host := range []string{"evil.example:23811", "127.0.0.1", "127.0.0.1:23812", "localhost", "[::1]:23811", "127.0.0.1:23811.evil.com", "192.168.1.20:23811", ""} {
		for _, p := range []string{"/?k=" + testKey, "/api/state?k=" + testKey, "/app.js?k=" + testKey} {
			if w := do(h, "GET", p, host, nil); w.Code != 403 {
				t.Errorf("Host %q %s: %d, want 403", host, p, w.Code)
			}
		}
	}
	for _, host := range []string{"127.0.0.1:23811", "localhost:23811", "LOCALHOST:23811"} {
		if w := do(h, "GET", "/api/state?k="+testKey, host, nil); w.Code != 200 {
			t.Errorf("Host %q: %d, want 200", host, w.Code)
		}
	}
}

func TestKeyIsRequiredEverywhere(t *testing.T) {
	h, _ := newTest(t)
	paths := []string{"/", "/app.js", "/strings.js", "/app.css", "/logo.svg", "/api/ping", "/api/state", "/qr.svg"}
	for _, p := range paths {
		for _, q := range []string{"", "?k=", "?k=wrong", "?k=" + testKey[:31], "?k=" + testKey + "0", "?K=" + testKey, "?k=" + strings.ToUpper(testKey)} {
			if w := do(h, "GET", p+q, goodHost, nil); w.Code != 403 {
				t.Errorf("GET %s%s: %d, want 403", p, q, w.Code)
			}
		}
		if w := do(h, "GET", p+"?k="+testKey, goodHost, nil); w.Code != 200 {
			t.Errorf("GET %s with the key: %d, want 200", p, w.Code)
		}
	}
	for _, p := range []string{"/api/pair", "/api/stop", "/api/revoke"} {
		if w := do(h, "POST", p, goodHost, goodOrigin); w.Code != 403 {
			t.Errorf("POST %s without a key: %d, want 403", p, w.Code)
		}
	}
}

func TestPostNeedsSameOrigin(t *testing.T) {
	h, fb := newTest(t)
	p := "/api/pair?k=" + testKey
	bad := []map[string]string{
		nil,
		{"Origin": "http://evil.example"},
		{"Origin": "http://127.0.0.1:23812"},
		{"Origin": "https://127.0.0.1:23811"},
		{"Origin": "null"},
		{"Origin": "http://127.0.0.1:23811", "Sec-Fetch-Site": "cross-site"},
		{"Origin": "http://127.0.0.1:23811", "Sec-Fetch-Site": "same-site"},
	}
	for _, hd := range bad {
		if w := do(h, "POST", p, goodHost, hd); w.Code != 403 {
			t.Errorf("POST with %v: %d, want 403", hd, w.Code)
		}
	}
	if fb.renewed.Load() != 0 {
		t.Fatal("a refused POST changed something")
	}
	for _, hd := range []map[string]string{goodOrigin, {"Origin": "http://localhost:23811"}, {"Origin": "http://127.0.0.1:23811", "Sec-Fetch-Site": "same-origin"}} {
		if w := do(h, "POST", p, goodHost, hd); w.Code != 200 {
			t.Errorf("POST with %v: %d, want 200", hd, w.Code)
		}
	}
	// a localhost Host with a localhost Origin is fine too
	if w := do(h, "POST", p, "localhost:23811", map[string]string{"Origin": "http://localhost:23811"}); w.Code != 200 {
		t.Errorf("localhost POST: %d", w.Code)
	}
	// writing needs POST: a GET to a writing path, and a POST to a reading path, are refused
	if w := do(h, "GET", p, goodHost, nil); w.Code != 405 {
		t.Errorf("GET /api/pair: %d, want 405", w.Code)
	}
	if w := do(h, "POST", "/api/state?k="+testKey, goodHost, goodOrigin); w.Code != 405 {
		t.Errorf("POST /api/state: %d, want 405", w.Code)
	}
	if w := do(h, "PUT", p, goodHost, goodOrigin); w.Code == 200 {
		t.Error("PUT accepted")
	}
}

func TestPairFailureIsReported(t *testing.T) {
	h, fb := newTest(t)
	fb.failNew = true
	w := do(h, "POST", "/api/pair?k="+testKey, goodHost, goodOrigin)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "no address") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestStopCallsBackendAfterAnswer(t *testing.T) {
	h, fb := newTest(t)
	w := do(h, "POST", "/api/stop?k="+testKey, goodHost, goodOrigin)
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	select {
	case <-fb.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop was not called")
	}
}

func TestHeaders(t *testing.T) {
	h, _ := newTest(t)
	for _, p := range []string{"/", "/app.js", "/strings.js", "/app.css", "/logo.svg", "/api/ping", "/api/state", "/qr.svg"} {
		w := do(h, "GET", p+"?k="+testKey, goodHost, map[string]string{"Origin": "http://evil.example"})
		hd := w.Header()
		c := hd.Get("Content-Security-Policy")
		if !strings.Contains(c, "default-src 'self'") || strings.Contains(c, "unsafe-inline") || strings.Contains(c, "unsafe-eval") || strings.Contains(c, "*") || strings.Contains(c, "data:") {
			t.Errorf("%s: CSP %q", p, c)
		}
		if hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", p)
		}
		if hd.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q", p, hd.Get("Cache-Control"))
		}
		for k := range hd {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s: CORS header %s", p, k)
			}
		}
	}
	// refusals carry the headers too, and no CORS
	w := do(h, "GET", "/", "evil.example", nil)
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("refusal headers wrong")
	}
	// a preflight is not answered with CORS
	w = do(h, "OPTIONS", "/api/pair?k="+testKey, goodHost, map[string]string{"Origin": "http://evil.example", "Access-Control-Request-Method": "POST"})
	if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Code == 200 {
		t.Errorf("OPTIONS: %d %v", w.Code, w.Header())
	}
}

func TestContentTypes(t *testing.T) {
	h, _ := newTest(t)
	want := map[string]string{"/": "text/html", "/app.js": "text/javascript", "/strings.js": "text/javascript", "/app.css": "text/css", "/logo.svg": "image/svg+xml", "/api/state": "application/json", "/qr.svg": "image/svg+xml"}
	for p, ct := range want {
		w := do(h, "GET", p+"?k="+testKey, goodHost, nil)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), ct) {
			t.Errorf("%s: %q, want %s", p, w.Header().Get("Content-Type"), ct)
		}
	}
}

// The page must work under "default-src 'self'": no inline script, no inline
// event handler, no style attribute, nothing from another origin.
func TestPageHasNothingInline(t *testing.T) {
	h, _ := newTest(t)
	body := do(h, "GET", "/?k="+testKey, goodHost, nil).Body.String()
	if strings.Contains(body, "{{K}}") || !strings.Contains(body, testKey) {
		t.Error("the key was not put into the page")
	}
	for _, m := range regexp.MustCompile(`(?is)<script\b[^>]*>(.*?)</script>`).FindAllStringSubmatch(body, -1) {
		if strings.TrimSpace(m[1]) != "" {
			t.Errorf("inline script: %q", m[1])
		}
	}
	if !regexp.MustCompile(`<script src="/strings\.js\?k=`).MatchString(body) || !regexp.MustCompile(`<script src="/app\.js\?k=`).MatchString(body) {
		t.Error("scripts are not loaded from this origin")
	}
	for _, bad := range []string{` style=`, `javascript:`, `<style`, `http://`, `https://`} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(body) {
		t.Error("inline event handler in the page")
	}
	js := do(h, "GET", "/app.js?k="+testKey, goodHost, nil).Body.String()
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "setTimeout(\""} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
	css := do(h, "GET", "/app.css?k="+testKey, goodHost, nil).Body.String()
	if strings.Contains(css, "@import") || strings.Contains(css, "url(") {
		t.Error("the stylesheet loads something")
	}
}

func TestStateAndQR(t *testing.T) {
	h, fb := newTest(t)
	w := do(h, "GET", "/api/state?k="+testKey, goodHost, nil)
	for _, want := range []string{`"version":"test"`, `"readiness":"ready"`, `"uri":"studiorelay://pair`, `"mdns":"on"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("state lacks %s: %s", want, w.Body.String())
		}
	}
	svg := do(h, "GET", "/qr.svg?k="+testKey, goodHost, nil)
	if svg.Code != 200 || !strings.HasPrefix(svg.Body.String(), "<svg") {
		t.Errorf("qr: %d", svg.Code)
	}
	// closed: no code in the state (even if the backend left one) and no picture
	fb.open = false
	fb.snap.Pairing.Open = false
	w = do(h, "GET", "/api/state?k="+testKey, goodHost, nil)
	if strings.Contains(w.Body.String(), "studiorelay://") {
		t.Errorf("a closed window still shows its code: %s", w.Body.String())
	}
	if c := do(h, "GET", "/qr.svg?k="+testKey, goodHost, nil).Code; c != 404 {
		t.Errorf("qr with no window: %d, want 404", c)
	}
}

func TestPing(t *testing.T) {
	h, _ := newTest(t)
	w := do(h, "GET", "/api/ping?k="+testKey, goodHost, nil)
	if !strings.Contains(w.Body.String(), AppName) {
		t.Errorf("ping: %s", w.Body.String())
	}
}

func TestUnknownPath(t *testing.T) {
	h, _ := newTest(t)
	for _, p := range []string{"/nope", "/web/index.html", "/../etc/passwd", "/api/", "/index.html"} {
		if w := do(h, "GET", p+"?k="+testKey, goodHost, nil); w.Code != 404 && w.Code != 301 && w.Code != 307 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Deps{Key: "short", Port: 1, Backend: &fakeBackend{}}); err == nil {
		t.Error("short key accepted")
	}
	if _, err := New(Deps{Key: testKey, Port: 0, Backend: &fakeBackend{}}); err == nil {
		t.Error("port 0 accepted")
	}
	if _, err := New(Deps{Key: testKey, Port: 1}); err == nil {
		t.Error("no backend accepted")
	}
}

func TestNewKey(t *testing.T) {
	a, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewKey()
	if len(a) != 32 || a == b || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) {
		t.Errorf("keys %q %q", a, b)
	}
}

func TestListenIsLoopbackOnlyInRange(t *testing.T) {
	ln, port, err := Listen()
	if err != nil {
		t.Skip("no free port in range:", err)
	}
	defer ln.Close()
	if port < FirstPort || port > LastPort {
		t.Errorf("port %d out of range", port)
	}
	if ip := ln.Addr().(*net.TCPAddr).IP; !ip.IsLoopback() {
		t.Errorf("listening on %v", ip)
	}
	// a second one takes the next port
	ln2, port2, err := Listen()
	if err == nil {
		defer ln2.Close()
		if port2 == port {
			t.Error("same port twice")
		}
	}
	if u := URL(port, testKey); u != "http://127.0.0.1:"+itoa(port)+"/?k="+testKey {
		t.Errorf("URL = %s", u)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// Both languages must have the same words, or a page would show "undefined".
func TestStringsTableIsComplete(t *testing.T) {
	b, err := webFS.ReadFile("web/strings.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	want := []string{"ja", "en", "de", "es", "fr", "ko", "pt-BR", "zh-Hans"}
	// split the table into one block per language
	headRe := regexp.MustCompile(`(?m)^  "?([\w-]+)"?: \{\s*$`)
	heads := headRe.FindAllStringSubmatchIndex(s, -1)
	blocks := map[string]string{}
	for i, h := range heads {
		end := len(s)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		blocks[s[h[2]:h[3]]] = s[h[1]:end]
	}
	if len(blocks) != len(want) {
		t.Fatalf("found %d languages, want %d", len(blocks), len(want))
	}
	entryRe := regexp.MustCompile(`(?m)^\s+(\w+):\s*"((?:[^"\\]|\\.)*)"`)
	varRe := regexp.MustCompile(`\{\w+\}`)
	type entry struct {
		vars []string
		text string
	}
	tables := map[string]map[string]entry{}
	for _, l := range want {
		blk, ok := blocks[l]
		if !ok {
			t.Fatalf("language %s is missing", l)
		}
		m := map[string]entry{}
		for _, e := range entryRe.FindAllStringSubmatch(blk, -1) {
			vars := varRe.FindAllString(e[2], -1)
			sort.Strings(vars)
			m[e[1]] = entry{vars, e[2]}
		}
		tables[l] = m
	}
	ja := tables["ja"]
	if len(ja) < 30 {
		t.Fatalf("only %d keys found", len(ja))
	}
	for _, l := range want {
		tb := tables[l]
		for k, e := range ja {
			o, ok := tb[k]
			if !ok {
				t.Errorf("%q is missing in %s", k, l)
				continue
			}
			if strings.Join(e.vars, ",") != strings.Join(o.vars, ",") {
				t.Errorf("%s.%s: placeholders %v differ from ja %v", l, k, o.vars, e.vars)
			}
			if o.text == "" && e.text != "" {
				t.Errorf("%s.%s is empty", l, k)
			}
		}
		for k := range tb {
			if _, ok := ja[k]; !ok {
				t.Errorf("%q in %s is not in ja", k, l)
			}
		}
	}
	// the placeholders the script fills are really there
	for l, tb := range tables {
		if strings.Join(tb["remaining"].vars, ",") != "{m},{s}" {
			t.Errorf("%s.remaining must have {m} and {s}", l)
		}
		if strings.Join(tb["phones_count"].vars, ",") != "{n}" {
			t.Errorf("%s.phones_count must have {n}", l)
		}
		// confirmText splits revoke_confirm at its one {name}; the others are filled by fill()
		if strings.Count(tb["revoke_confirm"].text, "{name}") != 1 {
			t.Errorf("%s.revoke_confirm must have exactly one {name}", l)
		}
		if strings.Join(tb["revoke_for"].vars, ",") != "{name}" {
			t.Errorf("%s.revoke_for must have {name}", l)
		}
		if strings.Join(tb["phone_unnamed"].vars, ",") != "{id}" {
			t.Errorf("%s.phone_unnamed must have {id}", l)
		}
	}
	// every key the script asks for exists
	js, _ := webFS.ReadFile("web/app.js")
	for _, m := range regexp.MustCompile(`T\.(\w+)`).FindAllStringSubmatch(string(js), -1) {
		if _, ok := ja[m[1]]; !ok {
			t.Errorf("app.js uses T.%s, which is not in the table", m[1])
		}
	}
	for _, l := range want {
		for _, st := range []string{"ready", "warming", "unreachable", "failed", "cold", "connected"} {
			if _, ok := tables[l]["ace_"+st]; !ok {
				t.Errorf("%s: no words for ACE state %s", l, st)
			}
			if _, ok := tables[l]["ace_"+st+"_hint"]; !ok {
				t.Errorf("%s: no hint for ACE state %s", l, st)
			}
		}
		for _, st := range []string{"on", "off", "error"} {
			if _, ok := tables[l]["mdns_"+st]; !ok {
				t.Errorf("%s: no words for mdns %s", l, st)
			}
		}
	}
	// the language-choice table covers all 8 languages, and Traditional Chinese is passed over
	tm := regexp.MustCompile(`(?s)var LANG_TABLE = \{(.*?)\};`).FindStringSubmatch(s)
	if tm == nil {
		t.Fatal("LANG_TABLE not found")
	}
	got := map[string]bool{}
	for _, m := range regexp.MustCompile(`\w+:\s*"([\w-]+)"`).FindAllStringSubmatch(tm[1], -1) {
		got[m[1]] = true
	}
	for _, l := range want {
		if !got[l] {
			t.Errorf("LANG_TABLE does not map to %s", l)
		}
	}
	if len(got) != len(want) {
		t.Errorf("LANG_TABLE maps to %d languages, want %d", len(got), len(want))
	}
	for _, tag := range []string{"zh-tw", "zh-hk", "zh-hant"} {
		if !strings.Contains(s, `"`+tag+`"`) {
			t.Errorf("LANG_SKIP does not list %s", tag)
		}
	}
	if !strings.Contains(string(js), "LANG_TABLE") || !strings.Contains(string(js), "navigator.languages") {
		t.Error("app.js must choose the language from navigator.languages with LANG_TABLE")
	}
}

// ---- the list of phones and the revoke button ----

func doJSON(h http.Handler, method, path, host string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

var jsonOrigin = map[string]string{"Origin": "http://127.0.0.1:23811", "Content-Type": "application/json"}

func withPhones(fb *fakeBackend) {
	fb.devices = []DeviceInfo{
		{ID: "0a1b2c3d", Name: "Pixel 6a", Created: "2026-12-01", LastSeen: "2026-12-20"},
		{ID: "ffeeddcc", Name: "Tablet", Created: "2026-12-05", LastSeen: ""},
	}
}

func TestStateListsPhonesWithoutSecrets(t *testing.T) {
	h, fb := newTest(t)
	// no phones: an empty array, not null (the page reads .length)
	if w := do(h, "GET", "/api/state?k="+testKey, goodHost, nil); !strings.Contains(w.Body.String(), `"devices":[]`) {
		t.Errorf("no phones: %s", w.Body.String())
	}
	withPhones(fb)
	w := do(h, "GET", "/api/state?k="+testKey, goodHost, nil)
	for _, want := range []string{`"id":"0a1b2c3d"`, `"name":"Pixel 6a"`, `"created":"2026-12-01"`, `"last_seen":"2026-12-20"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("state lacks %s: %s", want, w.Body.String())
		}
	}
	// the type has no place for a token (a field added later would show up here)
	for _, bad := range []string{"token", "sha", "hash", "secret"} {
		if strings.Contains(strings.ToLower(w.Body.String()), bad) {
			t.Errorf("state mentions %q: %s", bad, w.Body.String())
		}
	}
}

func TestRevokeIsGuarded(t *testing.T) {
	h, fb := newTest(t)
	withPhones(fb)
	p := "/api/revoke?k=" + testKey
	body := `{"id":"0a1b2c3d"}`
	// no key, wrong key
	for _, q := range []string{"/api/revoke", "/api/revoke?k=wrong"} {
		if w := doJSON(h, "POST", q, goodHost, jsonOrigin, body); w.Code != 403 {
			t.Errorf("POST %s: %d, want 403", q, w.Code)
		}
	}
	// wrong or missing Origin, cross-site
	for _, hd := range []map[string]string{
		{"Content-Type": "application/json"},
		{"Origin": "http://evil.example", "Content-Type": "application/json"},
		{"Origin": "null", "Content-Type": "application/json"},
		{"Origin": "http://127.0.0.1:23811", "Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"},
	} {
		if w := doJSON(h, "POST", p, goodHost, hd, body); w.Code != 403 {
			t.Errorf("POST with %v: %d, want 403", hd, w.Code)
		}
	}
	// wrong Host
	for _, host := range []string{"evil.example:23811", "127.0.0.1:23812", "192.168.1.20:23811"} {
		if w := doJSON(h, "POST", p, host, jsonOrigin, body); w.Code != 403 {
			t.Errorf("Host %q: %d, want 403", host, w.Code)
		}
	}
	// wrong method
	for _, m := range []string{"GET", "PUT", "DELETE", "PATCH"} {
		if w := doJSON(h, m, p, goodHost, jsonOrigin, body); w.Code == 200 {
			t.Errorf("%s accepted", m)
		}
	}
	// not JSON
	if w := doJSON(h, "POST", p, goodHost, map[string]string{"Origin": "http://127.0.0.1:23811", "Content-Type": "text/plain"}, body); w.Code != 415 {
		t.Errorf("text/plain: %d, want 415", w.Code)
	}
	if w := doJSON(h, "POST", p, goodHost, map[string]string{"Origin": "http://127.0.0.1:23811", "Content-Type": "application/x-www-form-urlencoded"}, "id=0a1b2c3d"); w.Code != 415 {
		t.Errorf("form: %d, want 415", w.Code)
	}
	if len(fb.revoked) != 0 {
		t.Fatalf("a refused request revoked %v", fb.revoked)
	}
	// broken bodies and ids
	for _, b := range []string{
		``, `{`, `[]`, `null`, `"0a1b2c3d"`, `{}`, `{"id":""}`, `{"id":5}`, `{"id":null}`,
		`{"id":"0A1B2C3D"}`, `{"id":"0a1b2c3"}`, `{"id":"0a1b2c3d0"}`, `{"id":"0a1b2c3g"}`,
		`{"id":"0a1b2c3d\n"}`, `{"id":" 0a1b2c3d"}`, `{"id":"../../x"}`, `{"id":"*"}`, `{"id":"0a1b2c3d","x":1}`,
		`{"id":"0a1b2c3d"}{"id":"ffeeddcc"}`, `{"id":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		if w := doJSON(h, "POST", p, goodHost, jsonOrigin, b); w.Code != 400 && w.Code != 413 {
			t.Errorf("body %.40q: %d, want 400", b, w.Code)
		}
	}
	if len(fb.revoked) != 0 || len(fb.devices) != 2 {
		t.Fatalf("a broken request changed something: %v", fb.revoked)
	}
	// an id that is well formed but unknown
	if w := doJSON(h, "POST", p, goodHost, jsonOrigin, `{"id":"00000000"}`); w.Code != 404 {
		t.Errorf("unknown id: %d, want 404", w.Code)
	}
	// the store failing is a 500 that says nothing about the inside
	fb.revokeErr = errors.New(`open C:\\secret\\path\\devices.json: denied`)
	if w := doJSON(h, "POST", p, goodHost, jsonOrigin, body); w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("store error: %d %s", w.Code, w.Body.String())
	}
	fb.revokeErr = nil
	// the good one, from both spellings of the host
	if w := doJSON(h, "POST", p, goodHost, jsonOrigin, body); w.Code != 200 || len(fb.revoked) != 1 || fb.revoked[0] != "0a1b2c3d" {
		t.Errorf("revoke: %d %s %v", w.Code, w.Body.String(), fb.revoked)
	}
	if w := doJSON(h, "POST", p, "localhost:23811", map[string]string{"Origin": "http://localhost:23811", "Content-Type": "application/json; charset=utf-8"}, `{"id":"ffeeddcc"}`); w.Code != 200 {
		t.Errorf("localhost revoke: %d", w.Code)
	}
	if len(fb.devices) != 0 {
		t.Errorf("phones left: %v", fb.devices)
	}
}

// The body is limited to 1 KiB. A well-formed request padded past that is refused
// (without the limit it would be accepted and would revoke the phone).
func TestRevokeBodyIsLimited(t *testing.T) {
	h, fb := newTest(t)
	withPhones(fb)
	p := "/api/revoke?k=" + testKey
	padded := func(n int) string { return `{"id":"0a1b2c3d"` + strings.Repeat(" ", n) + `}` }
	if w := doJSON(h, "POST", p, goodHost, jsonOrigin, padded(1100)); w.Code != 400 && w.Code != 413 {
		t.Errorf("a 1.1 KB body: %d, want 400 or 413", w.Code)
	}
	if len(fb.revoked) != 0 || len(fb.devices) != 2 {
		t.Fatalf("an oversized body revoked %v", fb.revoked)
	}
	// just under the limit still works (the limit is not tighter than meant)
	if w := doJSON(h, "POST", p, goodHost, jsonOrigin, padded(900)); w.Code != 200 || len(fb.revoked) != 1 {
		t.Errorf("a 0.9 KB body: %d %s", w.Code, w.Body.String())
	}
}

// When devices.json cannot be read the state says so (and nothing about why), so the
// page does not show "none yet" for phones it simply cannot see.
func TestStateSaysWhenPhonesCannotBeRead(t *testing.T) {
	h, fb := newTest(t)
	w := do(h, "GET", "/api/state?k="+testKey, goodHost, nil)
	if !strings.Contains(w.Body.String(), `"devices_error":false`) {
		t.Errorf("readable: %s", w.Body.String())
	}
	fb.devicesErr = errors.New(`config: C:\secret\devices.json: invalid character`)
	w = do(h, "GET", "/api/state?k="+testKey, goodHost, nil)
	if !strings.Contains(w.Body.String(), `"devices_error":true`) || !strings.Contains(w.Body.String(), `"devices":[]`) {
		t.Errorf("unreadable: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "invalid") {
		t.Errorf("the reason leaked: %s", w.Body.String())
	}
}

// The name of a phone is whatever the phone sent, so every rule that shows it must be
// allowed to break anywhere and to shrink (a 64-character name with no spaces made the
// page 1500 px wide once). This is checked for real in a browser; here the rules are kept
// from being dropped.
func TestLongNamesMayBreakAnywhere(t *testing.T) {
	b, _ := webFS.ReadFile("web/app.css")
	css := strings.ReplaceAll(string(b), "\r\n", "\n")
	rule := func(sel string) string {
		m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(sel) + ` \{([^}]*)\}`).FindStringSubmatch(css)
		if m == nil {
			t.Fatalf("no rule for %s", sel)
		}
		return m[1]
	}
	for _, sel := range []string{".phone-name", ".phone-dates", ".phone-confirm"} {
		if !strings.Contains(rule(sel), "overflow-wrap: anywhere") {
			t.Errorf("%s may not break inside a long word", sel)
		}
	}
	if !regexp.MustCompile(`(?m)^\.grid \.card, \.phones li \{ min-width: 0; \}`).MatchString(css) {
		t.Error("the cards and list items must be allowed to shrink (min-width: 0)")
	}
	if n := strings.Count(css, "\n.phone-actions "); n != 1 {
		t.Errorf(".phone-actions is declared %d times", n)
	}
	if regexp.MustCompile(`button\.small\b`).MatchString(css) {
		t.Error("button.small collides with the .small text class; use btn-sm")
	}
}

// How the list is drawn (read from the script; the browser run is in the QA notes).
func TestPhoneListIsDrawnSafely(t *testing.T) {
	b, _ := webFS.ReadFile("web/app.js")
	js := string(b)
	for _, want := range []string{
		`createElement("bdi")`,                         // the name inside the question has its own direction
		`name.dir = "auto"`,                            // so has the name in the list
		`setAttribute("aria-label", fill(T.revoke_for`, // each button says which phone
		`phonesMsg(T.revoked, REVOKED_MSG_MS)`,         // "Disconnected" goes away by itself
		`act: "head"`,                                  // focus goes somewhere real after the revoke
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
	idx, _ := webFS.ReadFile("web/index.html")
	if !regexp.MustCompile(`<h2 id="phones-head" tabindex="-1">`).Match(idx) {
		t.Error("the heading of the list must be focusable from the script (tabindex=-1)")
	}
	// the button's accessible name starts with its visible words (label in name)
	st, _ := webFS.ReadFile("web/strings.js")
	revoke := regexp.MustCompile(`(?m)^\s+revoke: "([^"]*)"`).FindAllStringSubmatch(string(st), -1)
	revokeFor := regexp.MustCompile(`(?m)^\s+revoke_for: "([^"]*)"`).FindAllStringSubmatch(string(st), -1)
	if len(revoke) != 8 || len(revokeFor) != 8 {
		t.Fatalf("found %d revoke and %d revoke_for", len(revoke), len(revokeFor))
	}
	for i := range revoke {
		if !strings.HasPrefix(strings.ToLower(revokeFor[i][1]), strings.ToLower(revoke[i][1])) {
			t.Errorf("revoke_for %q does not start with the button's visible text %q", revokeFor[i][1], revoke[i][1])
		}
	}
}

// A name made only of characters that draw nothing is shown as "unnamed" plus the id
// (the check is run for real in node; skipped without it).
func TestInvisibleNamesInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	js, _ := webFS.ReadFile("web/app.js")
	re := regexp.MustCompile(`(?m)^  var INVISIBLE = .*$|^  function hasVisible\(s\) \{.*\}\r?$`)
	parts := re.FindAll(js, -1)
	if len(parts) != 2 {
		t.Fatalf("found %d pieces of the name check in app.js, want 2", len(parts))
	}
	script := strings.ReplaceAll(string(parts[0])+"\n"+string(parts[1]), "\r", "") + `
const cases = JSON.parse(process.argv[2]);
console.log(JSON.stringify(cases.map(hasVisible)));`
	f := t.TempDir() + "/t.js"
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		want bool
	}{
		{"", false}, {"   ", false}, {"\u3164", false}, {"\u115f\u1160", false}, {"\uffa0", false}, {"\u2800\u2800", false},
		{"\u00a0", false}, {"\u200b\u200f", false}, {"\u2028", false}, {"\u034f", false}, {"\u17b4\u17b5", false},
		{"Pixel 6a", true}, {" a ", true}, {"\u0645\u0631\u062d\u0628\u0627", true}, {"\u3164x", true}, {"\u3042", true}, {"\U0001F4F1", true},
	}
	var ins []string
	for _, c := range cases {
		ins = append(ins, c.name)
	}
	arg, _ := json.Marshal(ins)
	out, err := exec.Command(node, f, string(arg)).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []bool
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(cases) {
		t.Fatalf("node said %s (%v)", out, err)
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Errorf("hasVisible(%+q) = %v, want %v", c.name, got[i], c.want)
		}
	}
}

// ---- words ----

// A PC screen must not tell the user to "tap" (the phone steps may), and the
// Portuguese page uses the app's word "relay".
func TestPcWordsAndRelay(t *testing.T) {
	b, _ := webFS.ReadFile("web/strings.js")
	s := string(b)
	for _, key := range []string{"expired", "closed_paired", "closed_idle", "no_address", "addr_changed", "revoke_confirm", "renew"} {
		for _, m := range regexp.MustCompile(`(?m)^\s+`+key+`:\s*"((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(s, -1) {
			if regexp.MustCompile(`(?i)\btipp|\btoca\b|\btouchez\b|\btoque\b|\btap\b`).MatchString(m[1]) {
				t.Errorf("%s says tap/touch on a PC screen: %s", key, m[1])
			}
		}
	}
	a := strings.Index(s, `"pt-BR": {`)
	z := strings.Index(s, `"zh-Hans": {`)
	if a < 0 || z < a {
		t.Fatal("pt-BR block not found")
	}
	if strings.Contains(strings.ToLower(s[a:z]), "relé") {
		t.Error("pt-BR uses relé; the app says relay")
	}
}

// pickLang is run for real (needs node; skipped without it): Traditional Chinese
// is passed over in every spelling, and odd tags do no harm.
func TestPickLangInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	js, _ := webFS.ReadFile("web/app.js")
	m := regexp.MustCompile(`(?s)  function pickLang\(list\) \{.*?\r?\n  \}\r?\n`).Find(js)
	if m == nil {
		t.Fatal("pickLang not found in app.js")
	}
	st, _ := webFS.ReadFile("web/strings.js")
	script := string(st) + "\n" + string(m) + `
const cases = JSON.parse(process.argv[2]);
const out = cases.map(c => pickLang(c));
console.log(JSON.stringify(out));`
	dir := t.TempDir()
	f := dir + "/t.js"
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"zh-cmn-Hant"}, "en"},
		{[]string{"zh-cmn-Hant", "ja"}, "ja"},
		{[]string{"zh-Hant-TW", "ko"}, "ko"},
		{[]string{"zh-Hant"}, "en"},
		{[]string{"zh-TW", "de"}, "de"},
		{[]string{"ZH-hk", "fr"}, "fr"},
		{[]string{"zh-Hans-CN"}, "zh-Hans"},
		{[]string{"zh"}, "zh-Hans"},
		{[]string{"pt-PT"}, "pt-BR"},
		{[]string{"en-US", "ja"}, "en"},
		{[]string{"__proto__", "constructor", "fr"}, "fr"},
		{[]string{"toString"}, "en"},
		{[]string{}, "en"},
	}
	var ins [][]string
	for _, c := range cases {
		ins = append(ins, c.in)
	}
	arg, _ := json.Marshal(ins)
	out, err := exec.Command(node, f, string(arg)).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(cases) {
		t.Fatalf("node said %s (%v)", out, err)
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Errorf("pickLang(%v) = %q, want %q", c.in, got[i], c.want)
		}
	}
}

// White text on the main button must reach WCAG AA (4.5:1) at both ends of its gradient.
func TestPrimaryButtonContrast(t *testing.T) {
	css, _ := webFS.ReadFile("web/app.css")
	m := regexp.MustCompile(`button\.primary \{[^}]*linear-gradient\(90deg, (#[0-9a-fA-F]{6}), (#[0-9a-fA-F]{6})\)`).FindSubmatch(css)
	if m == nil {
		t.Fatal("the gradient of button.primary was not found")
	}
	lin := func(c int) float64 {
		v := float64(c) / 255
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	for _, hex := range []string{string(m[1]), string(m[2])} {
		n, err := strconv.ParseUint(hex[1:], 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		l := 0.2126*lin(int(n>>16&255)) + 0.7152*lin(int(n>>8&255)) + 0.0722*lin(int(n&255))
		if ratio := 1.05 / (l + 0.05); ratio < 4.5 {
			t.Errorf("white on %s is %.2f:1, below 4.5:1", hex, ratio)
		}
	}
}

// The stop button must believe only a good answer, and a state answer that was
// still on its way must not wipe the "stopped" line.
func TestStopIsShownOnlyWhenItStopped(t *testing.T) {
	b, err := webFS.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := strings.ReplaceAll(string(b), "\r\n", "\n")
	_, stop, ok := strings.Cut(js, `post("/api/stop").then(function (r) {`)
	if !ok {
		t.Fatal("the stop button does not look at the answer")
	}
	if i, j := strings.Index(stop, "if (!r.ok) throw"), strings.Index(stop, "stopped = true"); i < 0 || j < 0 || i > j {
		t.Error("the stop button must check r.ok before it says stopped")
	}
	_, poll, _ := strings.Cut(js, "function poll() {")
	_, then, _ := strings.Cut(poll, ".then(function (s) {")
	if i, j := strings.Index(then, "if (stopped) return;"), strings.Index(then, "render(s)"); i < 0 || j < 0 || i > j {
		t.Error("poll must look at stopped again before it draws")
	}
}
