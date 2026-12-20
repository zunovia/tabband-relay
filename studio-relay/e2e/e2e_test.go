// Package e2e tests the relay with real parts: a real TLS server on a real
// socket, a client that checks the certificate pin the way the phone does, and
// the mock ACE Music behind it on 127.0.0.1 (with its Host/Origin guard).
package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"studiorelay/internal/auth"
	"studiorelay/internal/mockace"
	"studiorelay/internal/relay"
)

type env struct {
	t     *testing.T
	rl    *relay.Relay
	mock  *mockace.Server
	up    *httptest.Server
	logs  *syncBuf
	base  string
	pin   string
	hc    *http.Client
	token string
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// pinnedClient trusts nothing but a certificate whose public-key pin matches.
func pinnedClient(pin string) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS13,
				InsecureSkipVerify: true, // the chain is checked by the pin below
				VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
					if len(raw) == 0 {
						return errors.New("no certificate")
					}
					cert, err := x509.ParseCertificate(raw[0])
					if err != nil {
						return err
					}
					sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
					if got := base64.RawURLEncoding.EncodeToString(sum[:]); got != pin {
						return fmt.Errorf("pin mismatch: %s", got)
					}
					return nil
				},
			},
		},
	}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	mock := mockace.New(mockace.Options{Speed: 200})
	up := httptest.NewServer(mock.Handler())
	t.Cleanup(up.Close)
	logs := &syncBuf{}
	rl, err := relay.Start(relay.Options{
		Dir: t.TempDir(), Listen: "127.0.0.1:0", Upstream: up.URL, Version: "test",
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		IPs:    []net.IP{net.ParseIP("127.0.0.1")}, Name: "TestPC",
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = rl.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = rl.Shutdown(ctx)
	})
	return &env{
		t: t, rl: rl, mock: mock, up: up, logs: logs, pin: rl.Pin,
		base: fmt.Sprintf("https://127.0.0.1:%d", rl.Port), hc: pinnedClient(rl.Pin),
	}
}

func (e *env) do(client *http.Client, method, path, token string, body io.Reader, hdr map[string]string) (int, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.base+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("%s %s: reading body: %v", method, path, err)
	}
	return resp.StatusCode, b
}

func (e *env) api(method, path string, v any) (int, map[string]any) {
	e.t.Helper()
	var body io.Reader
	if v != nil {
		b, _ := json.Marshal(v)
		body = bytes.NewReader(b)
	}
	code, b := e.do(e.hc, method, path, e.token, body, map[string]string{"Content-Type": "application/json"})
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return code, out
}

// pair opens a window and trades the code for a token.
func (e *env) pair(device string) (token, deviceID string) {
	e.t.Helper()
	uri, _, err := e.rl.OpenPairing()
	if err != nil {
		e.t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{"code": uri.Code, "device": device})
	code, resp := e.do(e.hc, "POST", "/relay/v1/pair", "", bytes.NewReader(b), nil)
	if code != 200 {
		e.t.Fatalf("pair: %d %s", code, resp)
	}
	var out struct {
		Token    string `json:"token"`
		DeviceID string `json:"device_id"`
		RelayID  string `json:"relay_id"`
	}
	_ = json.Unmarshal(resp, &out)
	if len(out.Token) != 43 || out.DeviceID == "" || out.RelayID != e.rl.Store.RelayID() {
		e.t.Fatalf("pair reply: %s", resp)
	}
	return out.Token, out.DeviceID
}

