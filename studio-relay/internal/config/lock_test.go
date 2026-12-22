package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The lock is the OS file lock on devices.lock. Properties kept here:
//  1. two holders are never inside at once (also two Stores in one process)
//  2. a holder that dies without unlocking does not block the next one
//  3. a waiter gives up after lockWait
//  4. Find is not stalled while a writer waits (replace_test.go)
//  5. writers in different processes lose nothing

const helperEnv = "STUDIO_RELAY_LOCK_HELPER"

// TestLockHelperProcess is not a test: the tests below start this test binary
// again with helperEnv set, and it then acts as another process.
//
//	hold:<dir>        take the lock, print "locked", then wait on stdin (never unlocks)
//	add:<dir>:<n>:<k> add n devices (tokens numbered from k) through its own Store
func TestLockHelperProcess(t *testing.T) {
	spec := os.Getenv(helperEnv)
	if spec == "" {
		return
	}
	parts := strings.Split(spec, "|")
	switch parts[0] {
	case "hold":
		if _, err := lockDir(parts[1]); err != nil {
			fmt.Println("error", err)
			os.Exit(2)
		}
		fmt.Println("locked")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n') // until killed or stdin closes
		os.Exit(0)
	case "add":
		var n, base int
		_, _ = fmt.Sscan(parts[2], &n)
		_, _ = fmt.Sscan(parts[3], &base)
		s, err := Open(parts[1], nil)
		if err != nil {
			fmt.Println("error", err)
			os.Exit(2)
		}
		for i := 0; i < n; i++ {
			if _, err := s.Add(fmt.Sprintf("child%d", base+i), fmt.Sprintf("%064x", base+i)); err != nil {
				fmt.Println("error", err)
				os.Exit(2)
			}
		}
		fmt.Println("done")
		os.Exit(0)
	}
}

func helperCmd(spec string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), helperEnv+"="+spec)
	return cmd
}

func shortWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := lockWait
	lockWait = d
	t.Cleanup(func() { lockWait = old })
}

// (1) Many goroutines (each opens the lock file anew, like separate Stores) are
// never inside at the same time. A leftover lock file from the older version
// (a plain file with content and an old timestamp) is simply used.
func TestOnlyOneHolderAtATime(t *testing.T) {
	for round := 0; round < 20; round++ {
		dir := t.TempDir()
		lock := filepath.Join(dir, LockFile)
		_ = os.WriteFile(lock, []byte("111 old\n"), 0o600)
		old := time.Now().Add(-time.Hour)
		_ = os.Chtimes(lock, old, old)
		var inside, bad atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				unlock, err := lockDir(dir)
				if err != nil {
					t.Error(err)
					return
				}
				if inside.Add(1) != 1 {
					bad.Add(1)
				}
				time.Sleep(3 * time.Millisecond)
				inside.Add(-1)
				unlock()
			}()
		}
		close(start)
		wg.Wait()
		if bad.Load() != 0 {
			t.Fatalf("round %d: two holders at once", round)
		}
	}
}

func TestSecondLockInTheSameProcessWaitsThenGivesUp(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	shortWait(t, 200*time.Millisecond)
	t0 := time.Now()
	if u2, err := lockDir(dir); err == nil {
		u2()
		t.Fatal("a second holder got in while the first one holds the lock")
	}
	if d := time.Since(t0); d < 150*time.Millisecond || d > 3*time.Second {
		t.Errorf("gave up after %v, want about lockWait", d)
	}
	unlock()
	u3, err := lockDir(dir)
	if err != nil {
		t.Fatalf("not free after unlock: %v", err)
	}
	u3()
}

func TestUnlockKeepsTheLockFileAndIsRepeatable(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, LockFile)
	unlock, err := lockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	unlock() // harmless
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock file is kept (it is never deleted): %v", err)
	}
	if left, _ := filepath.Glob(lock + ".*"); len(left) != 0 {
		t.Errorf("leftover files: %v", left)
	}
	u2, err := lockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	u2()
}

// An old plain devices.lock (content, old timestamp) from the earlier design
// does not block a writer.
func TestLeftoverLockFileFromTheOldVersionIsUsable(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	lock := filepath.Join(dir, LockFile)
	if err := os.WriteFile(lock, []byte("999999 deadbeef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(lock, old, old)
	if _, err := s.Add("a", hashOf('a')); err != nil {
		t.Fatalf("a leftover file must not block: %v", err)
	}
}

func TestLockInAMissingFolderIsNotExist(t *testing.T) {
	_, err := lockDir(filepath.Join(t.TempDir(), "nope"))
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("want a not-exist error, got %v", err)
	}
}

// (2) A process that takes the lock and is killed without unlocking: the next
// writer gets in at once (no "stale" wait), and while it lives it excludes us.
func TestLockOfAKilledProcessIsReleased(t *testing.T) {
	dir := t.TempDir()
	cmd := helperCmd("hold|" + dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		t.Fatalf("helper did not lock: %q %v", line, err)
	}
	shortWait(t, 200*time.Millisecond)
	if u, err := lockDir(dir); err == nil {
		u()
		t.Fatal("got in while another process holds the lock")
	}
	_ = stdin
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	killed = true
	_ = cmd.Wait()
	lockWait = 3 * time.Second
	t0 := time.Now()
	u, err := lockDir(dir)
	if err != nil {
		t.Fatalf("the dead holder's lock must be released by the OS: %v", err)
	}
	u()
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("took %v to get in after the holder died", d)
	}
}

// (5) Writers in other processes and this one all add devices at the same time;
// none is lost.
func TestWritersInOtherProcessesLoseNothing(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	const kids, per = 3, 15
	var cmds []*exec.Cmd
	for k := 0; k < kids; k++ {
		cmd := helperCmd(fmt.Sprintf("add|%s|%d|%d", dir, per, 1000*(k+1)))
		var buf strings.Builder
		cmd.Stdout = &buf
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for i := 0; i < per; i++ {
		if _, err := s.Add(fmt.Sprintf("parent%d", i), fmt.Sprintf("%064x", i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child failed: %v", err)
		}
	}
	fresh, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := per * (kids + 1); fresh.Count() != want {
		t.Fatalf("file has %d devices, want %d", fresh.Count(), want)
	}
}

// The app form's start lock excludes a second holder (in the same process too)
// and does not touch devices.lock.
func TestLockAppExcludesAndReleases(t *testing.T) {
	dir := t.TempDir()
	unlock, err := LockApp(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockApp(dir, 50*time.Millisecond); err == nil {
		t.Error("a second holder got the lock")
	}
	other, err := lockDir(dir)
	if err != nil {
		t.Fatalf("devices.lock was blocked by the app lock: %v", err)
	}
	other()
	unlock()
	unlock() // safe twice
	again, err := LockApp(dir, time.Second)
	if err != nil {
		t.Fatalf("not released: %v", err)
	}
	again()
}
