package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"studiorelay/internal/apierr"
	"studiorelay/internal/auth"
	"studiorelay/internal/config"
	"studiorelay/internal/pairing"
	"studiorelay/internal/proxy"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

type fixture struct {
	h     http.Handler
	store *config.Store
	pm    *pairing.Manager
	clk   *fakeClock
	token string
	hits  atomic.Int32 // requests that reached the fake ACE Music
	logs  *bytes.Buffer
	dir   string // the config folder (devices.json lives here)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{clk: &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}, logs: &bytes.Buffer{}}
	var err error
	f.dir = t.TempDir()
	f.store, err = config.Open(f.dir, f.clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	tok, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	f.token = tok
	if _, err := f.store.Add("existing phone", hash); err != nil {
		t.Fatal(err)
	}
	ace := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/identity" {
			_, _ = w.Write([]byte(`{"service":"acemusic","version":"1.2.3"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(ace.Close)
	up, err := proxy.NewFixed(ace.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.pm = pairing.NewManager(f.clk.Now)
	f.h = Handler(Deps{
		Version: "test", Store: f.store, Pairing: f.pm,
		Auth:     &auth.Authenticator{Store: f.store, Limiter: auth.NewLimiter(f.clk.Now)},
		Upstream: up, Proxy: proxy.New(up, proxy.Options{}),
		Logger: slog.New(slog.NewTextHandler(f.logs, nil)),
	})
	return f
}

const phoneAddr = "192.168.1.9:4000"

func (f *fixture) do(method, path, bearer, from string, body []byte) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = from
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b apierr.Body
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	return b.Code
}

func pairBody(code, device string) []byte {
	b, _ := json.Marshal(map[string]string{"code": code, "device": device})
	return b
}

func TestStatusNeedsAToken(t *testing.T) {
	f := newFixture(t)
	if rec := f.do("GET", "/relay/v1/status", "", phoneAddr, nil); rec.Code != 401 || code(t, rec) != "unauthorized" {
		t.Errorf("no token: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do("GET", "/relay/v1/status", "not-the-token", "192.168.1.10:1", nil); rec.Code != 401 {
		t.Errorf("wrong token: %d", rec.Code)
	}
	rec := f.do("GET", "/relay/v1/status", f.token, phoneAddr, nil)
	if rec.Code != 200 {
		t.Fatalf("right token: %d %s", rec.Code, rec.Body)
	}
	var st struct {
		RelayVersion string `json:"relay_version"`
		Upstream     struct {
			Reachable bool   `json:"reachable"`
			Version   string `json:"version"`
		} `json:"upstream"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.RelayVersion != "test" || !st.Upstream.Reachable || st.Upstream.Version != "1.2.3" {
		t.Errorf("status body: %s (%v)", rec.Body, err)
	}
	// This upstream's /api/info has no readiness: the field is simply absent.
	if strings.Contains(rec.Body.String(), "readiness") {
		t.Errorf("unknown readiness must be left out: %s", rec.Body)
	}
	if rec := f.do("POST", "/relay/v1/status", f.token, phoneAddr, nil); rec.Code != 405 {
		t.Errorf("POST status: %d", rec.Code)
	}
}

func TestApiPathsNeedATokenBeforeAnythingIsRelayed(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/api/info", "/api/sessions", "/examples.json", "/api/shutdown"} {
		if rec := f.do("GET", p, "", phoneAddr, nil); rec.Code != 401 {
			t.Errorf("GET %s without a token: %d", p, rec.Code)
		}
	}
	if f.hits.Load() != 0 {
		t.Errorf("%d requests reached ACE Music without a token", f.hits.Load())
	}
	if rec := f.do("GET", "/api/info", f.token, phoneAddr, nil); rec.Code != 200 {
		t.Errorf("with a token: %d", rec.Code)
	}
	if rec := f.do("GET", "/api/shutdown", f.token, phoneAddr, nil); rec.Code != 404 || code(t, rec) != "not_allowed" {
		t.Errorf("not in the allow table: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/", "/index.html", "/robots.txt", "/relay", "/relay/v1"} {
		if rec := f.do("GET", p, f.token, phoneAddr, nil); rec.Code != 404 || code(t, rec) != "not_allowed" {
			t.Errorf("GET %s: %d %s", p, rec.Code, rec.Body)
		}
	}
}

func TestMethodsOfTheRelayEndpoints(t *testing.T) {
	f := newFixture(t)
	for _, m := range []string{"GET", "PUT", "DELETE", "PATCH", "HEAD"} {
		rec := f.do(m, "/relay/v1/pair", "", phoneAddr, nil)
		if rec.Code != 405 || rec.Header().Get("Allow") != "POST" {
			t.Errorf("%s /relay/v1/pair: %d Allow=%q", m, rec.Code, rec.Header().Get("Allow"))
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		rec := f.do(m, "/relay/v1/hello", "", phoneAddr, nil)
		if rec.Code != 405 || rec.Header().Get("Allow") != "GET" {
			t.Errorf("%s /relay/v1/hello: %d Allow=%q", m, rec.Code, rec.Header().Get("Allow"))
		}
	}
	// a refused method must not use up (or burn) the pairing code
	code, _, _ := f.pm.Open()
	f.do("GET", "/relay/v1/pair", "", phoneAddr, nil)
	if !f.pm.IsOpen() {
		t.Fatal("GET closed the window")
	}
	if rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody(code, "p")); rec.Code != 200 {
		t.Errorf("pair after the refused GETs: %d %s", rec.Code, rec.Body)
	}
}

// Anything under /relay/v1/ that is not one of the three names is refused as
// "not allowed" for everybody: it is not an API path, so no token is asked for
// and nothing is relayed.
func TestUnknownRelayPathsAreNotAllowedForEverybody(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/relay/v1/unknown", "/relay/v1/", "/relay/v1/hello/", "/relay/v1/pair/x", "/relay/v1/status/",
		"/relay/v1/../api/info", "/relay/v1/api/info", "/relay/v1/devices", "/relay/v1/HELLO"} {
		for _, bearer := range []string{"", f.token} {
			rec := f.do("GET", p, bearer, phoneAddr, nil)
			if rec.Code != 404 || code(t, rec) != "not_allowed" {
				t.Errorf("GET %s (token=%v): %d %s", p, bearer != "", rec.Code, rec.Body)
			}
		}
	}
	if f.hits.Load() != 0 {
		t.Errorf("%d requests reached ACE Music", f.hits.Load())
	}
}

// A relay name written with needless percent-encoding (%68ello decodes to "hello")
// is not matched on its decoded form: it is refused like any unknown relay path.
func TestEncodedRelayNamesAreRefused(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/relay/v1/%68ello", "/relay/v1/hell%6F", "/relay/v1/p%61ir", "/relay/v1/%73tatus", "/relay/v1/hello%2F", "/relay/%76%31/hello"} {
		for _, bearer := range []string{"", f.token} {
			rec := f.do("GET", p, bearer, phoneAddr, nil)
			if rec.Code != 404 || code(t, rec) != "not_allowed" {
				t.Errorf("GET %s (token=%v): %d %s", p, bearer != "", rec.Code, rec.Body)
			}
		}
	}
	if rec := f.do("GET", "/relay/v1/hello", "", phoneAddr, nil); rec.Code != 200 {
		t.Errorf("plain /relay/v1/hello: %d", rec.Code)
	}
}

func TestPairBodyLimitIsFourKiB(t *testing.T) {
	f := newFixture(t)
	code, _, _ := f.pm.Open()
	// {"code":"<22>","device":"<n>"} -> choose n so that the body has exactly `size` bytes
	body := func(size int) []byte {
		base := len(pairBody(code, ""))
		return pairBody(code, strings.Repeat("d", size-base))
	}
	for _, size := range []int{4097, 5000, 100000} {
		b := body(size)
		if len(b) != size {
			t.Fatalf("test body is %d bytes, wanted %d", len(b), size)
		}
		rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, b)
		if rec.Code != 400 && rec.Code != 413 {
			t.Errorf("%d bytes: status %d, want 400 or 413", size, rec.Code)
		}
	}
	if !f.pm.IsOpen() || f.store.Count() != 1 {
		t.Fatalf("an oversized body must change nothing (open=%v devices=%d)", f.pm.IsOpen(), f.store.Count())
	}
	b := body(4096)
	if len(b) != 4096 {
		t.Fatalf("test body is %d bytes", len(b))
	}
	if rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, b); rec.Code != 200 {
		t.Errorf("exactly 4 KiB: %d %s", rec.Code, rec.Body)
	}
	if f.store.Count() != 2 {
		t.Errorf("devices %d", f.store.Count())
	}
}