func TestEndToEnd(t *testing.T) {
	e := newEnv(t)

	// hello needs no token and says who this is
	code, b := e.do(e.hc, "GET", "/relay/v1/hello", "", nil, nil)
	var hello map[string]string
	_ = json.Unmarshal(b, &hello)
	if code != 200 || hello["service"] != "studio-relay" || hello["version"] != "test" || hello["relay_id"] != e.rl.Store.RelayID() {
		t.Fatalf("hello: %d %s", code, b)
	}

	// pairing: no window yet
	pairBody := func(code string) io.Reader {
		b, _ := json.Marshal(map[string]string{"code": code, "device": "Pixel 6a"})
		return bytes.NewReader(b)
	}
	if code, b := e.do(e.hc, "POST", "/relay/v1/pair", "", pairBody("AAAAAAAAAAAAAAAAAAAAAA"), nil); code != 403 || !strings.Contains(string(b), "pairing_closed") {
		t.Fatalf("pair without a window: %d %s", code, b)
	}
	// wrong code, then right code
	uri, _, _ := e.rl.OpenPairing()
	if code, b := e.do(e.hc, "POST", "/relay/v1/pair", "", pairBody("AAAAAAAAAAAAAAAAAAAAAA"), nil); code != 403 || !strings.Contains(string(b), "pairing_invalid") {
		t.Fatalf("wrong code: %d %s", code, b)
	}
	code, b = e.do(e.hc, "POST", "/relay/v1/pair", "", pairBody(uri.Code), nil)
	if code != 200 {
		t.Fatalf("pair: %d %s", code, b)
	}
	var paired struct {
		Token    string `json:"token"`
		DeviceID string `json:"device_id"`
	}
	_ = json.Unmarshal(b, &paired)
	e.token = paired.Token
	// the code works once
	if code, b := e.do(e.hc, "POST", "/relay/v1/pair", "", pairBody(uri.Code), nil); code != 403 || !strings.Contains(string(b), "pairing_closed") {
		t.Fatalf("code reuse: %d %s", code, b)
	}
	if e.rl.Store.Count() != 1 {
		t.Fatalf("devices: %d", e.rl.Store.Count())
	}
	// only the hash of the token is kept
	for _, d := range e.rl.Store.List() {
		if d.TokenSHA256 != auth.HashToken(e.token) || strings.Contains(d.TokenSHA256, e.token) {
			t.Error("stored token hash")
		}
	}

	// no token / wrong token
	if code, b := e.do(e.hc, "GET", "/api/info", "", nil, nil); code != 401 || !strings.Contains(string(b), "unauthorized") {
		t.Errorf("no token: %d %s", code, b)
	}
	first := "A"
	if e.token[0] == 'A' {
		first = "B" // always differs from the real token, never a 1-in-64 accident
	}
	if code, _ := e.do(e.hc, "GET", "/api/info", first+e.token[1:], nil, nil); code != 401 {
		t.Errorf("wrong token: %d", code)
	}
	if code, _ := e.do(e.hc, "POST", "/api/sessions", "", strings.NewReader(`{"caption":"x"}`), nil); code != 401 {
		t.Errorf("POST without token: %d", code)
	}
	if code, _ := e.do(e.hc, "POST", "/api/shutdown", "", nil, nil); code != 401 {
		t.Errorf("shutdown without token: %d", code)
	}

	// status
	code, st := e.api("GET", "/relay/v1/status", nil)
	up, _ := st["upstream"].(map[string]any)
	if code != 200 || st["relay_version"] != "test" || up["reachable"] != true || up["version"] != "0.0.0-mock" || up["url"] != e.up.URL {
		t.Fatalf("status: %d %v", code, st)
	}

	// make a song and follow it
	code, song := e.api("POST", "/api/sessions", map[string]any{"caption": "SECRETCAPTION123 warm jazz", "duration": 6, "seed": 1})
	if code != 200 {
		t.Fatalf("create: %d %v", code, song)
	}
	id := song["id"].(string)
	seen := 0
	var audioEnd float64
	deadline := time.Now().Add(10 * time.Second)
	status := ""
	for status != "complete" {
		if time.Now().After(deadline) {
			t.Fatalf("song did not complete; status %q", status)
		}
		code, page := e.api("GET", fmt.Sprintf("/api/sessions/%s/events?since=%d", id, seen), nil)
		if code != 200 {
			t.Fatalf("events: %d %v", code, page)
		}
		for _, ev := range page["events"].([]any) {
			m := ev.(map[string]any)
			seen = int(m["seq"].(float64))
			if m["event"] == "audio" {
				audioEnd = m["end"].(float64)
			}
		}
		status = page["status"].(string)
		time.Sleep(10 * time.Millisecond)
	}
	if audioEnd != 6*48000 {
		t.Fatalf("audio end %v", audioEnd)
	}

	// raw samples through the relay: size and bytes
	code, pcm := e.do(e.hc, "GET", fmt.Sprintf("/api/sessions/%s/pcm?start=1000&end=49000", id), e.token, nil, nil)
	if code != 200 || len(pcm) != 48000*8 {
		t.Fatalf("pcm: %d, %d bytes", code, len(pcm))
	}
	for _, k := range []int64{0, 1, 777, 47999} {
		wl, wr := mockace.Sample(1000 + k)
		gl := math.Float32frombits(binary.LittleEndian.Uint32(pcm[k*8:]))
		gr := math.Float32frombits(binary.LittleEndian.Uint32(pcm[k*8+4:]))
		if gl != wl || gr != wr {
			t.Fatalf("frame %d: %v %v want %v %v", k, gl, gr, wl, wr)
		}
	}
	if code, _ := e.do(e.hc, "GET", fmt.Sprintf("/api/sessions/%s/pcm?start=0&end=%d", id, 6*48000+1), e.token, nil, nil); code != 404 {
		t.Errorf("pcm past the end: %d", code)
	}

	// wav
	code, wav := e.do(e.hc, "GET", "/api/sessions/"+id+"/wav", e.token, nil, nil)
	if code != 200 || len(wav) != 44+6*48000*4 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatalf("wav: %d, %d bytes, head %q", code, len(wav), wav[:12])
	}
	// flac is not in the mock, and the 501 comes through untouched
	if code, _ := e.do(e.hc, "GET", "/api/sessions/"+id+"/flac", e.token, nil, nil); code != 501 {
		t.Errorf("flac: %d", code)
	}

	// title through POST .../song, then the library
	if code, row := e.api("POST", "/api/sessions/"+id+"/song", map[string]any{"title": "Evening", "rating": 1}); code != 200 || row["title"] != "Evening" {
		t.Errorf("song: %d %v", code, row)
	}

	// upload several MB, streamed
	payload := bytes.Repeat([]byte("studio809"), 600_000) // 5.4 MB
	code, b = e.do(e.hc, "POST", "/api/library/upload", e.token, bytes.NewReader(payload), map[string]string{"X-Filename": "my%20take.flac"})
	var row map[string]any
	_ = json.Unmarshal(b, &row)
	upSong, _ := row["song"].(map[string]any) // the song object, as the real job.public()
	if code != 200 || upSong["title"] != "my take" || row["status"] != "complete" || row["id"] == nil {
		t.Fatalf("upload: %d %s", code, b)
	}
	// No SheetSage2 in the mock by default: its 409 comes through untouched.
	code, b = e.do(e.hc, "POST", "/api/sessions/"+row["id"].(string)+"/score", e.token, strings.NewReader("{}"), nil)
	if code != 409 || !strings.Contains(string(b), `"install":true`) {
		t.Errorf("score of an upload: %d %s", code, b)
	}
	code, lib := e.api("GET", "/api/sessions?q=zzquery-not-here", nil)
	if code != 200 || len(lib["sessions"].([]any)) != 0 {
		t.Errorf("empty search: %d %v", code, lib)
	}
	code, lib = e.api("GET", "/api/sessions?sort=newest", nil)
	titles := ""
	for _, s := range lib["sessions"].([]any) {
		titles += s.(map[string]any)["title"].(string) + "|"
	}
	if code != 200 || !strings.Contains(titles, "my take") || !strings.Contains(titles, "Evening") {
		t.Errorf("library: %d %s", code, titles)
	}
	if code, _ := e.do(e.hc, "GET", "/examples.json", e.token, nil, nil); code != 200 {
		t.Errorf("examples: %d", code)
	}

	// what must not pass
	for _, c := range [][2]string{
		{"POST", "/api/shutdown"}, {"GET", "/api/settings"}, {"POST", "/api/settings"},
		{"POST", "/api/model/initialize"}, {"POST", "/api/update"}, {"GET", "/api/profile"},
		{"GET", "/api/desktop"}, {"GET", "/api/prompts"}, {"POST", "/api/library"},
		{"POST", "/api/sessions/" + id + "/cover"}, {"GET", "/"}, {"GET", "/api/sessions/%2e%2e/shutdown"},
	} {
		code, b := e.do(e.hc, c[0], c[1], e.token, strings.NewReader("{}"), nil)
		if code != 404 || !strings.Contains(string(b), "not_allowed") {
			t.Errorf("%s %s: %d %s", c[0], c[1], code, b)
		}
	}
	for _, r := range e.mock.Records() {
		switch {
		case r.Path == "/api/shutdown", r.Path == "/api/settings", r.Path == "/api/update", r.Path == "/",
			r.Path == "/api/desktop", r.Path == "/api/prompts", r.Path == "/api/profile",
			strings.HasPrefix(r.Path, "/api/model/"),
			r.Method == "POST" && r.Path == "/api/library",
			r.Method == "POST" && strings.HasSuffix(r.Path, "/cover"),
			strings.Contains(r.Path, ".."):
			t.Errorf("a blocked request reached ACE Music: %s %s", r.Method, r.Path)
		}
	}

	// the guard of ACE Music is satisfied only through the relay
	direct, _ := http.NewRequest("GET", e.up.URL+"/api/info", nil)
	direct.Host = "192.168.1.5:23765"
	resp, err := http.DefaultClient.Do(direct)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("mock with a LAN Host: %d, want 403", resp.StatusCode)
	}
	// ... and what ACE Music saw from the relay had a loopback Host and no secrets
	relayed := 0
	for _, r := range e.mock.Records() {
		if r.Status == 403 {
			continue // the direct request above
		}
		relayed++
		if !strings.HasPrefix(r.Host, "127.0.0.1:") {
			t.Errorf("upstream saw Host %q for %s", r.Host, r.Path)
		}
		if r.Authorization != "" || r.Cookie != "" || r.Origin != "" || r.Forwarded != "" || r.XForwarded != "" {
			t.Errorf("secrets reached ACE Music in %s %s: %+v", r.Method, r.Path, r)
		}
	}
	if relayed < 10 {
		t.Errorf("only %d relayed requests were recorded", relayed)
	}

	// revoke: the token stops working at once
	if ok, err := e.rl.Store.Remove(paired.DeviceID); err != nil || !ok {
		t.Fatal("revoke", ok, err)
	}
	if code, _ := e.do(e.hc, "GET", "/api/info", e.token, nil, nil); code != 401 {
		t.Errorf("revoked token: %d", code)
	}

	// logs: no token, code, header, query or body
	logs := e.logs.String()
	for _, secret := range []string{e.token, uri.Code, "Bearer", "SECRETCAPTION123", "zzquery-not-here", "since=", "studio809"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log contains %q", secret)
		}
	}
	if !strings.Contains(logs, "path=/api/sessions") || !strings.Contains(logs, "status=200") {
		t.Errorf("request lines missing from the log:\n%s", logs)
	}
}

