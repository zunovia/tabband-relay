package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestOpenCreatesRelayID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sub", "cfg")
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.RelayID()) != 32 {
		t.Errorf("relay id %q", s.RelayID())
	}
	s2, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.RelayID() != s2.RelayID() {
		t.Error("relay id must be stable")
	}
}

func TestAddFindRemovePersist(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Add("Pixel 6a", "aa11")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Find("aa11"); !ok || got.ID != d.ID {
		t.Fatal("Find failed")
	}
	if _, ok := s.Find("aa12"); ok {
		t.Fatal("Find matched a wrong hash")
	}

	raw, err := os.ReadFile(filepath.Join(dir, DevicesFile))
	if err != nil {
		t.Fatal(err)
	}
	var f devicesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || len(f.Devices) != 1 {
		t.Fatalf("file: %s", raw)
	}

	s2, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Count() != 1 {
		t.Fatal("not persisted")
	}
	ok, err := s2.Remove(d.ID)
	if err != nil || !ok {
		t.Fatalf("Remove: %v %v", ok, err)
	}
	if ok, _ := s2.Remove(d.ID); ok {
		t.Error("second Remove should report false")
	}
	if _, found := s2.Find("aa11"); found {
		t.Error("revoked device still found")
	}
}

func TestDevicesFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits are not meaningful on Windows")
	}
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	if _, err := s.Add("x", "bb"); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, DevicesFile))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
}

func TestUnknownVersionRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DevicesFile), []byte(`{"version":2,"devices":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, nil); err == nil {
		t.Error("future version must be refused")
	}
}

func TestConcurrentAdds(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.Add(fmt.Sprintf("dev%d", i), fmt.Sprintf("%064x", i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if s.Count() != n {
		t.Fatalf("count %d", s.Count())
	}
	s2, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("file corrupted by concurrent writes: %v", err)
	}
	if s2.Count() != n {
		t.Fatalf("reloaded %d, want %d", s2.Count(), n)
	}
	ids := map[string]bool{}
	for _, d := range s2.List() {
		if ids[d.ID] {
			t.Fatal("duplicate device id")
		}
		ids[d.ID] = true
	}
}

func TestTouchThrottled(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, _ := Open(t.TempDir(), func() time.Time { return now })
	d, _ := s.Add("p", "cc")
	now = now.Add(10 * time.Second)
	s.Touch(d.ID)
	if got := s.List()[0].LastSeen; !got.Equal(d.LastSeen) {
		t.Error("touch within a minute should not write")
	}
	now = now.Add(2 * time.Minute)
	s.Touch(d.ID)
	if got := s.List()[0].LastSeen; !got.After(d.LastSeen) {
		t.Error("touch after a minute should update")
	}
}

func TestResetAndRevokeAll(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	_, _ = s.Add("a", "dd")
	if err := s.RevokeAll(); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 0 {
		t.Error("RevokeAll left devices")
	}
	_ = os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("x"), 0o644)
	if err := Reset(dir); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"cert.pem", DevicesFile, RelayIDFile} {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s still exists", n)
		}
	}
}
