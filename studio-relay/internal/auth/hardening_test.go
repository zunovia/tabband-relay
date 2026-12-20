package auth

// The numbers of the failure limiter, written out literally (not through the
// constants), and the exact edges of the block.

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimiterConstantsAreTheSpecifiedNumbers(t *testing.T) {
	if MaxFailures != 20 || Window != 10*time.Minute || BlockFor != 10*time.Minute || TokenBytes != 32 {
		t.Errorf("MaxFailures=%d Window=%v BlockFor=%v TokenBytes=%d", MaxFailures, Window, BlockFor, TokenBytes)
	}
}

func TestLimiterTwentiethFailureBlocks(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	l := NewLimiter(clk.Now)
	for i := 1; i <= 19; i++ {
		l.Fail("a")
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("blocked after %d failures, the block starts with the 20th", i)
		}
	}
	l.Fail("a") // the 20th
	ok, wait := l.Allow("a")
	if ok {
		t.Fatal("not blocked after 20 failures")
	}
	if wait != 10*time.Minute {
		t.Errorf("wait = %v, want 10m", wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Error("another address is blocked")
	}
}

func TestLimiterBlockLastsTenMinutesExactly(t *testing.T) {
	clk := &clock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	l := NewLimiter(clk.Now)
	for i := 0; i < 20; i++ {
		l.Fail("a")
	}
	clk.t = clk.t.Add(9*time.Minute + 59*time.Second)
	if ok, wait := l.Allow("a"); ok || wait != time.Second {
		t.Errorf("at 9:59: allowed=%v wait=%v, want blocked with 1s left", ok, wait)
	}
	clk.t = clk.t.Add(time.Second)
	if ok, _ := l.Allow("a"); !ok {
		t.Error("still blocked at 10:00")
	}
}

// The same through the middleware, with the literal numbers: 429 and Retry-After.
func TestRequireBlocksAfterTwentyAndLiftsAfterTenMinutes(t *testing.T) {
	_, clk, tok, h := setup(t)
	for i := 1; i <= 20; i++ {
		if got := do(h, "Bearer wrong"); got != 401 {
			t.Fatalf("failure %d: %d", i, got)
		}
	}
	req := httptest.NewRequest("GET", "/api/info", nil)
	req.RemoteAddr = "192.168.1.9:5555"
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("21st request: %d, want 429", rec.Code)
	}
	if ra := rec.Header().Get("Retry-After"); ra != "601" && ra != "600" {
		t.Errorf("Retry-After = %q (a number of seconds near 600)", ra)
	}
	clk.t = clk.t.Add(9*time.Minute + 59*time.Second)
	if got := do(h, "Bearer "+tok); got != 429 {
		t.Errorf("at 9:59: %d, want 429", got)
	}
	clk.t = clk.t.Add(time.Second)
	if got := do(h, "Bearer "+tok); got != 204 {
		t.Errorf("at 10:00: %d, want 204", got)
	}
}

// A blocked address is turned away before its token is even looked at, and a
// request that is turned away does not extend the block.
func TestBlockedAddressGets429EvenWithoutHeader(t *testing.T) {
	_, _, _, h := setup(t)
	for i := 0; i < 20; i++ {
		do(h, "")
	}
	if got := do(h, ""); got != 429 {
		t.Errorf("no header while blocked: %d", got)
	}
}

func TestParseBearerEdges(t *testing.T) {
	for in, want := range map[string]bool{
		"Bearer abc": true, "bearer abc": true, "BEARER abc": true, "BeArEr abc": true,
		"Bearer ": false, "Bearer": false, "": false, "Bearer  abc": false, "Bearer a b": false,
		"Bearer\tabc": false, "Basic abc": false, "abc": false, "Bearerabc": false, "Bearer abc\n": false,
	} {
		tok, ok := ParseBearer(in)
		if ok != want {
			t.Errorf("ParseBearer(%q) ok=%v, want %v", in, ok, want)
		}
		if ok && tok != "abc" {
			t.Errorf("ParseBearer(%q) token %q", in, tok)
		}
	}
}

func TestHashTokenIsSHA256Hex(t *testing.T) {
	// echo -n abc | sha256sum
	if got := HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("HashToken(abc) = %s", got)
	}
}
