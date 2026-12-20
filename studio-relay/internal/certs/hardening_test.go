package certs

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type permLog struct {
	files map[string]os.FileMode
	dirs  []os.FileMode
}

// recordPerms notes which permissions are asked for where they are passed on:
// Windows has no POSIX mode bits to read back from the disk.
func recordPerms(t *testing.T) *permLog {
	t.Helper()
	l := &permLog{files: map[string]os.FileMode{}}
	origWrite, origMkdir := writeFile, mkdirAll
	writeFile = func(path string, data []byte, perm os.FileMode) error {
		l.files[filepath.Base(path)] = perm
		return origWrite(path, data, perm)
	}
	mkdirAll = func(path string, perm os.FileMode) error {
		l.dirs = append(l.dirs, perm)
		return origMkdir(path, perm)
	}
	t.Cleanup(func() { writeFile, mkdirAll = origWrite, origMkdir })
	return l
}

func TestKeyIsWrittenPrivateAndFolderToo(t *testing.T) {
	l := recordPerms(t)
	dir := filepath.Join(t.TempDir(), "cfg")
	if _, err := LoadOrCreate(dir, []net.IP{net.ParseIP("192.168.1.20")}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := l.files[KeyFile]; got != 0o600 {
		t.Errorf("key.pem is written with %o, want 600", got)
	}
	if got := l.files[CertFile]; got != 0o644 {
		t.Errorf("cert.pem is written with %o, want 644", got)
	}
	if len(l.dirs) != 1 || l.dirs[0] != 0o700 {
		t.Errorf("folder permissions %o, want 700", l.dirs)
	}

	// signing the certificate again never touches the key file
	l.files = map[string]os.FileMode{}
	if r, err := LoadOrCreate(dir, []net.IP{net.ParseIP("10.9.8.7")}, time.Now()); err != nil || !r.Reissued {
		t.Fatalf("expected a reissue: %v", err)
	}
	if _, rewritten := l.files[KeyFile]; rewritten {
		t.Error("the key file was rewritten on a reissue")
	}
	if got := l.files[CertFile]; got != 0o644 {
		t.Errorf("reissued cert.pem is written with %o, want 644", got)
	}
}

// A certificate that does not belong to the key is refused with the way out
// named (not silently used, not silently replaced).
func TestMismatchedKeyIsRefusedWithAClearMessage(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreate(dir, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	certBefore, _ := os.ReadFile(filepath.Join(dir, CertFile))
	other, _ := NewKey()
	kp, _ := KeyPEM(other)
	if err := os.WriteFile(filepath.Join(dir, KeyFile), kp, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreate(dir, nil, time.Now())
	if err == nil {
		t.Fatal("mismatch accepted")
	}
	if !strings.Contains(err.Error(), "do not match") || !strings.Contains(err.Error(), "reset") {
		t.Errorf("the message does not say what is wrong and what to do: %v", err)
	}
	certAfter, _ := os.ReadFile(filepath.Join(dir, CertFile))
	if string(certAfter) != string(certBefore) {
		t.Error("the certificate was replaced")
	}
}

func TestReissueHappensForANewAddressAndNearExpiry(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	ips := []net.IP{net.ParseIP("192.168.1.20")}
	r1, err := LoadOrCreate(dir, ips, now)
	if err != nil || !r1.Created {
		t.Fatal(err)
	}
	if r, _ := LoadOrCreate(dir, ips, now.Add(24*time.Hour)); r.Reissued {
		t.Error("reissued for no reason")
	}
	// the same address in a different spelling is still the same address
	if r, _ := LoadOrCreate(dir, []net.IP{net.ParseIP("::ffff:192.168.1.20")}, now); r.Reissued {
		t.Error("reissued for the same address")
	}
	if r, _ := LoadOrCreate(dir, append(ips, net.ParseIP("10.0.0.9")), now); !r.Reissued {
		t.Error("a new address must be put in the certificate")
	}
	// 29 days before the end it is signed again, with the same key
	late := now.Add(Validity - 29*24*time.Hour)
	r4, err := LoadOrCreate(dir, append(ips, net.ParseIP("10.0.0.9")), late)
	if err != nil || !r4.Reissued || r4.Pin != r1.Pin {
		t.Errorf("near expiry: reissued=%v samePin=%v err=%v", r4 != nil && r4.Reissued, r4 != nil && r4.Pin == r1.Pin, err)
	}
}
