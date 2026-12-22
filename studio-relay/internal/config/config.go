// Package config holds the relay's settings folder: relay_id and devices.json.
// The certificate files live in the same folder (see package certs).
package config

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DevicesFile and RelayIDFile are names inside the folder.
	DevicesFile = "devices.json"
	RelayIDFile = "relay_id"
	// FormatVersion is written into devices.json.
	FormatVersion = 1
	// touchInterval limits how often last_seen is written to disk.
	touchInterval = time.Minute
)

// writeFile and mkdirAll are variables only so that a test can see which
// permissions are asked for (Windows has no POSIX mode bits to read back).
var (
	writeFile = WriteFileAtomic
	mkdirAll  = os.MkdirAll
)

// DefaultDir returns os.UserConfigDir()/studio-relay.
func DefaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "studio-relay"), nil
}

// Device is a paired phone. Only the SHA-256 of its token is stored.
type Device struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	TokenSHA256 string    `json:"token_sha256"`
	Created     time.Time `json:"created"`
	LastSeen    time.Time `json:"last_seen"`
}

type devicesFile struct {
	Version int      `json:"version"`
	Devices []Device `json:"devices"`
}

// Store is the settings folder.
//
// devices.json is the single source of truth. A second process (for example
// "studio-relay revoke" while the relay runs) may rewrite it at any time, so
// the in-memory list is only a cache: every read first checks the file and
// reloads it when it changed, and every write takes the OS file lock on
// devices.lock (released by the OS if the holder dies), reads the
// newest list, applies its own change only, and renames a temp file over the
// original. If the file cannot be read, lookups are refused (never allowed).
type Store struct {
	dir     string
	relayID string
	clock   func() time.Time

	mu       sync.Mutex
	devices  []Device
	sig      fileSig   // what devices.json looked like when it was loaded
	loadedAt time.Time // wall time of that stat, for the racy-timestamp rule
	loaded   bool
}

// fileSig is the cheap fingerprint of devices.json: existence, mtime, size.
type fileSig struct {
	exists bool
	mod    time.Time
	size   int64
}

const (
	// LockFile is the file next to devices.json on which the OS file lock is
	// taken. It is created once and never deleted.
	LockFile = "devices.lock"
	// lockPoll is the pause between two non-blocking attempts to take the lock.
	lockPoll = 10 * time.Millisecond
	// racyWindow: a file modified this close to our last read may have been
	// changed again within the same timestamp tick, so it is read again.
	racyWindow = 2 * time.Second
	// readAttempts / readRetryPause ride out a rename that is in progress
	// (Windows can briefly refuse to open a file that is being replaced).
	renameAttempts   = 20
	renameRetryPause = 10 * time.Millisecond
	readAttempts     = 4
	readRetryPause   = 15 * time.Millisecond
	// statAttempts / statRetryPause ride out a transient stat failure (Windows can
	// refuse for a moment while devices.json is being replaced).
	statAttempts   = 3
	statRetryPause = 5 * time.Millisecond
)

// Variables only so that a test can shorten the wait or inject a failure.
var (
	// lockWait is how long a writer waits for the lock before giving up.
	lockWait = 5 * time.Second
	// statFile is os.Stat; a test replaces it to fail on purpose.
	statFile = os.Stat
)

// errLockBusy: another holder has the lock right now.
var errLockBusy = errors.New("lock is held by another writer")

