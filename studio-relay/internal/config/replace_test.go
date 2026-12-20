package config

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// ---- Replace (re-pairing the same phone) ----

func TestReplaceSwapsTheTokenAndKeepsOneDevice(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	first, err := s.Add("phone", hashOf('a'))
	if err != nil {
		t.Fatal(err)
	}
	d, replaced, err := s.Replace(hashOf('a'), "phone 2", hashOf('b'))
	if err != nil || !replaced {
		t.Fatalf("Replace: replaced=%v err=%v", replaced, err)
	}
	if d.ID != first.ID || !d.Created.Equal(first.Created) {
		t.Errorf("id/created must stay: %+v vs %+v", d, first)
	}
	if s.Count() != 1 {
		t.Fatalf("devices = %d, want 1", s.Count())
	}
	if _, ok := s.Find(hashOf('a')); ok {
		t.Error("old token still accepted")
	}
	if got, ok := s.Find(hashOf('b')); !ok || got.ID != first.ID || got.Name != "phone 2" {
		t.Errorf("new token: %+v %v", got, ok)
	}
}

func TestReplaceWithUnknownOrEmptyOldTokenAddsANewDevice(t *testing.T) {
	s, _ := Open(t.TempDir(), nil)
	a, _ := s.Add("a", hashOf('a'))
	for _, old := range []string{"", hashOf('z')} {
		d, replaced, err := s.Replace(old, "new", hashOf(byte('0'+len(old)%7)))
		if err != nil || replaced {
			t.Fatalf("old=%q: replaced=%v err=%v", old, replaced, err)
		}
		if d.ID == a.ID {
			t.Errorf("old=%q: must be a new device", old)
		}
	}
	if _, ok := s.Find(hashOf('a')); !ok {
		t.Error("an unrelated device lost its token")
	}
	if s.Count() != 3 {
		t.Errorf("devices = %d, want 3", s.Count())
	}
}

// A device removed by another process (revoke) is not brought back by a
// Replace that names its old token: that token finds nothing, so a new entry is
// added and the revoked token stays dead.
func TestReplaceDoesNotResurrectARevokedDevice(t *testing.T) {
	dir := t.TempDir()
	running, _ := Open(dir, nil)
	cli, _ := Open(dir, nil)
	d, _ := running.Add("phone", hashOf('a'))
	if removed, err := cli.Remove(d.ID); err != nil || !removed {
		t.Fatal(removed, err)
	}
	nd, replaced, err := running.Replace(hashOf('a'), "phone", hashOf('b'))
	if err != nil || replaced || nd.ID == d.ID {
		t.Fatalf("replaced=%v id=%s err=%v", replaced, nd.ID, err)
	}
	if _, ok := running.Find(hashOf('a')); ok {
		t.Error("revoked token works again")
	}
}

// After a Replace, a revoke from another process takes effect on the next Find.
func TestRevokeAfterReplaceIsSeenByTheRunningStore(t *testing.T) {
	dir := t.TempDir()
	running, _ := Open(dir, nil)
	cli, _ := Open(dir, nil)
	if _, err := running.Add("phone", hashOf('a')); err != nil {
		t.Fatal(err)
	}
	d, replaced, err := running.Replace(hashOf('a'), "phone", hashOf('b'))
	if err != nil || !replaced {
		t.Fatal(replaced, err)
	}
	if _, ok := running.Find(hashOf('b')); !ok {
		t.Fatal("new token must work")
	}
	if removed, err := cli.Remove(d.ID); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if _, ok := running.Find(hashOf('b')); ok {
		t.Error("revoked (after replace) token still accepted")
	}
}

// ---- P3: Find is not stalled while a writer waits for the lock file ----

func TestFindIsNotBlockedWhileAWriterWaitsForTheLock(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	if _, err := s.Add("a", hashOf('a')); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockDir(dir) // another process is writing
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	oldWait := lockWait
	lockWait = 1500 * time.Millisecond
	t.Cleanup(func() { lockWait = oldWait })

	done := make(chan error, 1)
	go func() { _, err := s.Add("b", hashOf('b')); done <- err }()
	time.Sleep(100 * time.Millisecond) // the writer is now waiting

	t0 := time.Now()
	_, ok := s.Find(hashOf('a'))
	took := time.Since(t0)
	if !ok {
		t.Error("paired token refused")
	}
	if took > 400*time.Millisecond {
		t.Errorf("Find waited %v for a writer's lock", took)
	}
	if err := <-done; err == nil {
		t.Error("the writer should have timed out on the held lock")
	}
}

// ---- P3: a transient stat failure does not refuse a paired phone ----

func TestFindRetriesATransientStatFailure(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	if _, err := s.Add("a", hashOf('a')); err != nil {
		t.Fatal(err)
	}
	var fails atomic.Int32
	fails.Store(2)
	real := statFile
	statFile = func(p string) (os.FileInfo, error) {
		if filepath.Base(p) == DevicesFile && fails.Add(-1) >= 0 {
			return nil, errors.New("sharing violation (test)")
		}
		return real(p)
	}
	t.Cleanup(func() { statFile = real })
	if _, ok := s.Find(hashOf('a')); !ok {
		t.Error("a two-time stat hiccup refused a paired phone")
	}
}

// A stat that keeps failing still refuses (fail closed).
func TestFindStillFailsClosedWhenStatKeepsFailing(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	_, _ = s.Add("a", hashOf('a'))
	real := statFile
	statFile = func(p string) (os.FileInfo, error) { return nil, errors.New("denied (test)") }
	t.Cleanup(func() { statFile = real })
	if _, ok := s.Find(hashOf('a')); ok {
		t.Error("must refuse when devices.json cannot be checked")
	}
}
