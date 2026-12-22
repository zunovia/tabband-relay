package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"studiorelay/internal/auth"
	"studiorelay/internal/pairing"
	"studiorelay/internal/proxy"
	"studiorelay/internal/qr"
	"studiorelay/internal/relay"
)

func runCLI(stdin string, args ...string) (code int, out, errOut string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e, strings.NewReader(stdin))
	return code, o.String(), e.String()
}

func TestVersionAndUsage(t *testing.T) {
	if code, out, _ := runCLI("", "version"); code != 0 || !strings.HasPrefix(out, "studio-relay ") {
		t.Errorf("version: %d %q", code, out)
	}
	// No arguments starts the app form (it opens a browser), so it is not run here;
	// see TestAppRunsAndStops. The help text must describe it.
	if code, out, _ := runCLI("", "help"); code != 0 || !strings.Contains(out, "studio-relay app") || !strings.Contains(out, "--no-mdns") {
		t.Errorf("help: %d %q", code, out)
	}
	if code, _, _ := runCLI("", "bogus"); code != 2 {
		t.Errorf("unknown command: %d", code)
	}
}

func startRelay(t *testing.T, dir string) *relay.Relay {
	t.Helper()
	rl, err := relay.Start(relay.Options{
		Dir: dir, Listen: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Version: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		IPs:    []net.IP{net.ParseIP("192.168.1.20")}, Name: "テストPC",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rl.Shutdown(t.Context()) })
	return rl
}

func TestDevicesRevokeReset(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir)
	d1, _ := rl.Store.Add("Pixel 6a", strings.Repeat("a", 64))
	_, _ = rl.Store.Add("Tablet", strings.Repeat("b", 64))

	code, out, _ := runCLI("", "devices", "--config", dir)
	if code != 0 || !strings.Contains(out, "Pixel 6a") || !strings.Contains(out, "Tablet") || !strings.Contains(out, d1.ID) {
		t.Fatalf("devices: %d\n%s", code, out)
	}
	if code, _, e := runCLI("", "revoke", "nope", "--config", dir); code != 1 || !strings.Contains(e, "no phone") {
		t.Errorf("revoke unknown: %d %s", code, e)
	}
	if code, _, _ := runCLI("", "revoke", "--config", dir); code != 2 {
		t.Errorf("revoke without id: %d", code)
	}
	if code, out, _ := runCLI("", "revoke", d1.ID, "--config", dir); code != 0 || !strings.Contains(out, "Removed") {
		t.Errorf("revoke: %d %s", code, out)
	}
	_, out, _ = runCLI("", "devices", "--config", dir)
	if strings.Contains(out, "Pixel 6a") || !strings.Contains(out, "Tablet") {
		t.Errorf("after revoke:\n%s", out)
	}

	// reset: "n" cancels, "y" removes everything
	if code, out, _ := runCLI("n\n", "reset", "--config", dir); code != 1 || !strings.Contains(out, "Cancelled") {
		t.Errorf("reset n: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "cert.pem")); err != nil {
		t.Error("a cancelled reset must keep the certificate")
	}
	if code, _, _ := runCLI("y\n", "reset", "--config", dir); code != 0 {
		t.Errorf("reset y: %d", code)
	}
	for _, f := range []string{"cert.pem", "key.pem", "devices.json", "relay_id"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s survived the reset", f)
		}
	}
	if code, _, _ := runCLI("", "reset", "--yes", "--config", dir); code != 0 {
		t.Errorf("reset --yes on an empty folder: %d", code)
	}
}

func TestDevicesWithoutFolder(t *testing.T) {
	code, _, e := runCLI("", "devices", "--config", filepath.Join(t.TempDir(), "missing"))
	if code != 1 || !strings.Contains(e, "no settings folder") {
		t.Errorf("%d %s", code, e)
	}
}

