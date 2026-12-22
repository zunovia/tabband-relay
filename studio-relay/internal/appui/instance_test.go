package appui

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestInstanceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := Instance{Port: 23812, Key: testKey}
	if err := WriteInstance(dir, in); err != nil {
		t.Fatal(err)
	}
	got, err := ReadInstance(dir)
	if err != nil || got != in {
		t.Fatalf("%+v %v", got, err)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(dir, InstanceFile))
		if st.Mode().Perm() != 0o600 {
			t.Errorf("mode %v, want 0600", st.Mode().Perm())
		}
	}
	// a newer start replaced it: removing "mine" must not delete theirs
	other := Instance{Port: 23813, Key: "fedcba9876543210fedcba9876543210"}
	if err := WriteInstance(dir, other); err != nil {
		t.Fatal(err)
	}
	RemoveInstance(dir, in)
	if _, err := ReadInstance(dir); err != nil {
		t.Error("removed somebody else's file")
	}
	RemoveInstance(dir, other)
	if _, err := ReadInstance(dir); err == nil {
		t.Error("own file not removed")
	}
}

func TestInstanceRejectsBadValues(t *testing.T) {
	dir := t.TempDir()
	for _, in := range []Instance{{Port: 80, Key: testKey}, {Port: 23820, Key: testKey}, {Port: 23810, Key: "short"}, {Port: 23810, Key: "ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"}, {}} {
		if err := WriteInstance(dir, in); err == nil {
			t.Errorf("wrote %+v", in)
		}
	}
	for _, body := range []string{"", "{", `{"port":8080,"k":"` + testKey + `"}`, `{"port":23810}`, string(make([]byte, 5000))} {
		_ = os.WriteFile(filepath.Join(dir, InstanceFile), []byte(body), 0o600)
		if _, err := ReadInstance(dir); err == nil {
			t.Errorf("read %.20q", body)
		}
	}
	if _, err := ReadInstance(t.TempDir()); err == nil {
		t.Error("missing file read")
	}
}

// serveOnFreePort starts the page on a real port in the range, for Alive.
func serveOnFreePort(t *testing.T, key string) Instance {
	t.Helper()
	ln, port, err := Listen()
	if err != nil {
		t.Skip("no free port:", err)
	}
	fb := &fakeBackend{stopped: make(chan struct{})}
	h, err := New(Deps{Key: key, Port: port, Version: "t", Backend: fb})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return Instance{Port: port, Key: key}
}

func TestAlive(t *testing.T) {
	in := serveOnFreePort(t, testKey)
	if !Alive(in, 2*time.Second) {
		t.Fatal("a running page was not recognised")
	}
	wrong := in
	wrong.Key = "fedcba9876543210fedcba9876543210"
	if Alive(wrong, 2*time.Second) {
		t.Error("a wrong key counted as alive")
	}
	if Alive(Instance{Port: 80, Key: testKey}, time.Second) {
		t.Error("an invalid instance counted as alive")
	}
}

func TestAliveFalseForOtherPrograms(t *testing.T) {
	ln, port, err := Listen()
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	// something that answers 200 with other JSON
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"app":"other"}`)) })}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	if Alive(Instance{Port: port, Key: testKey}, 2*time.Second) {
		t.Error("another program counted as this page")
	}
	// nothing listening
	l2, p2, err := Listen()
	if err != nil {
		t.Skip(err)
	}
	l2.Close()
	if Alive(Instance{Port: p2, Key: testKey}, time.Second) {
		t.Error("a closed port counted as alive")
	}
}