func TestWrongPinFails(t *testing.T) {
	e := newEnv(t)
	other := strings.Repeat("A", 43)
	if other == e.pin {
		t.Fatal("pin collision")
	}
	bad := pinnedClient(other)
	_, err := bad.Get(e.base + "/relay/v1/hello")
	if err == nil || !strings.Contains(err.Error(), "pin mismatch") {
		t.Fatalf("a client with the wrong pin must fail in TLS: %v", err)
	}
	// a client that trusts the system roots does not accept the self-signed certificate either
	plain := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	if _, err := plain.Get(e.base + "/relay/v1/hello"); err == nil {
		t.Fatal("a self-signed certificate must not pass normal verification")
	}
	if len(e.mock.Records()) != 0 {
		t.Error("nothing should have reached ACE Music")
	}
}

func TestTLS12Refused(t *testing.T) {
	e := newEnv(t)
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12},
	}}
	if _, err := c.Get(e.base + "/relay/v1/hello"); err == nil {
		t.Fatal("TLS 1.2 must be refused")
	}
}

func TestPlainHTTPRefused(t *testing.T) {
	e := newEnv(t)
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(strings.Replace(e.base, "https", "http", 1) + "/relay/v1/hello")
	if err == nil {
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == 200 {
			t.Fatalf("plain HTTP was served: %s", b)
		}
	}
}