func TestShowPairing(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir)
	png := filepath.Join(dir, "pair-qr.png")
	var out bytes.Buffer
	if err := showPairing(&out, rl, png, true); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(png); err != nil || st.Size() < 100 {
		t.Fatalf("QR picture missing: %v", err)
	}
	var uriText string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "studiorelay://") {
			uriText = line
		}
	}
	u, err := pairing.ParseURI(uriText)
	if err != nil {
		t.Fatalf("printed pairing text does not parse: %v\n%s", err, out.String())
	}
	if u.Pin != rl.Pin || u.Port != rl.Port || u.Hosts[0] != "192.168.1.20" || u.Name != "テストPC" {
		t.Errorf("uri %+v", u)
	}
	// the QR drawn on screen holds exactly the printed text
	want, _ := qr.Matrix(uriText)
	got := qr.ParseText(out.String()[strings.Index(out.String(), "█"):strings.Index(out.String(), "\nQR picture")])
	if len(got) != len(want) {
		t.Fatalf("QR size %d vs %d", len(got), len(want))
	}
	for y := range want {
		for x := range want[y] {
			if got[y][x] != want[y][x] {
				t.Fatalf("QR module (%d,%d) differs from the pairing text", x, y)
			}
		}
	}
	// the code in the QR is the one the relay accepts, once
	if err := rl.Pairing.Redeem(u.Code); err != nil {
		t.Errorf("code from the QR is not accepted: %v", err)
	}
}

func TestShowPairingWithoutUTF8(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir)
	var out bytes.Buffer
	if err := showPairing(&out, rl, filepath.Join(dir, "pair-qr.png"), false); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(out.String(), '█') || !strings.Contains(out.String(), "studiorelay://") {
		t.Errorf("fallback output:\n%s", out.String())
	}
}

