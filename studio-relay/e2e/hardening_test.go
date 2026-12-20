package e2e

import (
	"net/http"
	"strings"
	"testing"

	"studiorelay/internal/config"
)

// Header limit of 16 KiB, seen from a real TLS client: a request with 24 KiB of
// headers gets 431 and never reaches a handler; a modest one is fine.
func TestOversizedHeadersAreRefused(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.do(e.hc, "GET", "/relay/v1/hello", "", nil, map[string]string{"X-Padding": strings.Repeat("a", 4000)}); code != 200 {
		t.Fatalf("4 KB header: %d", code)
	}
	req, err := http.NewRequest("GET", e.base+"/relay/v1/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Padding", strings.Repeat("a", 24*1024))
	resp, err := e.hc.Do(req)
	if err != nil {
		t.Fatalf("the server should answer 431 before closing: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("24 KiB of header: %d, want 431", resp.StatusCode)
	}
}

// A phone revoked by another process (the "revoke" command) is refused by the
// running relay with 401, and the relay's later writes do not bring it back.
func TestRevokeFromAnotherProcessWhileRunning(t *testing.T) {
	e := newEnv(t)
	token, id := e.pair("Pixel 6a")
	e.token = token
	if code, _ := e.api("GET", "/api/info", nil); code != 200 {
		t.Fatalf("paired token: %d", code)
	}
	other, err := config.Open(e.rl.Dir, nil) // what "studio-relay revoke" does
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := other.Remove(id); err != nil || !ok {
		t.Fatal("revoke", ok, err)
	}
	if code, _ := e.api("GET", "/api/info", nil); code != 401 {
		t.Errorf("revoked token on a running relay: %d, want 401", code)
	}
	e.pair("Tablet") // the running relay writes devices.json again
	if code, _ := e.api("GET", "/api/info", nil); code != 401 {
		t.Errorf("revoked token after the relay wrote: %d, want 401", code)
	}
}

// /relay/v1/status tells the phone what ACE Music's readiness is.
func TestStatusCarriesUpstreamReadiness(t *testing.T) {
	e := newEnv(t)
	e.token, _ = e.pair("Pixel 6a")
	for _, state := range []string{"ready", "warming", "failed", "cold"} {
		e.mock.SetReadiness(state)
		code, out := e.api("GET", "/relay/v1/status", nil)
		up, _ := out["upstream"].(map[string]any)
		if code != 200 || up["reachable"] != true || up["readiness"] != state {
			t.Errorf("%s: %d %v", state, code, out)
		}
	}
}