func TestRateLimit429(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < auth.MaxFailures; i++ {
		if code, _ := e.do(e.hc, "GET", "/api/info", "bad-token", nil, nil); code != 401 {
			t.Fatalf("failure %d: %d", i, code)
		}
	}
	code, b := e.do(e.hc, "GET", "/api/info", "bad-token", nil, nil)
	if code != 429 || !strings.Contains(string(b), "rate_limited") {
		t.Fatalf("after %d failures: %d %s", auth.MaxFailures, code, b)
	}
	// hello is under the same block
	if code, _ := e.do(e.hc, "GET", "/relay/v1/hello", "", nil, nil); code != 429 {
		t.Errorf("hello while blocked: %d", code)
	}
}

func TestPairingOneWinner(t *testing.T) {
	for round := 0; round < 4; round++ {
		t.Run(fmt.Sprint("round", round), func(t *testing.T) {
			e := newEnv(t)
			uri, _, _ := e.rl.OpenPairing()
			const n = 6
			var wg sync.WaitGroup
			start := make(chan struct{})
			codes := make([]int, n)
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					body, _ := json.Marshal(map[string]string{"code": uri.Code, "device": fmt.Sprint("phone", i)})
					<-start
					codes[i], _ = e.do(pinnedClient(e.pin), "POST", "/relay/v1/pair", "", bytes.NewReader(body), nil)
				}(i)
			}
			close(start)
			wg.Wait()
			wins := 0
			for _, c := range codes {
				if c == 200 {
					wins++
				}
			}
			if wins != 1 || e.rl.Store.Count() != 1 {
				t.Fatalf("codes %v, devices %d: exactly one pairing must succeed", codes, e.rl.Store.Count())
			}
		})
	}
}