// "revoke" is a separate process from "serve": a phone revoked from the CLI
// must be refused by the relay that is already running, and the running relay's
// own writes (last_seen, a new pairing) must not bring it back.
func TestRevokeReachesARunningRelay(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir)
	token, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	d, err := rl.Store.Add("Pixel 6a", hash)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, // loopback test; the pin is covered in e2e
	}}
	go func() { _ = rl.Serve() }()
	status := func() int {
		req, _ := http.NewRequest("GET", fmt.Sprintf("https://127.0.0.1:%d/api/info", rl.Port), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := status(); got == 401 {
		t.Fatalf("paired token refused: %d", got)
	}
	code, out, _ := runCLI("", "revoke", d.ID, "--config", dir)
	if code != 0 || !strings.Contains(out, "Removed") {
		t.Fatalf("revoke: %d %s", code, out)
	}
	if got := status(); got != 401 {
		t.Fatalf("revoked token on the running relay: %d, want 401", got)
	}
	// The running relay adds another phone: the revoked one stays gone.
	if _, err := rl.Store.Add("Tablet", strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != 401 {
		t.Fatalf("revoked token came back after the relay wrote devices.json: %d", got)
	}
	_, list, _ := runCLI("", "devices", "--config", dir)
	if strings.Contains(list, "Pixel 6a") || !strings.Contains(list, "Tablet") {
		t.Errorf("devices after revoke + add:\n%s", list)
	}
}

// A broken devices.json must refuse every token, not let them through.
func TestBrokenDevicesFileRefusesRunningRelay(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir)
	token, hash, _ := auth.NewToken()
	if _, err := rl.Store.Add("Pixel 6a", hash); err != nil {
		t.Fatal(err)
	}
	go func() { _ = rl.Serve() }()
	if err := os.WriteFile(filepath.Join(dir, "devices.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
	}}
	req, _ := http.NewRequest("GET", fmt.Sprintf("https://127.0.0.1:%d/api/info", rl.Port), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("broken devices.json: %d, want 401", resp.StatusCode)
	}
}

func TestPrintUpstreamShowsReadiness(t *testing.T) {
	cases := []struct {
		st   proxy.Status
		want string
	}{
		{proxy.Status{}, "not found yet"},
		{proxy.Status{Reachable: true, URL: "http://127.0.0.1:23765", Version: "0.3.1", Readiness: "ready"}, "ACE Music is ready"},
		{proxy.Status{Reachable: true, URL: "http://127.0.0.1:23765", Readiness: "warming"}, "still loading"},
		{proxy.Status{Reachable: true, URL: "http://127.0.0.1:23765", Readiness: "failed"}, "Restart ACE Music"},
		{proxy.Status{Reachable: true, URL: "http://127.0.0.1:23765", Readiness: "cold"}, "has not loaded its models"},
	}
	for _, c := range cases {
		var b bytes.Buffer
		printUpstream(&b, c.st)
		if !strings.Contains(b.String(), c.want) {
			t.Errorf("%+v: %q lacks %q", c.st, b.String(), c.want)
		}
	}
	// an old ACE Music that does not say: only the "found" line
	var b bytes.Buffer
	printUpstream(&b, proxy.Status{Reachable: true, URL: "u", Version: "v"})
	if strings.Count(b.String(), "\n") != 1 {
		t.Errorf("unknown readiness: %q", b.String())
	}
}

// With no local-network address there is nothing to put in a QR code: say so
// instead of showing a code with an empty h= (N1-3 / L7).
func TestNoAddressIsExplainedNotShownAsAQR(t *testing.T) {
	rl, err := relay.Start(relay.Options{
		Dir: t.TempDir(), Listen: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Version: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		IPs:    []net.IP{}, // non-nil and empty: this computer has no usable address
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rl.Shutdown(t.Context()) })
	var out bytes.Buffer
	if !refuseWithoutAddress(&out, rl) {
		t.Fatal("must refuse to show a pairing QR without an address")
	}
	if !strings.Contains(out.String(), "No local network address") || strings.Contains(out.String(), "studiorelay://") {
		t.Errorf("message: %q", out.String())
	}
	var banner bytes.Buffer
	printBanner(&banner, rl, "")
	if !strings.Contains(banner.String(), "no local network address found") {
		t.Errorf("banner: %q", banner.String())
	}
	rl2 := startRelay(t, t.TempDir())
	if refuseWithoutAddress(&out, rl2) {
		t.Error("an address exists: the QR must be shown")
	}
}

func TestSameIPs(t *testing.T) {
	a := []net.IP{net.ParseIP("192.168.1.2"), net.ParseIP("10.0.0.5")}
	b := []net.IP{net.ParseIP("10.0.0.5"), net.ParseIP("192.168.1.2")}
	if !sameIPs(a, b) || sameIPs(a, b[:1]) || sameIPs(a, []net.IP{a[0], net.ParseIP("10.0.0.6")}) || !sameIPs(nil, nil) {
		t.Error("sameIPs")
	}
}

// When the computer's addresses stop matching the QR code, one line asks for a new QR.
func TestWatchPairingSaysOnceWhenTheAddressChanged(t *testing.T) {
	dir := t.TempDir()
	rl := startRelay(t, dir) // the QR holds 192.168.1.20; listen 127.0.0.1 is what the computer "has" now
	if _, _, err := rl.OpenPairing(); err != nil {
		t.Fatal(err)
	}
	var out safeBuf
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		watchPairing(ctx, &out, rl, filepath.Join(dir, "pair-qr.png"), "127.0.0.1:0", 10*time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(4 * time.Second)
	for !strings.Contains(out.String(), "address changed") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(1200 * time.Millisecond) // another tick or two: still only one line
	cancel()
	<-done
	if n := strings.Count(out.String(), "address changed"); n != 1 {
		t.Errorf("warning printed %d times:\n%s", n, out.String())
	}
	// and nothing is said while the addresses match
	rl2, _ := relay.Start(relay.Options{
		Dir: t.TempDir(), Listen: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Version: "test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(func() { _ = rl2.Shutdown(t.Context()) })
	_, _, _ = rl2.OpenPairing()
	var out2 safeBuf
	ctx2, cancel2 := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel2()
	watchPairing(ctx2, &out2, rl2, filepath.Join(dir, "x.png"), "127.0.0.1:0", 10*time.Millisecond)
	if strings.Contains(out2.String(), "address changed") {
		t.Errorf("false alarm:\n%s", out2.String())
	}
}

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *safeBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