// Open creates the folder if needed (0700), reads or creates relay_id and
// reads devices.json. clock may be nil.
func Open(dir string, clock func() time.Time) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	if err := mkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, clock: clock}
	if err := s.loadRelayID(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir is the folder path.
func (s *Store) Dir() string { return s.dir }

// RelayID identifies this relay installation.
func (s *Store) RelayID() string { return s.relayID }

func (s *Store) loadRelayID() error {
	path := filepath.Join(s.dir, RelayIDFile)
	b, err := os.ReadFile(path)
	if err == nil {
		id := strings.TrimSpace(string(b))
		if validHex(id, 32) {
			s.relayID = id
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	id, err := randomHex(16)
	if err != nil {
		return err
	}
	if err := writeFile(path, []byte(id+"\n"), 0o600); err != nil {
		return err
	}
	s.relayID = id
	return nil
}

func (s *Store) devicesPath() string { return filepath.Join(s.dir, DevicesFile) }

func statSig(path string) (fileSig, error) {
	var st os.FileInfo
	var err error
	for i := 0; i < statAttempts; i++ {
		st, err = statFile(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(statRetryPause)
	}
	if errors.Is(err, os.ErrNotExist) {
		return fileSig{}, nil
	}
	if err != nil {
		return fileSig{}, err
	}
	return fileSig{exists: true, mod: st.ModTime(), size: st.Size()}, nil
}

// readDevicesFile reads and checks devices.json. A missing file is an empty
// list; anything unreadable, broken or of another version is an error.
func readDevicesFile(path string) ([]Device, error) {
	var b []byte
	var err error
	for i := 0; i < readAttempts; i++ {
		b, err = readShared(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(readRetryPause)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f devicesFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("config: %s: %w", DevicesFile, err)
	}
	if f.Version != FormatVersion {
		return nil, fmt.Errorf("config: %s has version %d, this program reads %d", DevicesFile, f.Version, FormatVersion)
	}
	return f.Devices, nil
}

func readShared(path string) ([]byte, error) {
	f, err := openShared(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// refreshLocked makes s.devices match devices.json. The caller holds s.mu.
// On failure the cache is emptied and the error returned, so a caller that
// ignores the error still refuses everybody (fail closed).
func (s *Store) refreshLocked() error {
	path := s.devicesPath()
	before := time.Now()
	sig, err := statSig(path) // stat first: a later change shows as a newer mtime
	if err != nil {
		s.devices, s.loaded = nil, false
		return err
	}
	racy := sig.exists && sig.mod.After(s.loadedAt.Add(-racyWindow))
	if s.loaded && sig == s.sig && !racy {
		return nil
	}
	devs, err := readDevicesFile(path)
	if err != nil {
		s.devices, s.loaded = nil, false
		return err
	}
	s.devices, s.sig, s.loadedAt, s.loaded = devs, sig, before, true
	return nil
}

// mutate runs fn on the newest list from disk under the lock file and writes
// the result. Nothing outside fn's change is added or restored: a device that
// another process removed stays removed. With ignoreBroken, an unreadable file
// is replaced as if it were empty (only RevokeAll, which discards the list).
func (s *Store) mutate(ignoreBroken bool, fn func(cur []Device) ([]Device, error)) error {
	// The lock file is taken first and s.mu is not held while waiting for it, so
	// a slow writer elsewhere cannot stall Find (every request's token check).
	// s.mu is taken only for the moments the cache is touched. Lock order is
	// always: lock file, then s.mu (nothing takes them the other way round).
	unlock, err := lockDir(s.dir)
	if err != nil {
		return err
	}
	defer unlock()
	cur, err := readDevicesFile(s.devicesPath())
	if err != nil {
		if !ignoreBroken {
			s.mu.Lock()
			s.devices, s.loaded = nil, false
			s.mu.Unlock()
			return err
		}
		cur = nil
	}
	next, err := fn(cur)
	if err != nil {
		return err
	}
	f := devicesFile{Version: FormatVersion, Devices: next}
	if f.Devices == nil {
		f.Devices = []Device{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(s.devicesPath(), append(b, '\n'), 0o600); err != nil {
		return err
	}
	s.mu.Lock()
	s.devices, s.loaded = next, false // the next read stats the new file
	s.mu.Unlock()
	return nil
}

// Add stores a device with the given token hash and returns it.
func (s *Store) Add(name, tokenSHA256 string) (Device, error) {
	var d Device
	err := s.mutate(false, func(cur []Device) ([]Device, error) {
		id, err := randomHex(4)
		if err != nil {
			return nil, err
		}
		for hasID(cur, id) { // 32 bits: collisions are rare but cheap to avoid
			if id, err = randomHex(4); err != nil {
				return nil, err
			}
		}
		now := s.clock().UTC()
		d = Device{ID: id, Name: name, TokenSHA256: tokenSHA256, Created: now, LastSeen: now}
		return append(append([]Device(nil), cur...), d), nil
	})
	if err != nil {
		return Device{}, err
	}
	return d, nil
}

// Replace is the re-pairing path: when oldTokenSHA256 belongs to a device that
// devices.json still lists, that device keeps its id and creation time but gets
// the new token hash (and name), so the old token stops working at once and no
// second entry appears. When the old hash is empty or not listed (never paired,
// or revoked meanwhile), a new device is added exactly as Add does. Either way it
// is one mutate call: the check and the write happen under the same lock file,
// and a device another process removed is never brought back (the old token of
// a removed device finds nothing to replace). replaced tells which case it was.
func (s *Store) Replace(oldTokenSHA256, name, newTokenSHA256 string) (d Device, replaced bool, err error) {
	err = s.mutate(false, func(cur []Device) ([]Device, error) {
		now := s.clock().UTC()
		if oldTokenSHA256 != "" {
			idx := -1
			for i, c := range cur { // constant time, no early exit
				if subtle.ConstantTimeCompare([]byte(c.TokenSHA256), []byte(oldTokenSHA256)) == 1 {
					idx = i
				}
			}
			if idx >= 0 {
				next := append([]Device(nil), cur...)
				next[idx].Name = name
				next[idx].TokenSHA256 = newTokenSHA256
				next[idx].LastSeen = now
				d, replaced = next[idx], true
				return next, nil
			}
		}
		id, err := randomHex(4)
		if err != nil {
			return nil, err
		}
		for hasID(cur, id) {
			if id, err = randomHex(4); err != nil {
				return nil, err
			}
		}
		d = Device{ID: id, Name: name, TokenSHA256: newTokenSHA256, Created: now, LastSeen: now}
		return append(append([]Device(nil), cur...), d), nil
	})
	if err != nil {
		return Device{}, false, err
	}
	return d, replaced, nil
}

func hasID(devs []Device, id string) bool {
	for _, d := range devs {
		if d.ID == id {
			return true
		}
	}
	return false
}

// List returns the devices, oldest first. If the file cannot be read it is empty.
func (s *Store) List() []Device {
	out, _ := s.Read()
	return out
}

// Read is List that also says whether devices.json could be read (a missing
// file is an empty list, not an error). On an error the list is empty: the
// relay refuses every phone then, and a page can say so instead of "none yet".
func (s *Store) Read() ([]Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.refreshLocked()
	out := make([]Device, len(s.devices))
	copy(out, s.devices)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, err
}

// Count is the number of paired devices.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.refreshLocked()
	return len(s.devices)
}

// Remove deletes a device by id. It reports whether one was removed. The
// change goes to devices.json, which a running relay re-reads on its next request.
func (s *Store) Remove(id string) (bool, error) {
	removed := false
	err := s.mutate(false, func(cur []Device) ([]Device, error) {
		next := make([]Device, 0, len(cur))
		for _, d := range cur {
			if d.ID == id {
				removed = true
				continue
			}
			next = append(next, d)
		}
		if !removed {
			return cur, errNothingToWrite
		}
		return next, nil
	})
	if errors.Is(err, errNothingToWrite) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return removed, nil
}

// errNothingToWrite lets a mutation say "no change, skip the write".
var errNothingToWrite = errors.New("config: nothing to write")

// Find looks a device up by the SHA-256 (hex) of its token. Every stored hash
// is compared in constant time, with no early exit. devices.json is checked
// first, so a phone revoked by another process is refused at once; if the file
// cannot be read, nobody is found.
func (s *Store) Find(tokenSHA256 string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshLocked(); err != nil {
		return Device{}, false
	}
	var found Device
	ok := 0
	for _, d := range s.devices {
		if subtle.ConstantTimeCompare([]byte(d.TokenSHA256), []byte(tokenSHA256)) == 1 {
			found = d
			ok = 1
		}
	}
	return found, ok == 1
}

// Touch records last_seen, writing to disk at most once a minute per device.
// It never adds a device: if the newest file no longer lists it (revoked by
// another process), nothing is written.
func (s *Store) Touch(id string) {
	now := s.clock().UTC()
	s.mu.Lock()
	due := false
	for _, d := range s.devices {
		if d.ID == id && now.Sub(d.LastSeen) >= touchInterval {
			due = true
		}
	}
	s.mu.Unlock()
	if !due {
		return
	}
	// last_seen is a convenience; a failure must not break a request
	_ = s.mutate(false, func(cur []Device) ([]Device, error) {
		next := append([]Device(nil), cur...)
		for i := range next {
			if next[i].ID == id {
				if now.Sub(next[i].LastSeen) < touchInterval {
					return nil, errNothingToWrite
				}
				next[i].LastSeen = now
				return next, nil
			}
		}
		return nil, errNothingToWrite
	})
}

// RevokeAll removes every device.
func (s *Store) RevokeAll() error {
	return s.mutate(true, func([]Device) ([]Device, error) { return nil, nil })
}

// Reset removes the certificate, key, devices and relay_id from the folder.
// Open the Store again afterwards. A running relay sees devices.json vanish
// and refuses every token.
func Reset(dir string) error {
	if unlock, err := lockDir(dir); err == nil {
		defer unlock()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, name := range []string{"cert.pem", "key.pem", DevicesFile, RelayIDFile, "pair-qr.png"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// lockDir takes the operating system's exclusive file lock on devices.lock next
// to devices.json and returns the unlock function. The lock file is created if
// needed and never deleted: what is locked is the open file, not the file's
// existence, so there is no "stale lock" to judge or take over. When the holder
// dies (even killed), the OS releases the lock by itself. Every call opens the
// file again, so two Stores in one process exclude each other as well as two
// processes do (flock is per open file description, LockFileEx per handle).
// It waits up to lockWait, polling without blocking, and then gives up (the
// caller refuses). A missing folder returns an error that satisfies
// errors.Is(err, os.ErrNotExist).
//
// Limit: the OS lock may not work on every file system (for example some
// network drives); there tryLockFile reports an error and the write is refused
// rather than done without a lock.
func lockDir(dir string) (func(), error) {
	return lockNamed(dir, LockFile, lockWait)
}

// AppLockFile is the lock taken while the app form decides whether it is the
// only one running and writes app.json. It is separate from LockFile because
// the relay opens its Store (which takes LockFile) inside that window.
const AppLockFile = "app.lock"

// LockApp takes the exclusive OS lock on app.lock in dir, waiting up to wait.
// The returned function releases it (it is safe to call more than once). Like
// devices.lock, the file is never deleted and the OS frees the lock if the
// holder dies.
func LockApp(dir string, wait time.Duration) (func(), error) {
	return lockNamed(dir, AppLockFile, wait)
}

func lockNamed(dir, name string, wait time.Duration) (func(), error) {
	path := filepath.Join(dir, name)
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			ok, lerr := tryLockFile(f)
			if lerr != nil {
				_ = f.Close()
				return nil, fmt.Errorf("config: could not lock %s: %w", name, lerr)
			}
			if ok {
				var once sync.Once
				return func() {
					once.Do(func() {
						unlockFile(f)
						_ = f.Close()
					})
				}, nil
			}
			_ = f.Close()
			err = errLockBusy
		} else if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		// Busy (another writer), or the open failed for a moment (a virus scanner on Windows).
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("config: could not lock %s (another studio-relay is writing): %w", name, err)
		}
		time.Sleep(lockPoll)
	}
}

func validHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// WriteFileAtomic writes data to a temp file in the same folder and renames it
// over path, so a crash never leaves a half-written file.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after a successful rename
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// A virus scanner or an indexer can hold the target for a moment on Windows.
	var err2 error
	for i := 0; i < renameAttempts; i++ {
		if err2 = os.Rename(name, path); err2 == nil {
			return nil
		}
		time.Sleep(renameRetryPause)
	}
	return err2
}
