package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"studiorelay/internal/config"
)

type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

func setup(t *testing.T) (*Authenticator, *clock, string, http.Handler) {
	t.Helper()
	clk := &clock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	store, err := config.Open(t.TempDir(), clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add("phone", hash); err != nil {
		t.Fatal(err)
	}
	a := &Authenticator{Store: store, Limiter: NewLimiter(clk.Now)}
	h := a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := DeviceFrom(r.Context()); !ok {
			t.Error("device missing in context")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	return a, clk, tok, h
}

func do(h http.Handler, authz string) int {
	req := httptest.NewRequest("GET", "/api/info", nil)
	req.RemoteAddr = "192.168.1.9:5555"
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestTokenShape(t *testing.T) {
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 || len(hash) != 64 || HashToken(tok) != hash {
		t.Errorf("token %q hash %q", tok, hash)
	}
}

func TestAuthTable(t *testing.T) {
	_, _, tok, h := setup(t)
	cases := []struct {
		name  string
		authz string
		want  int
	}{
		{"valid", "Bearer " + tok, 204},
		{"valid lower-case scheme", "bearer " + tok, 204},
		{"missing", "", 401},
		{"wrong token", "Bearer " + tok[:42] + "x", 401},
		{"misspelled scheme", "Bearr " + tok, 401},
		{"basic", "Basic " + tok, 401},
		{"token only", tok, 401},
		{"empty token", "Bearer ", 401},
		{"double space", "Bearer  " + tok, 401},
		{"trailing junk", "Bearer " + tok + " x", 401},
	}
	for _, c := range cases {
		if got := do(h, c.authz); got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
}

func TestRevokedTokenFails(t *testing.T) {
	a, _, tok, h := setup(t)
	if do(h, "Bearer "+tok) != 204 {
		t.Fatal("setup")
	}
	for _, d := range a.Store.List() {
		if _, err := a.Store.Remove(d.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := do(h, "Bearer "+tok); got != 401 {
		t.Errorf("revoked: %d", got)
	}
}

func TestRateLimitAndRecovery(t *testing.T) {
	_, clk, tok, h := setup(t)
	for i := 0; i < MaxFailures-1; i++ {
		if got := do(h, "Bearer nope"); got != 401 {
			t.Fatalf("failure %d: %d", i, got)
		}
	}
	if got := do(h, "Bearer "+tok); got != 204 {
		t.Fatalf("19 failures must not block yet: %d", got)
	}
	if got := do(h, "Bearer nope"); got != 401 { // the 20th failure
		t.Fatalf("20th: %d", got)
	}
	// Now blocked, even with the right token.
	if got := do(h, "Bearer "+tok); got != 429 {
		t.Fatalf("blocked: %d", got)
	}
	// Another address is unaffected.
	req := httptest.NewRequest("GET", "/api/info", nil)
	req.RemoteAddr = "192.168.1.77:1"
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Errorf("other IP: %d", rec.Code)
	}
	clk.t = clk.t.Add(BlockFor - time.Second)
	if got := do(h, "Bearer "+tok); got != 429 {
		t.Errorf("still blocked before time: %d", got)
	}
	clk.t = clk.t.Add(2 * time.Second)
	if got := do(h, "Bearer "+tok); got != 204 {
		t.Errorf("block should have lifted: %d", got)
	}
}

func TestFailuresOutsideWindowDoNotAdd(t *testing.T) {
	_, clk, tok, h := setup(t)
	for i := 0; i < MaxFailures-1; i++ {
		do(h, "Bearer nope")
	}
	clk.t = clk.t.Add(Window + time.Second)
	for i := 0; i < MaxFailures-1; i++ {
		do(h, "Bearer nope")
	}
	if got := do(h, "Bearer "+tok); got != 204 {
		t.Errorf("old failures must expire: %d", got)
	}
}

func TestClientKeyUnmaps(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "[::ffff:192.168.1.5]:1234"
	if got := ClientKey(r); got != "192.168.1.5" {
		t.Errorf("key %q", got)
	}
}