func TestPairBadRequests(t *testing.T) {
	f := newFixture(t)
	f.pm.Open()
	for _, b := range []string{"", "not json", "[]", `{"code":`} {
		if rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, []byte(b)); rec.Code != 400 {
			t.Errorf("body %q: %d", b, rec.Code)
		}
	}
}

func TestPairIssuesAWorkingTokenAndNeverLogsSecrets(t *testing.T) {
	f := newFixture(t)
	c, _, _ := f.pm.Open()
	rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody(c, "  Pixel\x07 6a  "))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Token    string `json:"token"`
		DeviceID string `json:"device_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Token) != 43 {
		t.Fatalf("token %q", out.Token)
	}
	if rec := f.do("GET", "/relay/v1/status", out.Token, phoneAddr, nil); rec.Code != 200 {
		t.Errorf("the new token: %d", rec.Code)
	}
	if rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody(c, "again")); rec.Code != 403 {
		t.Errorf("the code worked twice: %d", rec.Code)
	}
	var name string
	for _, d := range f.store.List() {
		if d.ID == out.DeviceID {
			name = d.Name
		}
	}
	if name != "Pixel 6a" {
		t.Errorf("device name %q", name)
	}
	f.do("GET", "/api/info?secret=1", out.Token, phoneAddr, nil)
	for _, secret := range []string{out.Token, c, "secret=1", "Bearer"} {
		if strings.Contains(f.logs.String(), secret) {
			t.Errorf("the log contains %q:\n%s", secret, f.logs)
		}
	}
}

// 20 failures from one address block it for 10 minutes, on the pairing
// endpoint too; wrong codes count, and so do tries while no window is open.
func TestPairingFailuresAreCountedAndBlock(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 20; i++ {
		if i%4 == 0 {
			f.pm.Open() // keep the window open: only wrong codes (pairing_invalid) count here
		}
		rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody("AAAAAAAAAAAAAAAAAAAAAA", "x"))
		if rec.Code != 403 || code(t, rec) != "pairing_invalid" {
			t.Fatalf("try %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
	c, _, _ := f.pm.Open()
	rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody(c, "x"))
	if rec.Code != 429 || code(t, rec) != "rate_limited" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("21st try with the right code: %d %s", rec.Code, rec.Body)
	}
	if !f.pm.IsOpen() || f.store.Count() != 1 {
		t.Error("a blocked try must not redeem the code or add a device")
	}
	if rec := f.do("GET", "/relay/v1/hello", "", phoneAddr, nil); rec.Code != 429 {
		t.Errorf("hello from the blocked address: %d", rec.Code)
	}
	if rec := f.do("GET", "/api/info", f.token, phoneAddr, nil); rec.Code != 429 {
		t.Errorf("api from the blocked address: %d", rec.Code)
	}
	// another address is not affected
	if rec := f.do("POST", "/relay/v1/pair", "", "192.168.1.77:9", pairBody(c, "other")); rec.Code != 200 {
		t.Errorf("other address: %d %s", rec.Code, rec.Body)
	}
	// it ends after ten minutes, not before
	f.clk.t = f.clk.t.Add(9*time.Minute + 59*time.Second)
	if rec := f.do("GET", "/relay/v1/hello", "", phoneAddr, nil); rec.Code != 429 {
		t.Errorf("at 9:59: %d", rec.Code)
	}
	f.clk.t = f.clk.t.Add(time.Second)
	if rec := f.do("GET", "/relay/v1/hello", "", phoneAddr, nil); rec.Code != 200 {
		t.Errorf("at 10:00: %d", rec.Code)
	}
}

func TestPairTriesWithoutAWindowCountToo(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 20; i++ {
		rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody("AAAAAAAAAAAAAAAAAAAAAA", "x"))
		if rec.Code != 403 || code(t, rec) != "pairing_closed" {
			t.Fatalf("try %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
	if rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairBody("AAAAAAAAAAAAAAAAAAAAAA", "x")); rec.Code != 429 {
		t.Errorf("21st try: %d", rec.Code)
	}
}

func TestServerNumbers(t *testing.T) {
	if ReadHeaderTimeout != 10*time.Second || MaxHeaderBytes != 16384 || maxPairBody != 4096 || IdleTimeout != 120*time.Second {
		t.Errorf("ReadHeaderTimeout=%v MaxHeaderBytes=%d maxPairBody=%d IdleTimeout=%v", ReadHeaderTimeout, MaxHeaderBytes, maxPairBody, IdleTimeout)
	}
}
