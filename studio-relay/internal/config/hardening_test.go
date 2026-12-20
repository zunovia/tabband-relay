package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Windows has no POSIX mode bits to read back, so the permissions that are
// asked for are recorded where they are passed on.
func recordPerms(t *testing.T) (files map[string]os.FileMode, dirs *[]os.FileMode) {
	t.Helper()
	files = map[string]os.FileMode{}
	dirs = &[]os.FileMode{}
	origWrite, origMkdir := writeFile, mkdirAll
	writeFile = func(path string, data []byte, perm os.FileMode) error {
		files[filepath.Base(path)] = perm
		return origWrite(path, data, perm)
	}
	mkdirAll = func(path string, perm os.FileMode) error {
		*dirs = append(*dirs, perm)
		return origMkdir(path, perm)
	}
	t.Cleanup(func() { writeFile, mkdirAll = origWrite, origMkdir })
	return files, dirs
}

func TestFilesAndFolderAreAskedForPrivate(t *testing.T) {
	files, dirs := recordPerms(t)
	s, err := Open(filepath.Join(t.TempDir(), "cfg"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("phone", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if len(*dirs) != 1 || (*dirs)[0] != 0o700 {
		t.Errorf("folder permissions %o, want 700", *dirs)
	}
	for _, name := range []string{DevicesFile, RelayIDFile} {
		got, ok := files[name]
		if !ok {
			t.Errorf("%s was not written through writeFile", name)
		} else if got != 0o600 {
			t.Errorf("%s is written with %o, want 600", name, got)
		}
	}
}

// Find compares the whole hash: two hashes that agree in their first characters
// are different tokens.
func TestFindComparesTheWholeHash(t *testing.T) {
	s, _ := Open(t.TempDir(), nil)
	h1 := strings.Repeat("a", 63) + "1"
	h2 := strings.Repeat("a", 63) + "2"
	d1, _ := s.Add("one", h1)
	d2, _ := s.Add("two", h2)
	if got, ok := s.Find(h1); !ok || got.ID != d1.ID {
		t.Errorf("Find(h1) = %v %v", got.ID, ok)
	}
	if got, ok := s.Find(h2); !ok || got.ID != d2.ID {
		t.Errorf("Find(h2) = %v %v", got.ID, ok)
	}
	for _, miss := range []string{strings.Repeat("a", 63) + "3", strings.Repeat("a", 63), strings.Repeat("a", 64), h1 + "x", "", "a"} {
		if _, ok := s.Find(miss); ok {
			t.Errorf("Find(%q) matched", miss)
		}
	}
	// the stored form is exactly what was given; nothing in the file lets a short prefix through
	s2, _ := Open(s.Dir(), nil)
	if _, ok := s2.Find(h1[:8]); ok {
		t.Error("an 8-character prefix matched after reload")
	}
}

func TestResetRemovesEveryFileItNames(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	_, _ = s.Add("a", "dd")
	for _, n := range []string{"cert.pem", "key.pem", "pair-qr.png"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Reset(dir); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"cert.pem", "key.pem", DevicesFile, RelayIDFile, "pair-qr.png"} {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s survived the reset", n)
		}
	}
}