func TestFiveWrongCodesCloseWindow(t *testing.T) {
	e := newEnv(t)
	uri, _, _ := e.rl.OpenPairing()
	for i := 0; i < 5; i++ {
		b, _ := json.Marshal(map[string]string{"code": "BBBBBBBBBBBBBBBBBBBBBB", "device": "x"})
		if code, _ := e.do(e.hc, "POST", "/relay/v1/pair", "", bytes.NewReader(b), nil); code != 403 {
			t.Fatalf("try %d: %d", i, code)
		}
	}
	b, _ := json.Marshal(map[string]string{"code": uri.Code, "device": "x"})
	code, body := e.do(e.hc, "POST", "/relay/v1/pair", "", bytes.NewReader(b), nil)
	if code != 403 || !strings.Contains(string(body), "pairing_closed") {
		t.Fatalf("after 5 wrong codes the right one must not work: %d %s", code, body)
	}
	if e.rl.Store.Count() != 0 {
		t.Error("a device was added")
	}
}

func TestUpstreamStoppedThen502(t *testing.T) {
	e := newEnv(t)
	e.token, _ = e.pair("phone")
	e.up.Close()
	code, b := e.do(e.hc, "GET", "/api/info", e.token, nil, nil)
	if code != 502 || !strings.Contains(string(b), "upstream_down") {
		t.Fatalf("upstream stopped: %d %s", code, b)
	}
	_, st := e.api("GET", "/relay/v1/status", nil)
	if up, _ := st["upstream"].(map[string]any); up["reachable"] != false {
		t.Errorf("status %v", st)
	}
}
