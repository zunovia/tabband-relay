package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func hashOf(c byte) string { return strings.Repeat(string(c), 64) }

// A second Store on the same folder stands for the "studio-relay revoke"
// process. The running relay's Store must refuse the token at its next Find.
func TestRevokeByOtherStoreIsSeenByRunningStore(t *testing.T) {
	dir := t.TempDir()
	running, _ := Open(dir, nil)
	d, err := running.Add("phone", hashOf('a'))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); !ok {
		t.Fatal("paired token must work")
	}
	cli, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := cli.Remove(d.ID); err != nil || !removed {
		t.Fatalf("Remove: %v %v", removed, err)
	}
	if _, ok := running.Find(hashOf('a')); ok {
		t.Fatal("revoked token still accepted by the running store")
	}
	if running.Count() != 0 {
		t.Errorf("Count = %d after revoke", running.Count())
	}
}

// The running relay's Touch and Add must not bring a revoked phone back.
func TestRunningStoreDoesNotResurrectRevokedDevice(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	dir := t.TempDir()
	running, _ := Open(dir, clock)
	a, _ := running.Add("a", hashOf('a'))
	b, _ := running.Add("b", hashOf('b'))
	cli, _ := Open(dir, clock)
	if removed, err := cli.Remove(a.ID); err != nil || !removed {
		t.Fatal(removed, err)
	}

	// Touch of the revoked device (the running store still thinks it exists
	// until its next read) and of a live one, a minute later.
	now = now.Add(5 * time.Minute)
	running.Touch(a.ID)
	running.Touch(b.ID)
	c, err := running.Add("c", hashOf('c'))
	if err != nil {
		t.Fatal(err)
	}

	fresh, err := Open(dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, d := range fresh.List() {
		got[d.ID] = true
	}
	if got[a.ID] {
		t.Fatal("revoked device came back in devices.json")
	}
	if !got[b.ID] || !got[c.ID] || len(got) != 2 {
		t.Fatalf("devices in file: %v (want b and c)", got)
	}
	if _, ok := fresh.Find(hashOf('a')); ok {
		t.Error("revoked token found")
	}
	for _, d := range fresh.List() {
		if d.ID == b.ID && !d.LastSeen.Equal(now) {
			t.Errorf("Touch of a live device was lost: %v", d.LastSeen)
		}
	}
}

// Revoke by another process while this one holds a stale list and then Touches:
// the touch must be a no-op for the removed device (no write at all).
func TestTouchOfRemovedDeviceWritesNothing(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	running, _ := Open(dir, func() time.Time { return now })
	a, _ := running.Add("a", hashOf('a'))
	cli, _ := Open(dir, nil)
	_, _ = cli.Remove(a.ID)
	before, _ := os.ReadFile(filepath.Join(dir, DevicesFile))
	now = now.Add(time.Hour)
	running.Touch(a.ID)
	after, _ := os.ReadFile(filepath.Join(dir, DevicesFile))
	if string(before) != string(after) {
		t.Errorf("Touch rewrote the file:\nbefore %s\nafter %s", before, after)
	}
}

func TestBrokenFileRefusesInsteadOfAllowing(t *testing.T) {
	dir := t.TempDir()
	running, _ := Open(dir, nil)
	if _, err := running.Add("a", hashOf('a')); err != nil {
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); !ok {
		t.Fatal("setup")
	}
	path := filepath.Join(dir, DevicesFile)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); ok {
		t.Fatal("a broken devices.json must refuse the token")
	}
	// Writers refuse too, and do not overwrite the broken file.
	if _, err := running.Add("b", hashOf('b')); err == nil {
		t.Error("Add on a broken file must fail")
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Errorf("broken file was overwritten: %s", b)
	}
	// An unknown version is refused the same way.
	if err := os.WriteFile(path, []byte(`{"version":9,"devices":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); ok {
		t.Error("unknown version must refuse")
	}
	// Repairing the file brings service back (the failed read is not sticky).
	if err := os.WriteFile(path, []byte(`{"version":1,"devices":[{"id":"01020304","name":"x","token_sha256":"`+hashOf('a')+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); !ok {
		t.Error("repaired file should work again")
	}
}

func TestDeletedFileMeansNoDevices(t *testing.T) {
	dir := t.TempDir()
	running, _ := Open(dir, nil)
	_, _ = running.Add("a", hashOf('a'))
	if err := Reset(dir); err != nil {
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); ok {
		t.Error("token works after reset")
	}
}

// Read says "could not read" for a broken file (the page must not show "none yet"),
// and says nothing is wrong for a missing file (no phone has paired yet).
func TestReadTellsUnreadableFromEmpty(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	if devs, err := s.Read(); err != nil || len(devs) != 0 {
		t.Fatalf("no file: %v %v", devs, err)
	}
	if _, err := s.Add("a", hashOf('a')); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, DevicesFile)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if devs, err := s.Read(); err == nil || len(devs) != 0 {
		t.Fatalf("broken file: %v %v, want an error and no devices", devs, err)
	}
	if got := s.List(); len(got) != 0 {
		t.Errorf("List on a broken file = %v", got)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"devices":[{"id":"01020304","name":"x","token_sha256":"`+hashOf('a')+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if devs, err := s.Read(); err != nil || len(devs) != 1 {
		t.Errorf("repaired: %v %v", devs, err)
	}
}

// Same-size rewrite inside one timestamp tick must still be noticed.
func TestSameSizeSwapIsNoticed(t *testing.T) {
	dir := t.TempDir()
	running, _ := Open(dir, nil)
	_, _ = running.Add("a", hashOf('a'))
	if _, ok := running.Find(hashOf('a')); !ok {
		t.Fatal("setup")
	}
	cli, _ := Open(dir, nil)
	for _, d := range cli.List() {
		_, _ = cli.Remove(d.ID)
	}
	if _, err := cli.Add("a", hashOf('b')); err != nil { // same name, hash of equal length
		t.Fatal(err)
	}
	if _, ok := running.Find(hashOf('a')); ok {
		t.Error("old token accepted after swap")
	}
	if _, ok := running.Find(hashOf('b')); !ok {
		t.Error("new token not seen")
	}
}

// Two Stores (two processes) writing at once: nothing is lost or duplicated.
func TestTwoStoresWriteWithoutLosingEachOther(t *testing.T) {
	dir := t.TempDir()
	s1, _ := Open(dir, nil)
	s2, _ := Open(dir, nil)
	const n = 15
	var wg sync.WaitGroup
	for i, s := range []*Store{s1, s2} {
		wg.Add(1)
		go func(i int, s *Store) {
			defer wg.Done()
			for j := 0; j < n; j++ {
				if _, err := s.Add(fmt.Sprintf("s%d-%d", i, j), fmt.Sprintf("%064x", i*1000+j)); err != nil {
					t.Error(err)
				}
			}
		}(i, s)
	}
	wg.Wait()
	fresh, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Count() != 2*n {
		t.Fatalf("file has %d devices, want %d", fresh.Count(), 2*n)
	}
}

func TestReadingIsNotBlockedByTheLock(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	unlock, err := lockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	// Reading is not blocked by the lock.
	if _, ok := s.Find(hashOf('a')); ok {
		t.Error("unexpected device")
	}
}

// While another process rewrites devices.json over and over (rename over the
// file), a reader must never refuse a device that stays paired the whole time.
func TestReadersSurviveRewritesByAnotherStore(t *testing.T) {
	dir := t.TempDir()
	reader, _ := Open(dir, nil)
	writer, _ := Open(dir, nil)
	stay, err := writer.Add("stays", hashOf('s'))
	if err != nil {
		t.Fatal(err)
	}
	_ = stay
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			d, err := writer.Add(fmt.Sprintf("tmp%d", i), fmt.Sprintf("%064x", i))
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := writer.Remove(d.ID); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	refused := 0
	end := time.Now().Add(1500 * time.Millisecond)
	n := 0
	for time.Now().Before(end) {
		n++
		if _, ok := reader.Find(hashOf('s')); !ok {
			refused++
		}
	}
	close(stop)
	<-done
	if refused != 0 {
		t.Errorf("%d of %d lookups of a paired device were refused during rewrites", refused, n)
	}
}
