package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"studiorelay/internal/appui"
	"studiorelay/internal/auth"
)

// A phone revoked from the page is refused by the running relay at once (the page
// uses Store.Remove, the same path as `studio-relay revoke`), the other phone is
// untouched, and the page's list never carries a token or its hash.
func TestPageRevokeStopsTheTokenAtOnce(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir)
	tokA, hashA, _ := auth.NewToken()
	tokB, hashB, _ := auth.NewToken()
	a, err := rl.Store.Add("Pixel 6a", hashA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rl.Store.Add("Tablet", hashB); err != nil {
		t.Fatal(err)
	}
	go func() { _ = rl.Serve() }()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	status := func(tok string) int {
		req, _ := http.NewRequest("GET", fmt.Sprintf("https://127.0.0.1:%d/api/info", rl.Port), nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status(tokA) == 401 || status(tokB) == 401 {
		t.Fatal("paired tokens refused before the revoke")
	}

	b := &appBackend{rl: rl, listen: "127.0.0.1:0", mdns: mdnsOff, logger: slog.New(slog.DiscardHandler), stop: func() {}}
	const key = "0123456789abcdef0123456789abcdef"
	h, err := appui.New(appui.Deps{Key: key, Port: 23811, Version: "test", Backend: b})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+"?k="+key, strings.NewReader(body))
		r.Host = "127.0.0.1:23811"
		r.Header.Set("Origin", "http://127.0.0.1:23811")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// the list: names and dates, nothing secret
	w := call("GET", "/api/state", "")
	for _, secret := range []string{hashA, hashB, tokA, tokB, "token", "sha256"} {
		if strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(secret)) {
			t.Fatalf("the state carries %q: %s", secret, w.Body.String())
		}
	}
	var st struct {
		Devices []appui.DeviceInfo `json:"devices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || len(st.Devices) != 2 {
		t.Fatalf("devices = %+v (%v)", st.Devices, err)
	}
	if st.Devices[0].ID != a.ID || st.Devices[0].Name != "Pixel 6a" || len(st.Devices[0].Created) != 10 || len(st.Devices[0].LastSeen) != 10 {
		t.Errorf("first device = %+v", st.Devices[0])
	}

	if w := call("POST", "/api/revoke", fmt.Sprintf(`{"id":%q}`, a.ID)); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	if got := status(tokA); got != 401 {
		t.Fatalf("the revoked token on the running relay: %d, want 401", got)
	}
	if got := status(tokB); got == 401 {
		t.Fatal("the other phone was revoked too")
	}
	// again: it is gone now
	if w := call("POST", "/api/revoke", fmt.Sprintf(`{"id":%q}`, a.ID)); w.Code != 404 {
		t.Errorf("second revoke: %d, want 404", w.Code)
	}
	w = call("GET", "/api/state", "")
	if !strings.Contains(w.Body.String(), `"paired":1`) || strings.Contains(w.Body.String(), "Pixel 6a") {
		t.Errorf("state after the revoke: %s", w.Body.String())
	}
	// devices.json (the source of truth) agrees: the CLI sees one phone
	_, list, _ := runCLI("", "devices", "--config", dir)
	if strings.Contains(list, "Pixel 6a") || !strings.Contains(list, "Tablet") {
		t.Errorf("devices:\n%s", list)
	}
}
