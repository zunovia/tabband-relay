package certs

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
	"time"
)

var pinRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func TestGenerateLoadPin(t *testing.T) {
	dir := t.TempDir()
	ips := []net.IP{net.ParseIP("192.168.1.20")}
	now := time.Now()
	r1, err := LoadOrCreate(dir, ips, now)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Created {
		t.Error("first call should create")
	}
	if !pinRe.MatchString(r1.Pin) {
		t.Errorf("pin format: %q", r1.Pin)
	}
	r2, err := LoadOrCreate(dir, ips, now)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Created || r2.Reissued {
		t.Error("second call should only load")
	}
	if r1.Pin != r2.Pin {
		t.Error("pin changed between loads")
	}
	leaf, err := x509.ParseCertificate(r2.Certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if Pin(leaf) != r2.Pin {
		t.Error("Pin(cert) mismatch")
	}
	if got := leaf.NotAfter.Sub(leaf.NotBefore); got < 9*365*24*time.Hour {
		t.Errorf("validity too short: %v", got)
	}
	found := false
	for _, ip := range leaf.IPAddresses {
		if ip.Equal(ips[0]) {
			found = true
		}
	}
	if !found {
		t.Error("SAN lacks the LAN IP")
	}
	hasLocal := false
	for _, n := range leaf.DNSNames {
		if n == LocalName {
			hasLocal = true
		}
	}
	if !hasLocal {
		t.Error("SAN lacks studio-relay.local")
	}
	if leaf.PublicKeyAlgorithm != x509.ECDSA {
		t.Error("not ECDSA")
	}
}

func TestReissueKeepsPin(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	r1, err := LoadOrCreate(dir, []net.IP{net.ParseIP("192.168.1.20")}, now)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := LoadOrCreate(dir, []net.IP{net.ParseIP("10.1.2.3")}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Reissued {
		t.Error("new IP should reissue")
	}
	if r1.Pin != r2.Pin {
		t.Error("reissue must keep the pin")
	}
	leaf, _ := x509.ParseCertificate(r2.Certificate.Certificate[0])
	ok := false
	for _, ip := range leaf.IPAddresses {
		if ip.Equal(net.ParseIP("10.1.2.3")) {
			ok = true
		}
	}
	if !ok {
		t.Error("new IP missing in SAN")
	}
}

func TestKeyFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits are not meaningful on Windows")
	}
	dir := t.TempDir()
	if _, err := LoadOrCreate(dir, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %v", st.Mode().Perm())
	}
}

func TestMismatchedKeyRejected(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreate(dir, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	other, _ := NewKey()
	kp, _ := KeyPEM(other)
	if err := os.WriteFile(filepath.Join(dir, KeyFile), kp, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(dir, nil, time.Now()); err == nil {
		t.Error("mismatched cert and key must be rejected")
	}
}

type pinVector struct {
	Version     int      `json:"version"`
	Description string   `json:"description"`
	CertPEM     string   `json:"cert_pem"`
	Pin         string   `json:"pin"`
	OtherPin    string   `json:"other_pin"`
	SANIPs      []string `json:"san_ips"`
}

const vectorPath = "../../../testvectors/pin.json"

// TestWriteVectors regenerates testvectors/pin.json when STUDIORELAY_WRITE_VECTORS=1.
func TestWriteVectors(t *testing.T) {
	if os.Getenv("STUDIORELAY_WRITE_VECTORS") != "1" {
		t.Skip("set STUDIORELAY_WRITE_VECTORS=1 to regenerate")
	}
	certPEM, _, err := Generate([]net.IP{net.ParseIP("192.168.1.20")}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	otherPEM, _, err := Generate(nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pin, _ := PinFromPEM(certPEM)
	other, _ := PinFromPEM(otherPEM)
	v := pinVector{
		Version:     1,
		Description: "Self-signed certificate made by studio-relay (internal/certs). pin = base64url(no padding) of SHA-256 over the certificate's SubjectPublicKeyInfo DER. other_pin belongs to a different key and must be rejected.",
		CertPEM:     string(certPEM),
		Pin:         pin,
		OtherPin:    other,
		SANIPs:      []string{"127.0.0.1", "::1", "192.168.1.20"},
	}
	data, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(vectorPath, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVectors(t *testing.T) {
	data, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var v pinVector
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if v.Version != 1 {
		t.Fatalf("version %d", v.Version)
	}
	pin, err := PinFromPEM([]byte(v.CertPEM))
	if err != nil {
		t.Fatal(err)
	}
	if pin != v.Pin {
		t.Errorf("pin = %s, vector says %s", pin, v.Pin)
	}
	if !pinRe.MatchString(v.Pin) || !pinRe.MatchString(v.OtherPin) || v.Pin == v.OtherPin {
		t.Error("bad vector pins")
	}
	block, _ := pem.Decode([]byte(v.CertPEM))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range v.SANIPs {
		ok := false
		for _, ip := range cert.IPAddresses {
			if ip.Equal(net.ParseIP(s)) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("SAN lacks %s", s)
		}
	}
}
