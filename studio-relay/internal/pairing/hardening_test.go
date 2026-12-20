package pairing

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPairingConstantsAreTheSpecifiedNumbers(t *testing.T) {
	if WindowTTL != 10*time.Minute || MaxAttempts != 5 || CodeBytes != 16 || MaxHosts != 4 {
		t.Errorf("WindowTTL=%v MaxAttempts=%d CodeBytes=%d MaxHosts=%d", WindowTTL, MaxAttempts, CodeBytes, MaxHosts)
	}
	c, _ := NewCode()
	if len(c) != 22 { // 128 bits, base64url without padding
		t.Errorf("code %q has %d characters, want 22", c, len(c))
	}
}

func TestWindowClosesAtTenMinutesExactly(t *testing.T) {
	clk := newClock()
	m := NewManager(clk.Now)
	code, expires, _ := m.Open()
	if want := clk.Now().Add(10 * time.Minute); !expires.Equal(want) {
		t.Errorf("expires %v, want %v", expires, want)
	}
	clk.Add(9*time.Minute + 59*time.Second)
	if !m.IsOpen() {
		t.Fatal("closed at 9:59")
	}
	if err := m.Redeem(code); err != nil {
		t.Fatalf("right code at 9:59: %v", err)
	}

	code, _, _ = m.Open()
	clk.Add(10 * time.Minute)
	if m.IsOpen() {
		t.Error("still open at 10:00")
	}
	if err := m.Redeem(code); err != ErrClosed {
		t.Errorf("right code at 10:00: %v, want ErrClosed", err)
	}
}

// A wrong code is refused whatever it looks like, including one of the right
// length and one that differs from the right code in the last character only.
func TestWrongCodeOfTheRightShapeIsRefused(t *testing.T) {
	m := NewManager(newClock().Now)
	for i := 0; i < 6; i++ {
		code, _, _ := m.Open() // a fresh window each time, so the attempt limit hides nothing
		other := byte('A')     // a character that is neither the first nor the last one of the code
		for other == code[0] || other == code[len(code)-1] {
			other++
		}
		wrongs := []string{
			strings.Repeat("A", len(code)),
			code[:len(code)-1] + string(other),
			string(other) + code[1:],
			code + "A",
			code[:len(code)-1],
			"",
		}
		if err := m.Redeem(wrongs[i]); err != ErrInvalid {
			t.Errorf("Redeem(%q) = %v, want ErrInvalid", wrongs[i], err)
		}
	}
}

func TestWrongCodesAreCountedAsInvalidNotClosed(t *testing.T) {
	m := NewManager(newClock().Now)
	code, _, _ := m.Open()
	wrong := strings.Repeat("A", len(code))
	if wrong == code {
		wrong = strings.Repeat("B", len(code))
	}
	if err := m.Redeem(wrong); err != ErrInvalid {
		t.Errorf("same-length wrong code: %v, want ErrInvalid", err)
	}
	if err := m.Redeem(code); err != nil {
		t.Errorf("the right code still works after one wrong try: %v", err)
	}
}

func TestParseURIRefusesZonesAndTooManyHosts(t *testing.T) {
	good := URI{Version: 1, Hosts: []string{"192.168.1.20"}, Port: 23800,
		Code: "0123456789abcdefghijkl", Pin: "0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"}
	if _, err := ParseURI(good.String()); err != nil {
		t.Fatalf("the base URI should parse: %v", err)
	}
	for name, hosts := range map[string][]string{
		"zone":       {"fe80::1%eth0"},
		"zone2":      {"192.168.1.20", "fe80::1%25"},
		"five hosts": {"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5"},
		"a name":     {"example.com"},
	} {
		u := good
		u.Hosts = hosts
		if _, err := ParseURI(u.String()); err == nil {
			t.Errorf("%s accepted: %s", name, u.String())
		}
	}
	// the zone written by hand, percent-encoded the way a QR code would carry it
	raw := "studiorelay://pair?v=1&h=" + url.QueryEscape("fe80::1%eth0") + "&p=23800&c=" + good.Code + "&f=" + good.Pin
	if _, err := ParseURI(raw); err == nil {
		t.Errorf("zone accepted: %s", raw)
	}
	u := good
	u.Hosts = []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "fd00::4"}
	if got, err := ParseURI(u.String()); err != nil || len(got.Hosts) != 4 {
		t.Errorf("four hosts must be accepted: %v %v", got.Hosts, err)
	}
}
